package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	rec "github.com/CKopoer/BiliSail/backend/internal/recommendation"
)

func TestKeywordParserPreservesDeclineOmissionAndExplore(t *testing.T) {
	for _, tc := range []struct {
		payload string
		present bool
		words   []string
	}{
		{`{"bilibili":[]}`, true, []string{}},
		{`{"youtube":["other"]}`, false, []string{}},
		{`{"bilibili":null}`, false, []string{}},
		{"```json\n{\"bilibili\":[\" 夜景  摄影 \",\"夜景 摄影\",42,{}]}\n```", true, []string{"夜景 摄影", "42"}},
	} {
		plan, err := parseKeywordPlan(tc.payload, "bilibili", 30, false)
		if err != nil || plan.Present != tc.present || !slices.Equal(plan.Keywords, tc.words) {
			t.Fatalf("payload=%s plan=%+v err=%v", tc.payload, plan, err)
		}
	}
	plan, err := parseKeywordPlan(`{"bilibili":[],"explore_domains":[{"domain":"x","queries":["声音 采样 纪录片"]}]}`, "bilibili", 30, true)
	if err != nil || !slices.Equal(plan.Explore, []string{"声音 采样 纪录片"}) {
		t.Fatalf("explore=%+v err=%v", plan, err)
	}
}

func TestKeywordProfileSummaryExcludesVolatileAndPrivateFields(t *testing.T) {
	view := profile.View{Core: profile.Core{Portrait: "portrait-secret", Traits: []string{"trait-secret"}},
		Surface: profile.Surface{Context: "session-secret"}, Interests: []profile.Topic{
			{Name: "public-topic", Polarity: "prefer", Weight: 0.9}, {Name: "private-topic", Polarity: "prefer", LocalOnly: true},
		}, Awareness: []profile.Awareness{{Topic: "awareness-secret"}}}
	raw, _ := json.Marshal(keywordProfileSummary(view, false))
	for _, secret := range []string{"portrait-secret", "trait-secret", "session-secret", "private-topic", "awareness-secret"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("private context reached keyword summary: %s", raw)
		}
	}
	provider := keywordProvider{config: RoleConfig{BaseURL: "http://localhost:1234/v1", Model: "fixture"}}
	key := provider.CacheKey(view)
	view.SourceCursor = 999
	view.Surface.Context = "new-session"
	view.Core.Portrait = "new-portrait"
	view.Interests[0].LastAtMs = 100
	if provider.CacheKey(view) != key {
		t.Fatal("volatile context changed the query cache key")
	}
}

func TestKeywordProviderSendsMergedSearchRequest(t *testing.T) {
	var input struct {
		Messages  []chatMessage `json:"messages"`
		MaxTokens int           `json:"max_tokens"`
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Error(err)
		}
		fmt.Fprint(w, `{"choices":[{"finish_reason":"stop","message":{"content":"{\"bilibili\":[\"人像 布光 教程\"]}"}}]}`)
	}))
	defer server.Close()
	provider := keywordProvider{config: RoleConfig{BaseURL: server.URL + "/v1", Model: "fixture"}}
	plan, err := provider.Plan(context.Background(), rec.KeywordRequest{Scope: profile.Scope{Source: "bilibili"}, Need: 30,
		Pool: rec.KeywordPoolSnapshot{Target: 300}, RecentKeywords: []string{"夜景 测评"}})
	if err != nil || !slices.Equal(plan.Keywords, []string{"人像 布光 教程"}) {
		t.Fatalf("plan=%+v err=%v", plan, err)
	}
	if input.MaxTokens != 8192 || len(input.Messages) != 2 || !strings.Contains(input.Messages[1].Content, "<platforms>") || !strings.Contains(input.Messages[1].Content, "夜景 测评") {
		t.Fatalf("request=%+v", input)
	}
}
