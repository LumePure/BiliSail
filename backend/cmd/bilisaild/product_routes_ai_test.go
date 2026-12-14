package main

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/CKopoer/BiliSail/backend/internal/auth"
	"github.com/CKopoer/BiliSail/backend/internal/httpapi"
	"github.com/CKopoer/BiliSail/backend/internal/sqlite"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

func TestRegisteredProductRoutesExposePrincipalScopedAIConfig(t *testing.T) {
	store, err := sqlite.Open(filepath.Join(t.TempDir(), "runtime.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	principal := sourceapi.Principal{
		ID:                    "local-app",
		AllowedSources:        []string{"bilibili"},
		RecommendationProfile: true,
	}
	const token = "0123456789abcdef0123456789abcdef"
	authenticator, err := auth.NewStaticTokenAuthenticator(token, principal)
	if err != nil {
		t.Fatal(err)
	}
	mux := httpapi.NewHandler(store, authenticator, httpapi.Options{Version: "test"})
	if err := registerProductRoutes(t.Context(), mux, store, authenticator, principal, time.UnixMilli(1_800_000_000_000), nil); err != nil {
		t.Fatal(err)
	}

	requestJSON(t, mux, "", http.MethodGet, "/api/v1/ai/status", "", http.StatusUnauthorized)
	body := requestJSON(t, mux, token, http.MethodGet, "/api/v1/ai/status", "", http.StatusOK)
	var envelope struct {
		Data struct {
			Chat struct {
				Configured bool `json:"configured"`
			} `json:"chat"`
			Embedding struct {
				Configured bool `json:"configured"`
			} `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Data.Chat.Configured || envelope.Data.Embedding.Configured {
		t.Fatalf("AI providers must be unconfigured before the client restores secrets: %s", body)
	}
}
