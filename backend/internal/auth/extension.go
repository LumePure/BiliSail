package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type ExtensionConfig struct {
	// Record is the upstream key ID and SHA-256 digest, without the device secret.
	Record, Origin, PrincipalID, SourceID, AccountID string
	// SessionEpoch is an ephemeral app-process value; when set, restart invalidates old extension tokens.
	SessionEpoch      string
	RequireActivation bool
}

type ExtensionSession struct {
	PrincipalID, SourceID, AccountID string
	ExpiresAt                        time.Time
	CookieImportOnly                 bool
}

type Extension struct {
	config              ExtensionConfig
	signingKey          []byte
	now                 func() time.Time
	mu                  sync.Mutex
	failures            int
	resetAt             time.Time
	active              atomic.Bool
	cookieImportExpires atomic.Int64
}

var extensionOrigin = regexp.MustCompile("^(chrome-extension://[a-p]{32}|moz-extension://[a-f0-9-]{36})$")
var deviceRecord = regexp.MustCompile("^[0-9a-f]{12}:[0-9a-f]{64}$")
var extensionAccount = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$")

func ValidExtensionDeviceRecord(record string) bool {
	return deviceRecord.MatchString(record)
}

// NewExtension binds a device to an existing mapping owned by the configured
// service principal. Its sessions can only authorize legacy extension routes.
func NewExtension(config ExtensionConfig, apiToken string, now func() time.Time) (*Extension, error) {
	if !extensionOrigin.MatchString(config.Origin) || !ValidExtensionDeviceRecord(config.Record) ||
		config.PrincipalID == "" || !sourcePattern.MatchString(config.SourceID) ||
		!extensionAccount.MatchString(config.AccountID) || len(apiToken) < 32 {
		return nil, errors.New("extension pairing requires a valid device record, origin and account scope")
	}
	if now == nil {
		now = time.Now
	}
	mac := hmac.New(sha256.New, []byte(apiToken))
	fields := []string{"extension-session-v1", config.Record, config.Origin, config.PrincipalID, config.SourceID, config.AccountID}
	if config.SessionEpoch != "" {
		fields = append(fields, config.SessionEpoch)
	}
	for _, field := range fields {
		mac.Write([]byte(strconv.Itoa(len(field)) + ":" + field))
	}
	extension := &Extension{config: config, signingKey: mac.Sum(nil), now: now}
	extension.active.Store(!config.RequireActivation)
	return extension, nil
}

func (e *Extension) Activate() {
	if e != nil {
		e.active.Store(true)
	}
}

func (e *Extension) Deactivate() {
	if e != nil {
		e.active.Store(false)
	}
}

// SetCookieImportExpiry is controlled by the desktop parent's private input.
// It permits the credential exchange without granting a verified account's
// events or tasks before the Flutter login has completed.
func (e *Extension) SetCookieImportExpiry(expires time.Time) {
	if e == nil {
		return
	}
	if expires.IsZero() {
		e.cookieImportExpires.Store(0)
		return
	}
	e.cookieImportExpires.Store(expires.UnixMilli())
}

func (e *Extension) acceptsCookieImport() bool {
	return e.cookieImportExpires.Load() > e.now().UnixMilli()
}

func (e *Extension) CanExchange() bool {
	return e != nil && (e.active.Load() || e.acceptsCookieImport())
}

func (e *Extension) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/ping", func(w http.ResponseWriter, r *http.Request) {
		extensionJSON(w, 200, map[string]any{"status": "ok", "service": "openbiliclaw-api"})
	})
	mux.HandleFunc("GET /api/auth/status", func(w http.ResponseWriter, r *http.Request) {
		_, err := e.AuthorizeHTTP(r)
		extensionJSON(w, 200, map[string]any{
			"enabled": true, "authenticated": err == nil, "trust_loopback": false,
			"env_managed": true, "can_manage": false,
		})
	})
	mux.HandleFunc("POST /api/auth/extension-token", e.exchange)
	for _, path := range []string{"/api/ping", "/api/auth/status", "/api/auth/extension-token"} {
		mux.HandleFunc("OPTIONS "+path, func(w http.ResponseWriter, r *http.Request) {
			if e == nil || r.Header.Get("Origin") != e.config.Origin {
				extensionJSON(w, 403, map[string]string{"error": "origin_denied"})
				return
			}
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			w.WriteHeader(http.StatusNoContent)
		})
	}
}

