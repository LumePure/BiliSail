package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestExtensionSessionEpochInvalidatesOldBearerAfterRestart(t *testing.T) {
	const (
		apiToken = "0123456789abcdef0123456789abcdef"
		origin   = "chrome-extension://cdfjfkdjjhdaccbldipkjhpibnfbiamg"
		secret   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		record   = "0123456789ab:ffe054fe7ae0cb6dc65c3af9b61d5209f439851db43d0ba5997337df154668eb"
	)
	now := time.Unix(1_800_000_000, 0)
	newPairing := func(epoch string, requireActivation bool) *Extension {
		pairing, err := NewExtension(ExtensionConfig{
			Record: record, Origin: origin, PrincipalID: "local-owner",
			SourceID: "bilibili", AccountID: "bilibili-42", SessionEpoch: epoch,
			RequireActivation: requireActivation,
		}, apiToken, func() time.Time { return now })
		if err != nil {
			t.Fatal(err)
		}
		return pairing
	}
	exchange := func(pairing *Extension) string {
		mux := http.NewServeMux()
		pairing.Register(mux)
		request := httptest.NewRequest("POST", "/api/auth/extension-token", strings.NewReader(`{"key":"obc_ext_0123456789ab.`+secret+`"}`))
		request.Header.Set("Origin", origin)
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, request)
		if response.Code != 200 {
			t.Fatalf("extension key exchange returned %d: %s", response.Code, response.Body.String())
		}
		var body struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || body.Token == "" {
			t.Fatalf("extension exchange returned no token: %s", response.Body.String())
		}
		return body.Token
	}
	first := newPairing("launch-1", false)
	second := newPairing("launch-2", true)
	oldToken := exchange(first)
	pending := httptest.NewRequest("POST", "/api/auth/extension-token", strings.NewReader(`{"key":"obc_ext_0123456789ab.`+secret+`"}`))
	pending.Header.Set("Origin", origin)
	mux := http.NewServeMux()
	second.Register(mux)
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, pending)
	if response.Code != http.StatusForbidden {
		t.Fatalf("extension key exchange returned %d before activation", response.Code)
	}
	second.Activate()
	newToken := exchange(second)
	if oldToken == newToken {
		t.Fatal("new app session epoch produced the previous extension token")
	}
	request := httptest.NewRequest("GET", "/api/runtime-stream", nil)
	request.Header.Set("Origin", origin)
	request.Header.Set("Authorization", "Bearer "+oldToken)
	if _, err := second.AuthorizeHTTP(request); err == nil {
		t.Fatal("old app session token remained valid after restart")
	}
	request.Header.Set("Authorization", "Bearer "+newToken)
	if _, err := second.AuthorizeHTTP(request); err != nil {
		t.Fatalf("new app session token was rejected: %v", err)
	}
}
