package recommendationapi_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CKopoer/BiliSail/backend/internal/auth"
	rec "github.com/CKopoer/BiliSail/backend/internal/recommendation"
	api "github.com/CKopoer/BiliSail/backend/internal/recommendationapi"
	"github.com/CKopoer/BiliSail/backend/internal/sqlite"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

func TestSourceBearerAndLegacyExtensionCannotUsePersonalRoutes(t *testing.T) {
	token := strings.Repeat("source-only", 4)
	authenticator, err := auth.NewStaticTokenAuthenticator(token, sourceapi.Principal{ID: "owner", AllowedSources: []string{"demo"}})
	if err != nil {
		t.Fatal(err)
	}
	// Requests without the personal capability must be rejected before dispatch.
	mux := api.NewHandler(nil, authenticator)
	secret := "extension-fixture"
	ext, err := auth.NewExtension(auth.ExtensionConfig{
		Record:      fmt.Sprintf("abc123def456:%x", sha256.Sum256([]byte(secret))),
		Origin:      "chrome-extension://abcdefghijklmnopabcdefghijklmnop",
		PrincipalID: "owner", SourceID: "demo", AccountID: "reader",
	}, token, nil)
	if err != nil {
		t.Fatal(err)
	}
	ext.Register(mux)
	send := func(method, path, credential, body string, want int) []byte {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+credential)
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		if res.Code != want {
			t.Fatalf("%s %s: status %d want %d: %s", method, path, res.Code, want, res.Body)
		}
		return res.Body.Bytes()
	}
	var exchanged struct{ Token string }
	err = json.Unmarshal(send(http.MethodPost, "/api/auth/extension-token", token,
		`{"key":"obc_ext_abc123def456.`+secret+`"}`, 200), &exchanged)
	if err != nil || exchanged.Token == "" {
		t.Fatalf("fixture pairing did not issue a token: %v", err)
	}
	base := "/api/v1/sources/demo/accounts/reader"
	send(http.MethodGet, base+"/profile", exchanged.Token, "", 401)
	send(http.MethodPatch, base+"/profile", token, "", 403)
	send(http.MethodPost, base+"/recommendations", token, "", 403)
}

func TestAccountRoutesRequireAuthorizationAndRoundTrip(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "runtime.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	_, err = db.UpsertCapabilities(ctx, "owner", "demo", sourceapi.Capabilities{SourceVersion: "fixture", CandidateTypes: []string{"video"}}, now.UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.UpsertAccount(ctx, "owner", "demo", "reader", "fixture-1", "", now.UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.IngestCandidates(ctx, "owner", "demo", "reader", sourceapi.CandidateBatch{IdempotencyKey: "seed", Items: []sourceapi.CandidateInput{{PlatformItemID: "x", Title: "Woodwork", Kind: "video", URL: "https://example.test/x", Metadata: json.RawMessage(`{"topics":["woodwork"]}`)}}}, now.UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("fixture", 8)
	authenticator, err := auth.NewStaticTokenAuthenticator(token, sourceapi.Principal{ID: "owner", AllowedSources: []string{"demo"}, RecommendationProfile: true})
	if err != nil {
		t.Fatal(err)
	}
	handler := api.NewHandler(rec.New(db, db, rec.Options{Now: func() time.Time { return now }}), authenticator)
	path := "/api/v1/sources/demo/accounts/reader"
	request := func(method, path, body string, auth bool, status int) json.RawMessage {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if auth {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s status %d want %d: %s", method, path, w.Code, status, w.Body)
		}
		var result struct {
			APIVersion string          `json:"apiVersion"`
			Data       json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.APIVersion != "v1" {
			t.Fatalf("bad envelope %q: %v", w.Body, err)
		}
		return result.Data
	}
	request(http.MethodGet, path+"/profile", "", false, 401)
	request(http.MethodGet, "/api/v1/sources/other/accounts/reader/profile", "", true, 403)
	request(http.MethodGet, strings.Replace(path, "/reader", "/wrong", 1)+"/profile", "", true, 403)
	request(http.MethodPatch, path+"/profile", `{"surface":{"cognitiveStyle":["visual"]}}`, true, 200)
	request(http.MethodPatch, path+"/profile", `{"cookie":"forbidden"}`, true, 400)
	raw := request(http.MethodPost, path+"/recommendations", `{}`, true, 201)
	var run rec.Run
	if err := json.Unmarshal(raw, &run); err != nil || run.Count != 1 || run.ID == "" {
		t.Fatalf("run=%s err=%v", raw, err)
	}
	base := path + "/recommendations/" + run.ID
	raw = request(http.MethodGet, base+"?limit=1", "", true, 200)
	var page rec.Page
	if err := json.Unmarshal(raw, &page); err != nil || len(page.Items) != 1 || page.Items[0].Candidate.CandidateID != "demo:x" {
		t.Fatalf("page=%s err=%v", raw, err)
	}
	request(http.MethodPost, base+"/impressions", `{"ranks":[1,2]}`, true, 404)
	raw = request(http.MethodGet, base+"/history", "", true, 200)
	if strings.Contains(string(raw), "impressedAtMs") {
		t.Fatalf("partial batch committed: %s", raw)
	}
	request(http.MethodPost, base+"/impressions", `{"ranks":[1]}`, true, 200)
	feedback := fmt.Sprintf("%s/feedback/%d", base, 1)
	request(http.MethodPut, feedback, `{"kind":"dislike"}`, true, 200)
	raw = request(http.MethodGet, base, "", true, 200)
	if !strings.Contains(string(raw), `"items":[]`) {
		t.Fatalf("disliked candidate leaked: %s", raw)
	}
	request(http.MethodDelete, feedback, "", true, 200)
	request(http.MethodPut, path+"/profile/corrections", `{"topic":"woodwork","polarity":"avoid"}`, true, 200)
	raw = request(http.MethodPost, path+"/profile/rebuild", `{}`, true, 200)
	if !strings.Contains(string(raw), `"cognitiveStyle":["visual"]`) || !strings.Contains(string(raw), `"polarity":"avoid"`) {
		t.Fatalf("profile lost edits: %s", raw)
	}
}
