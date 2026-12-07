package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"
	"time"

	"github.com/CKopoer/BiliSail/backend/extensionbridge"
	"github.com/CKopoer/BiliSail/backend/internal/auth"
)

const cookieImportLifetime = 2 * time.Minute

var cookieImportFailed = errors.New("desktop browser login did not complete")

type cookieImportWindow struct {
	id      string
	expires time.Time
	result  chan error
	offered bool
}

// managedCookieImport carries transient login bytes only across the app-owned
// subprocess pipe. The Go HTTP server acknowledges acceptance after Flutter
// confirms that its own login and secure storage operation completed.
type managedCookieImport struct {
	mu      sync.Mutex
	pairing *auth.Extension
	account string
	out     io.Writer
	wake    chan struct{}
	window  *cookieImportWindow
}

func newManagedCookieImport(pairing *auth.Extension, account string, out io.Writer) *managedCookieImport {
	return &managedCookieImport{pairing: pairing, account: account, out: out, wake: make(chan struct{}, 1)}
}

func (c *managedCookieImport) command(command, id string) {
	if c == nil {
		return
	}
	value, err := strconv.ParseUint(id, 10, 64)
	if err != nil || value == 0 || strconv.FormatUint(value, 10) != id {
		return
	}
	switch command {
	case "BILISAIL_REQUEST_COOKIE":
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.window != nil {
			c.finish(c.window.id, cookieImportFailed)
		}
		c.window = &cookieImportWindow{
			id: id, expires: time.Now().Add(cookieImportLifetime), result: make(chan error, 1),
		}
		c.pairing.SetCookieImportExpiry(c.window.expires)
		c.signal()
	case "BILISAIL_COOKIE_ACCEPTED":
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.window != nil && c.window.offered && time.Now().Before(c.window.expires) {
			c.finish(id, nil)
		}
	case "BILISAIL_CANCEL_COOKIE":
		c.mu.Lock()
		defer c.mu.Unlock()
		c.finish(id, cookieImportFailed)
	}
}

func (c *managedCookieImport) cancelWindow() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.window != nil {
		c.finish(c.window.id, cookieImportFailed)
	}
}

// finish is always called while holding mu. A result from an older window may
// arrive when a new window is already installed.
func (c *managedCookieImport) finish(id string, result error) {
	if c.window == nil || c.window.id != id {
		return
	}
	c.window.result <- result
	c.window = nil
	c.pairing.SetCookieImportExpiry(time.Time{})
	select {
	case <-c.wake:
	default:
	}
}

func (c *managedCookieImport) signal() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *managedCookieImport) requests(_ context.Context, scope extensionbridge.AccountScope) <-chan struct{} {
	if scope.AccountID != c.account {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ready(scope) {
		c.signal()
	}
	return c.wake
}

func (c *managedCookieImport) ready(scope extensionbridge.AccountScope) bool {
	return c.window != nil && !c.window.offered && time.Now().Before(c.window.expires) && scope.AccountID == c.account
}

func (c *managedCookieImport) BilibiliCookieWindow(_ context.Context, scope extensionbridge.AccountScope) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.ready(scope) {
		return ""
	}
	return c.window.id
}

func (c *managedCookieImport) AcceptBilibiliCookie(ctx context.Context, scope extensionbridge.AccountScope, id string, cookie []byte) error {
	c.mu.Lock()
	if !c.ready(scope) || c.window.id != id || ctx.Err() != nil {
		c.mu.Unlock()
		return cookieImportFailed
	}
	window := c.window
	window.offered = true
	c.mu.Unlock()

	encoded := make([]byte, base64.StdEncoding.EncodedLen(len(cookie)))
	defer clear(encoded)
	base64.StdEncoding.Encode(encoded, cookie)
	if _, err := fmt.Fprintf(c.out, "BILISAIL_COOKIE_OFFER %s %s\n", window.id, encoded); err != nil {
		return cookieImportFailed
	}

	timer := time.NewTimer(time.Until(window.expires))
	defer timer.Stop()
	select {
	case result := <-window.result:
		if result != nil {
			_, _ = fmt.Fprintf(c.out, "BILISAIL_COOKIE_WITHDRAWN %s\n", window.id)
		}
		return result
	case <-timer.C:
	case <-ctx.Done():
	}
	// The browser stream owns the offered bytes. Closing it retires the
	// corresponding pending verification in the Flutter parent.
	_, _ = fmt.Fprintf(c.out, "BILISAIL_COOKIE_WITHDRAWN %s\n", window.id)
	c.mu.Lock()
	c.finish(window.id, cookieImportFailed)
	c.mu.Unlock()
	return cookieImportFailed
}
