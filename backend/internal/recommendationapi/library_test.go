package recommendationapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CKopoer/BiliSail/backend/internal/auth"
	"github.com/CKopoer/BiliSail/backend/internal/recommendation"
	"github.com/CKopoer/BiliSail/backend/internal/recommendationapi"
	"github.com/CKopoer/BiliSail/backend/internal/sqlite"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

func TestRecommendationLibraryRestoresAnAccountScopedItemAfterRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "library.sqlite")
	store, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	caps := sourceapi.Capabilities{SourceVersion: "v1", CandidateTypes: []string{"video"}}
	if _, err := store.UpsertCapabilities(ctx, "owner", "bilibili", caps, 1); err != nil {
		t.Fatal(err)
	}
	for _, account := range []string{"42", "43"} {
		if _, err := store.UpsertAccount(ctx, "owner", "bilibili", account, account, "", 1); err != nil {
			t.Fatal(err)
		}
	}
	const id = "BV1xx411c7mD"
	const candidatePath = "/bilibili:" + id
	batch := sourceapi.CandidateBatch{IdempotencyKey: "fixture", Items: []sourceapi.CandidateInput{
		{PlatformItemID: id, Kind: "video", Title: "Saved video", URL: "https://www.bilibili.com/video/" + id},
		{PlatformItemID: "BV1qq411c7mD", Kind: "video", Title: "Other video", URL: "https://www.bilibili.com/video/BV1qq411c7mD"},
	}}
	if _, err := store.IngestCandidates(ctx, "owner", "bilibili", "42", batch, 1); err != nil {
		t.Fatal(err)
	}
	const bearer = "recommendation-library-fixture-token"
	authn, err := auth.NewStaticTokenAuthenticator(bearer, sourceapi.Principal{
		ID: "owner", AllowedSources: []string{"bilibili"}, RecommendationProfile: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	var mux http.Handler
	mount := func() {
		mux = recommendationapi.NewHandler(recommendation.New(store, store, recommendation.Options{}), authn)
	}
	mount()
	send := func(method, path, body string, status int) string {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+bearer)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, rec.Code, status, rec.Body)
		}
		return rec.Body.String()
	}
	const account = "/api/v1/sources/bilibili/accounts/42"
	const library = account + "/recommendation-library"
	const favorite = library + "/favorite" + candidatePath
	const watchLater = library + "/watch-later" + candidatePath
	send("PUT", favorite, "", 200)
	send("PUT", watchLater, "", 200)
	send("PATCH", watchLater, `{"nativeAction":"add","nativeStatus":"succeeded"}`, 200)
	send("DELETE", watchLater, "", 200)
	if !strings.Contains(send("GET", library+"/favorite", "", 200), "Saved video") {
		t.Fatal("removing watch later also removed the favorite")
	}
	if strings.Contains(send("GET", library+"/watch-later", "", 200), "Saved video") {
		t.Fatal("removed item is still in watch later")
	}
	send("PUT", "/api/v1/sources/bilibili/accounts/43/recommendation-library/favorite"+candidatePath, "", 404)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	mount()
	if !strings.Contains(send("GET", library+"/removed", "", 200), "Saved video") {
		t.Fatal("removal did not survive restart")
	}
	if !strings.Contains(send("PUT", watchLater, "", 200), `"nativeStatus":"succeeded"`) {
		t.Fatal("local restore did not preserve the independent native receipt")
	}
	if strings.Contains(send("GET", library+"/removed", "", 200), "Saved video") {
		t.Fatal("restored item is still marked removed")
	}
	var started struct {
		Data struct{ ID string }
	}
	if err := json.Unmarshal([]byte(send("POST", account+"/recommendations", "{}", 201)), &started); err != nil {
		t.Fatal(err)
	}
	run := account + "/recommendations/" + started.Data.ID
	send("POST", run+"/impressions", `{"ranks":[1,2]}`, 200)
	send("POST", run+"/opens/1", "", 200)
	send("PUT", run+"/feedback/1", `{"kind":"like"}`, 200)
	if !strings.Contains(send("GET", library+"/opened", "", 200), `"feedback":"like"`) {
		t.Fatal("explicit feedback replaced the open history")
	}
	if strings.Contains(send("GET", library+"/shown", "", 200), `"rank":1`) {
		t.Fatal("an opened item is listed as shown without an open")
	}
	var first struct {
		Data struct {
			NextCursor string
		}
	}
	if err := json.Unmarshal([]byte(send("GET", library+"/favorite?limit=1", "", 200)), &first); err != nil {
		t.Fatal(err)
	}
	if first.Data.NextCursor != "" {
		t.Fatal("one item should not require requesting an empty page")
	}
	send("PUT", run+"/feedback/2", `{"kind":"hide"}`, 200)
	if !strings.Contains(send("GET", library+"/dismissed", "", 200), `"feedback":"hide"`) {
		t.Fatal("hidden recommendation missing from removal history")
	}
	send("DELETE", run+"/feedback/2", "", 200)
	if strings.Contains(send("GET", library+"/dismissed", "", 200), `"feedback":"hide"`) {
		t.Fatal("retracted recommendation still marked hidden")
	}
}
