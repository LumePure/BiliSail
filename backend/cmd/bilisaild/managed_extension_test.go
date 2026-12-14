package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CKopoer/BiliSail/backend/internal/auth"
	"github.com/CKopoer/BiliSail/backend/internal/httpapi"
	"github.com/CKopoer/BiliSail/backend/internal/sqlite"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

func TestManagedExtensionProposalRequiresDesktopApprovalAndRevokesOldBinding(t *testing.T) {
	f := newLocalExtensionFixture(t)
	first, second := fixtureDevice("42", "first-browser-key"), fixtureDevice("43", "second-browser-key")
	post := "POST /api/local-extension/pairing"
	get := "GET /api/v1/local-extension/pairing"
	put := "PUT /api/v1/local-extension/pairing"
	delete := "DELETE /api/v1/local-extension/pairing"
	exchange := "POST /api/auth/extension-token"
	session := "POST /api/bilibili/session"
	f.send("GET /api/ping", managedExtensionOrigin, "", "", 200)
	f.send(post, "", "", first.body(), 403)
	f.sendOnHost(post, "outside.example", managedExtensionOrigin, "", first.body(), 403)
	f.send(post, managedExtensionOrigin, "", `{"mid":"00042","deviceRecord":"x"}`, 400)
	f.expectApproved(f.send(post, managedExtensionOrigin, "", first.body(), 202), false)
	f.send(get, managedExtensionOrigin, "", "", 403)
	pending := f.send(get, "", f.apiToken, "", 200)
	f.expectProposal(pending, &first.request)
	f.expectApproved(f.send(post, managedExtensionOrigin, "", second.body(), 202), false)
	f.expectProposal(f.send(get, "", f.apiToken, "", 200), &first.request)
	f.send(put, "", "", first.body(), 401)
	f.send(exchange, managedExtensionOrigin, "", first.exchangeBody(), 403)
	f.send(put, "", f.apiToken, first.body(), 200)
	f.expectApproved(f.send(post, managedExtensionOrigin, "", first.body(), 202), false)
	f.bridge.command("BILISAIL_ACTIVATE_EXTENSION", first.activation())
	f.expectApproved(f.send(post, managedExtensionOrigin, "", first.body(), 200), true)
	firstToken := f.exchange(first)
	f.send(session, managedExtensionOrigin, firstToken, "", 204)
	f.send(put, "", f.apiToken, first.body(), 200)
	f.send(session, managedExtensionOrigin, firstToken, "", 204)

	f.send(put, "", f.apiToken, second.body(), 200)
	f.bridge.command("BILISAIL_ACTIVATE_EXTENSION", first.activation())
	f.expectApproved(f.send(post, managedExtensionOrigin, "", second.body(), 202), false)
	f.bridge.command("BILISAIL_ACTIVATE_EXTENSION", second.activation())
	f.expectApproved(f.send(post, managedExtensionOrigin, "", second.body(), 200), true)
	f.send(session, managedExtensionOrigin, firstToken, "", 401)
	secondToken := f.exchange(second)
	f.mid = second.request.MID
	f.send(session, managedExtensionOrigin, secondToken, "", 204)
	f.send(delete, "", f.apiToken, "", 200)
	f.send(session, managedExtensionOrigin, secondToken, "", 403)
	f.send("GET /api/ping", managedExtensionOrigin, "", "", 200)

	f.send(put, "", f.apiToken, second.body(), 200)
	f.bridge.command("BILISAIL_ACTIVATE_EXTENSION", second.activation())
	f.send(session, managedExtensionOrigin, secondToken, "", 401)
}

func TestManagedExtensionReplacingDeviceClosesItsRuntimeStream(t *testing.T) {
	f := newLocalExtensionFixture(t)
	first, second := fixtureDevice("42", "first-device"), fixtureDevice("42", "replacement-device")
	const put = "PUT /api/v1/local-extension/pairing"
	f.send(put, "", f.apiToken, first.body(), 200)
	f.bridge.command("BILISAIL_ACTIVATE_EXTENSION", first.activation())
	token := f.exchange(first)

	server := httptest.NewServer(f.handler)
	defer server.Close()
	connection, err := net.Dial("tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	if err := connection.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	_, err = fmt.Fprintf(connection,
		"GET /api/runtime-stream?token=%s&client=background&mid=42&epoch=1 HTTP/1.1\r\nHost: %s\r\nOrigin: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: DQEBAQEBAQEBAQEBAQEBAQ==\r\n\r\n",
		token, managedExtensionAddress, managedExtensionOrigin)
	if err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(connection)
	upgrade, err := http.ReadResponse(reader, nil)
	if err != nil || upgrade.StatusCode != 101 {
		t.Fatalf("browser runtime stream did not upgrade: %v", err)
	}

	f.send(put, "", f.apiToken, second.body(), 200)
	if _, err := reader.ReadByte(); err != io.EOF {
		t.Fatalf("old runtime stream remained open after replacement: %v", err)
	}
	f.bridge.command("BILISAIL_ACTIVATE_EXTENSION", first.activation())
	f.send("POST /api/auth/extension-token", managedExtensionOrigin, "", second.exchangeBody(), 403)
}