// WithCORS also wraps downstream extension routes mounted on the same mux.
func (e *Extension) WithCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if e != nil && r.Header.Get("Origin") == e.config.Origin {
			w.Header().Add("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Origin", e.config.Origin)
		}
		next.ServeHTTP(w, r)
	})
}

func (e *Extension) exchange(w http.ResponseWriter, r *http.Request) {
	if !e.CanExchange() {
		extensionJSON(w, 403, map[string]string{"error": "extension_access_disabled"})
		return
	}
	if origin := r.Header.Get("Origin"); origin != e.config.Origin && (origin != "" || !e.active.Load()) {
		extensionJSON(w, 403, map[string]string{"error": "origin_denied"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var body struct {
		Key string
	}
	err := json.NewDecoder(r.Body).Decode(&body)
	now := e.now()
	e.mu.Lock()
	defer e.mu.Unlock()
	if !now.Before(e.resetAt) {
		e.failures = 0
		e.resetAt = now.Add(time.Minute)
	}
	if e.failures >= 5 {
		w.Header().Set("Retry-After", strconv.FormatInt(int64(e.resetAt.Sub(now).Seconds())+1, 10))
		extensionJSON(w, 429, map[string]string{"error": "locked"})
		return
	}
	prefix, hasPrefix := strings.CutPrefix(body.Key, "obc_ext_")
	keyID, secret, hasSecret := strings.Cut(prefix, ".")
	digest := sha256.Sum256([]byte(secret))
	record := keyID + ":" + hex.EncodeToString(digest[:])
	if err != nil || !hasPrefix || !hasSecret || secret == "" || !hmac.Equal([]byte(record), []byte(e.config.Record)) {
		e.failures++
		extensionJSON(w, 401, map[string]string{"error": "invalid_device_key"})
		return
	}
	e.failures = 0
	expiresAt := now.Add(time.Hour).Unix()
	expiry := strconv.FormatInt(expiresAt, 10)
	token := "ext1." + expiry + "." + e.sign(expiry)
	extensionJSON(w, 200, map[string]any{"ok": true, "token": token, "expires_at": expiresAt})
}

func (e *Extension) AuthorizeHTTP(r *http.Request) (ExtensionSession, error) {
	return e.authorize(r, false)
}

// AuthorizeWebSocket must run before upgrade and can be called again for an
// open connection. The adapter closes the connection at session expiry.
func (e *Extension) AuthorizeWebSocket(r *http.Request) (ExtensionSession, error) {
	return e.authorize(r, true)
}

func (e *Extension) authorize(r *http.Request, websocket bool) (ExtensionSession, error) {
	denied := errors.New("extension session is invalid")
	if e == nil {
		return ExtensionSession{}, denied
	}
	active := e.active.Load()
	if !active && !e.acceptsCookieImport() {
		return ExtensionSession{}, denied
	}
	origin := r.Header.Get("Origin")
	if origin != "" && origin != e.config.Origin {
		return ExtensionSession{}, denied
	}
	header := r.Header.Get("Authorization")
	var token string
	if scheme, value, ok := strings.Cut(header, " "); ok && strings.EqualFold(scheme, "Bearer") {
		token = strings.TrimSpace(value)
	}
	if websocket && header == "" && origin == e.config.Origin {
		token = r.URL.Query().Get("token")
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] != "ext1" || !hmac.Equal([]byte(parts[2]), []byte(e.sign(parts[1]))) {
		return ExtensionSession{}, denied
	}
	expiry, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || expiry <= e.now().Unix() {
		return ExtensionSession{}, denied
	}
	return ExtensionSession{
		PrincipalID: e.config.PrincipalID, SourceID: e.config.SourceID,
		AccountID: e.config.AccountID, ExpiresAt: time.Unix(expiry, 0),
		CookieImportOnly: !active,
	}, nil
}

func (e *Extension) sign(value string) string {
	mac := hmac.New(sha256.New, e.signingKey)
	mac.Write([]byte(value))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func extensionJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
