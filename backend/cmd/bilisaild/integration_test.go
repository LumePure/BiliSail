package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CKopoer/BiliSail/backend/extensionbridge"
	"github.com/CKopoer/BiliSail/backend/internal/auth"
	"github.com/CKopoer/BiliSail/backend/internal/httpapi"
	"github.com/CKopoer/BiliSail/backend/internal/sqlite"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

func TestRegisteredProductRoutesRunBilibiliCandidatesThroughRecommendations(t *testing.T) {
	store, err := sqlite.Open(filepath.Join(t.TempDir(), "runtime.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	principal := sourceapi.Principal{ID: "local-app", AllowedSources: []string{"bilibili"}}
	const token = "0123456789abcdef0123456789abcdef"
	authenticator, err := auth.NewStaticTokenAuthenticator(token, principal)
	if err != nil {
		t.Fatal(err)
	}
	mux := httpapi.NewHandler(store, authenticator, httpapi.Options{Version: "test"})
	if err := registerProductRoutes(mux, store, authenticator, principal, time.UnixMilli(1_800_000_000_000), nil); err != nil {
		t.Fatal(err)
	}

	accountPath := "/api/v1/sources/bilibili/accounts/bilibili-42"
	requestJSON(t, mux, token, http.MethodPut, accountPath, `{"platformAccountId":"42"}`, http.StatusOK)
	requestJSON(t, mux, token, http.MethodPost, accountPath+"/candidates:batch", `{"idempotencyKey":"feed-1","items":[{"platformItemId":"BV1xx411c7mD","kind":"video","visibility":"public","url":"https://www.bilibili.com/video/BV1xx411c7mD","title":"BiliSail candidate","metadata":{"authorName":"UP","durationMs":60000}}]}`, http.StatusOK)

	start := requestJSON(t, mux, token, http.MethodPost, accountPath+"/recommendations", `{"idempotencyKey":"run-1"}`, http.StatusCreated)
	var created struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(start, &created); err != nil {
		t.Fatal(err)
	}
	if created.Data.ID == "" {
		t.Fatalf("recommendation route returned no run ID: %s", start)
	}

	page := requestJSON(t, mux, token, http.MethodGet, accountPath+"/recommendations/"+created.Data.ID+"?limit=20", "", http.StatusOK)
	var result struct {
		Data struct {
			Items []struct {
				Candidate struct {
					CandidateID string `json:"candidateId"`
				} `json:"candidate"`
			} `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(page, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Data.Items) != 1 || result.Data.Items[0].Candidate.CandidateID != "bilibili:BV1xx411c7mD" {
		t.Fatalf("recommendation page did not preserve the registered Bilibili candidate: %s", page)
	}

	requestJSON(t, mux, "", http.MethodGet, "/api/v1/recommendation-features", "", http.StatusUnauthorized)
	requestJSON(t, mux, token, http.MethodGet, "/api/v1/recommendation-features", "", http.StatusOK)
}

func TestProductRoutesKeepLegacyBridgeClosedWithoutCookieHandoff(t *testing.T) {
	store, err := sqlite.Open(filepath.Join(t.TempDir(), "runtime.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	principal := sourceapi.Principal{ID: "local-app", AllowedSources: []string{"bilibili"}}
	const token = "0123456789abcdef0123456789abcdef"
	authenticator, err := auth.NewStaticTokenAuthenticator(token, principal)
	if err != nil {
		t.Fatal(err)
	}
	const origin = "chrome-extension://cdfjfkdjjhdaccbldipkjhpibnfbiamg"
	const keyID = "0123456789ab"
	const secret = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	digest := sha256.Sum256([]byte(secret))
	pairing, err := auth.NewExtension(auth.ExtensionConfig{
		Record: "0123456789ab:" + hex.EncodeToString(digest[:]),
		Origin: origin, PrincipalID: principal.ID, SourceID: "bilibili", AccountID: "bilibili-42",
	}, token, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	mux := httpapi.NewHandler(store, authenticator, httpapi.Options{Version: "test"})
	if err := registerProductRoutes(mux, store, authenticator, principal, time.UnixMilli(1_800_000_000_000), &extensionbridge.Options{
		Pairing: pairing, Repository: store, Origin: origin,
	}); err != nil {
		t.Fatal(err)
	}
	accountPath := "/api/v1/sources/bilibili/accounts/bilibili-42"
	requestJSON(t, mux, token, http.MethodPut, accountPath, `{"platformAccountId":"42"}`, http.StatusOK)
	for _, route := range []struct {
		method string
		path   string
	}{{http.MethodPost, "/api/auth/extension-token"}, {http.MethodGet, "/api/sources/bili/next-task"}, {http.MethodGet, "/api/events"}, {http.MethodGet, "/api/bilibili/cookie"}, {http.MethodPost, "/api/bilibili/cookie"}, {http.MethodGet, "/api/runtime-stream"}} {
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, httptest.NewRequest(route.method, route.path, nil))
		if response.Code != http.StatusNotFound {
			t.Errorf("legacy route %s %s returned %d without safe cookie handoff", route.method, route.path, response.Code)
		}
	}
}

func requestJSON(t *testing.T, handler http.Handler, token, method, path, body string, wantStatus int) []byte {
	t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != wantStatus {
		t.Fatalf("%s %s returned %d, want %d: %s", method, path, response.Code, wantStatus, response.Body.String())
	}
	return response.Body.Bytes()
}
