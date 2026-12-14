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

	principal := sourceapi.Principal{ID: "local-app", AllowedSources: []string{"bilibili"}, RecommendationProfile: true}
	const token = "0123456789abcdef0123456789abcdef"
	authenticator, err := auth.NewStaticTokenAuthenticator(token, principal)
	if err != nil {
		t.Fatal(err)
	}
	mux := httpapi.NewHandler(store, authenticator, httpapi.Options{Version: "test"})
	if err := registerProductRoutes(t.Context(), mux, store, authenticator, principal, time.UnixMilli(1_800_000_000_000), nil); err != nil {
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

func TestPairedExtensionIngestsEventsWithoutCookieHandoff(t *testing.T) {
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
		RequireActivation: true,
	}, token, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	mux := httpapi.NewHandler(store, authenticator, httpapi.Options{Version: "test"})
	if err := registerProductRoutes(t.Context(), mux, store, authenticator, principal, time.UnixMilli(1_800_000_000_000), &extensionbridge.Options{
		Pairing: pairing, Repository: store, Origin: origin,
	}); err != nil {
		t.Fatal(err)
	}
	accountPath := "/api/v1/sources/bilibili/accounts/bilibili-42"
	requestJSON(t, mux, token, http.MethodPut, accountPath, `{"platformAccountId":"42"}`, http.StatusOK)
	send := func(method, path, origin, bearer, body string, want int) []byte {
		t.Helper()
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.RemoteAddr = "127.0.0.1:41000"
		request.Header.Set("Origin", origin)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+bearer)
		request.Header.Set("X-Bili-Account-MID", "42")
		request.Header.Set("X-Bili-Session-Epoch", "1")
		response := httptest.NewRecorder()
		pairing.WithCORS(mux).ServeHTTP(response, request)
		if response.Code != want {
			t.Fatalf("%s %s: got %d, want %d", method, path, response.Code, want)
		}
		return response.Body.Bytes()
	}
	const exchangePath = "/api/auth/extension-token"
	pairBody := `{"key":"obc_ext_` + keyID + "." + secret + `"}`
	send(http.MethodPost, exchangePath, origin, "", pairBody, http.StatusForbidden)
	pairing.Activate()
	send(http.MethodPost, exchangePath, "chrome-extension://abcdefghijklmnopabcdefghijklmnop", "", pairBody, http.StatusForbidden)
	var paired struct{ Token string }
	if err := json.Unmarshal(send(http.MethodPost, exchangePath, origin, "", pairBody, http.StatusOK), &paired); err != nil || paired.Token == "" {
		t.Fatal("extension exchange did not return a bearer")
	}
	send(http.MethodPost, "/api/bilibili/session", origin, paired.Token, "", http.StatusNoContent)
	send(http.MethodGet, "/api/bilibili/cookie", origin, paired.Token, "", http.StatusServiceUnavailable)
	send(http.MethodGet, "/api/sources/bili/next-task", origin, paired.Token, "", http.StatusNoContent)
	body := `{"events":[{"event_id":"fixture-like","source_platform":"bilibili","type":"like","timestamp":1730000000123,"metadata":{"content_id":"BV1AbCdEfGhJ"}}]}`
	var receipt struct{ Accepted int }
	if err := json.Unmarshal(send(http.MethodPost, "/api/events", origin, paired.Token, body, http.StatusOK), &receipt); err != nil || receipt.Accepted != 1 {
		t.Fatal("the browser event was not accepted")
	}
	requestJSON(t, mux, paired.Token, http.MethodGet, accountPath+"/profile", "", http.StatusUnauthorized)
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