func TestManagedExtensionResetsLegacyEpochOnlyOnDeviceChange(t *testing.T) {
	f := newLocalExtensionFixture(t)
	const put = "PUT /api/v1/local-extension/pairing"
	const sessionPath = "POST /api/bilibili/session"
	first, replacement := fixtureDevice("42", "managed-device"), fixtureDevice("42", "new-managed-device")

	ctx := context.Background()
	now := time.Now().UnixMilli()
	if _, _, err := f.store.ObserveBilibiliSession(ctx, "fixture-owner", "bilibili", "bilibili-42", "42", 13, now); err != nil {
		t.Fatal(err)
	}
	task, _, err := f.store.EnqueueTask(ctx, "fixture-owner", "bilibili", "bilibili-42", sourceapi.TaskInput{
		TaskType: "search", Payload: json.RawMessage(`{"query":"history"}`), IdempotencyKey: "legacy-search",
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if lease, err := f.store.ClaimExtensionTaskForSession(ctx, "fixture-owner", "bilibili", "bilibili-42", "search", 30_000, 13, now); err != nil || lease == nil {
		t.Fatalf("old browser lease failed: %v", err)
	}
	f.send(put, "", f.apiToken, first.body(), 200)
	requeued := f.send("GET /api/v1/sources/bilibili/accounts/bilibili-42/tasks/"+task.TaskID, "", f.apiToken, "", 200)
	var taskResult struct {
		Data sourceapi.Task
	}
	if err := json.Unmarshal(requeued.Body.Bytes(), &taskResult); err != nil || taskResult.Data.Status != sourceapi.TaskQueued {
		t.Fatalf("old browser lease has not been released: %s", requeued.Body)
	}
	f.bridge.command("BILISAIL_ACTIVATE_EXTENSION", first.activation())
	token := f.exchange(first)
	f.send(sessionPath, managedExtensionOrigin, token, "", 204)

	f.epoch = "5"
	f.send(sessionPath, managedExtensionOrigin, token, "", 204)
	f.bridge.close()

	f.epoch = "1"
	f.send(put, "", f.apiToken, first.body(), 200)
	f.bridge.command("BILISAIL_ACTIVATE_EXTENSION", first.activation())
	newToken := f.exchange(first)
	f.send(sessionPath, managedExtensionOrigin, newToken, "", 409)

	f.send(put, "", f.apiToken, replacement.body(), 200)
	f.bridge.command("BILISAIL_ACTIVATE_EXTENSION", replacement.activation())
	f.send(sessionPath, managedExtensionOrigin, f.exchange(replacement), "", 204)
}

func TestManagedExtensionCookieWindowDoesNotGrantTaskAccess(t *testing.T) {
	f := newLocalExtensionFixture(t)
	device := fixtureDevice("42", "cookie-import-fixture")
	f.send("PUT /api/v1/local-extension/pairing", "", f.apiToken, device.body(), 200)
	f.send("POST /api/auth/extension-token", managedExtensionOrigin, "", device.exchangeBody(), 403)
	f.bridge.command("BILISAIL_REQUEST_COOKIE", "1")
	f.expectApproved(f.send("POST /api/local-extension/pairing", managedExtensionOrigin, "", device.body(), 200), true)
	token := f.exchange(device)
	f.send("POST /api/bilibili/session", managedExtensionOrigin, token, "", 204)
	f.send("GET /api/sources/bili/next-task", managedExtensionOrigin, token, "", 403)
	f.bridge.command("BILISAIL_CANCEL_COOKIE", "1")
	f.expectApproved(f.send("POST /api/local-extension/pairing", managedExtensionOrigin, "", device.body(), 202), false)
	f.send("POST /api/bilibili/session", managedExtensionOrigin, token, "", 401)
}

type localExtensionFixture struct {
	t        *testing.T
	bridge   *managedExtension
	handler  http.Handler
	apiToken string
	mid      string
	epoch    string
	store    *sqlite.Store
}

func newLocalExtensionFixture(t *testing.T) localExtensionFixture {
	t.Helper()
	store, err := sqlite.Open(filepath.Join(t.TempDir(), "runtime.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	principal := sourceapi.Principal{ID: "fixture-owner", AllowedSources: []string{"bilibili"}, RecommendationProfile: true}
	const token = "local-fixture-admin-token-fits-at-least-32"
	authenticator, err := auth.NewStaticTokenAuthenticator(token, principal)
	if err != nil {
		t.Fatal(err)
	}
	mux := httpapi.NewHandler(store, authenticator, httpapi.Options{Version: "test"})
	if err := registerProductRoutes(t.Context(), mux, store, authenticator, principal, time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	for _, mid := range []string{"42", "43"} {
		requestJSON(t, mux, token, "PUT", "/api/v1/sources/bilibili/accounts/bilibili-"+mid, fmt.Sprintf(`{"platformAccountId":%q}`, mid), 200)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	bridge := newManagedExtension(ctx, store, authenticator, principal.ID, token, io.Discard)
	bridge.register(mux)
	return localExtensionFixture{t: t, bridge: bridge, handler: bridge.withBridge(mux), apiToken: token, mid: "42", epoch: "1", store: store}
}

func (f localExtensionFixture) send(route, origin, token, body string, status int) *httptest.ResponseRecorder {
	f.t.Helper()
	return f.sendOnHost(route, managedExtensionAddress, origin, token, body, status)
}

func (f localExtensionFixture) sendOnHost(route, host, origin, token, body string, status int) *httptest.ResponseRecorder {
	f.t.Helper()
	method, target, _ := strings.Cut(route, " ")
	req := httptest.NewRequest(method, "http://"+host+target, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:12000"
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("X-Bili-Account-MID", f.mid)
	req.Header.Set("X-Bili-Session-Epoch", f.epoch)
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, req)
	if w.Code != status {
		f.t.Fatalf("%s: status %d want %d: %s", route, w.Code, status, w.Body)
	}
	return w
}

func (f localExtensionFixture) expectApproved(response *httptest.ResponseRecorder, approved bool) {
	f.t.Helper()
	var result struct {
		APIVersion string `json:"apiVersion"`
		Data       struct {
			Approved *bool `json:"approved"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || result.APIVersion != "v1" || result.Data.Approved == nil || *result.Data.Approved != approved {
		f.t.Fatalf("wrong approval: %s (%v)", response.Body, err)
	}
	if origin := response.Header().Get("Access-Control-Allow-Origin"); origin != managedExtensionOrigin {
		f.t.Fatalf("wrong proposal response origin: %s", origin)
	}
}

func (f localExtensionFixture) expectProposal(response *httptest.ResponseRecorder, expected *extensionPairingRequest) {
	f.t.Helper()
	var result struct {
		Data struct {
			Proposal *extensionPairingRequest `json:"proposal"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		f.t.Fatal(err)
	}
	proposal := result.Data.Proposal
	if (expected == nil) != (proposal == nil) || expected != nil && *expected != *proposal {
		f.t.Fatal("wrong pending browser proposal")
	}
}

func (f localExtensionFixture) exchange(device localFixtureDevice) string {
	f.t.Helper()
	response := f.send("POST /api/auth/extension-token", managedExtensionOrigin, "", device.exchangeBody(), 200)
	var token struct{ Token string }
	if err := json.Unmarshal(response.Body.Bytes(), &token); err != nil || token.Token == "" {
		f.t.Fatal("extension exchange did not return a token")
	}
	return token.Token
}

type localFixtureDevice struct {
	request extensionPairingRequest
	secret  string
}

func fixtureDevice(mid, secret string) localFixtureDevice {
	return localFixtureDevice{request: extensionPairingRequest{MID: mid, DeviceRecord: fmt.Sprintf("0123456789ab:%x", sha256.Sum256([]byte(secret)))}, secret: secret}
}

func (d localFixtureDevice) body() string { b, _ := json.Marshal(d.request); return string(b) }

func (d localFixtureDevice) exchangeBody() string {
	return fmt.Sprintf(`{"key":%q}`, "obc_ext_0123456789ab."+d.secret)
}

func (d localFixtureDevice) activation() string { return d.request.MID + " " + d.request.DeviceRecord }
