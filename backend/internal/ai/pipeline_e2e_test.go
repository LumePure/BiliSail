package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CKopoer/BiliSail/backend/internal/auth"
	"github.com/CKopoer/BiliSail/backend/internal/httpapi"
	"github.com/CKopoer/BiliSail/backend/internal/profile"
	rec "github.com/CKopoer/BiliSail/backend/internal/recommendation"
	"github.com/CKopoer/BiliSail/backend/internal/recommendationapi"
	"github.com/CKopoer/BiliSail/backend/internal/sqlite"
	"github.com/CKopoer/BiliSail/backend/platform/bilibili"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

// The source worker and model are replayable boundaries. Every pipeline stage
// runs its production Go implementation and persists into the same database.
func TestBilibiliDiscoveryFeedbackPipelineEndToEnd(t *testing.T) {
	var clock atomic.Int64
	clock.Store(time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC).UnixMilli())
	now := func() time.Time { return time.UnixMilli(clock.Load()) }
	scope := profile.Scope{Principal: "owner", Source: "bilibili", Account: "bilibili-42"}
	principal := sourceapi.Principal{ID: "owner", AllowedSources: []string{"bilibili"}, RecommendationProfile: true}
	var keywordCalls, evaluationCalls, expressionCalls, feedbackCalls atomic.Int32
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []chatMessage `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Messages) != 2 {
			t.Errorf("model request invalid: %v", err)
			w.WriteHeader(400)
			return
		}
		system, prompt := body.Messages[0].Content, body.Messages[1].Content
		var output any
		switch {
		case system == keywordPrompt:
			keywordCalls.Add(1)
			word := "小木凳 榫卯 教程"
			if strings.Contains(prompt, "本地 ai 部署") {
				word = "本地 大模型 私有部署"
			}
			output = map[string]any{"bilibili": []string{word}, "explore_domains": []any{}}
		case system == discoveryPrompt:
			evaluationCalls.Add(1)
			var batch struct {
				Items []discoveryItem `json:"items"`
			}
			_, payload, _ := strings.Cut(prompt, "<content_batch>\n")
			if err := json.Unmarshal([]byte(strings.TrimSuffix(payload, "\n</content_batch>")), &batch); err != nil {
				t.Error(err)
			}
			rows := []map[string]any{}
			for _, item := range batch.Items {
				group := "木工结构"
				score := 0.80
				if strings.Contains(item.Title, "部署") {
					group = "本地 ai 部署"
					score = 0.98
				}
				rows = append(rows, map[string]any{"id": item.ID, "score": score, "reason": "内部诊断", "topic_group": group,
					"style_key": "hands_on", "temporal_class": "evergreen", "temporal_confidence": 0.9,
					"temporal_validity_mode": "none", "temporal_scope": "none", "temporal_state": "unknown"})
			}
			output = map[string]any{"results": rows}
		case system == expressionPrompt:
			expressionCalls.Add(1)
			_, payload, _ := strings.Cut(prompt, "<content_batch>\n")
			var items []expressionItem
			if err := json.Unmarshal([]byte(strings.TrimSuffix(payload, "\n</content_batch>")), &items); err != nil {
				t.Error(err)
			}
			rows := []map[string]any{}
			for _, item := range items {
				rows = append(rows, map[string]any{"id": item.ID, "expression": item.Title + "，可以跟着完成具体步骤。", "topic_label": item.Group})
			}
			output = map[string]any{"results": rows}
		case strings.HasPrefix(system, "Update the supplied viewing profile"):
			feedbackCalls.Add(1)
			var feedback struct {
				Items []profile.Evidence `json:"newFeedback"`
			}
			if err := json.Unmarshal([]byte(prompt), &feedback); err != nil {
				t.Error(err)
			}
			ids := make([]string, 0, len(feedback.Items))
			for _, item := range feedback.Items {
				ids = append(ids, item.ID)
			}
			if len(ids) != 3 {
				t.Errorf("feedback batch had %d items", len(ids))
			}
			output = map[string]any{"layers": map[string]any{}, "evidenceIds": map[string]any{},
				"interests": []map[string]any{{"name": "本地 AI 部署", "polarity": "prefer", "evidenceIds": ids}}}
		default:
			t.Errorf("unexpected model stage: %.90s", system)
			w.WriteHeader(400)
			return
		}
		content, _ := json.Marshal(output)
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": string(content)}}}})
	}))
	defer model.Close()
	path := filepath.Join(t.TempDir(), "pipeline.sqlite")
	var store *sqlite.Store
	var recommendations *rec.Service
	var aiService *Service
	var handler http.Handler
	open := func() {
		var err error
		store, err = sqlite.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = store.UpsertCapabilities(t.Context(), "owner", "bilibili", bilibili.Capabilities(), clock.Load()); err != nil {
			t.Fatal(err)
		}
		if _, err = store.UpsertAccount(t.Context(), "owner", "bilibili", "bilibili-42", "42", "", clock.Load()); err != nil {
			t.Fatal(err)
		}
		recommendations = rec.New(store, store, rec.Options{Now: now, Background: store})
		aiService = NewService(store, recommendations, now)
		authenticator, err := auth.NewStaticTokenAuthenticator(routeTestToken, principal)
		if err != nil {
			t.Fatal(err)
		}
		mux := httpapi.NewHandler(store, authenticator, httpapi.Options{Version: "pipeline-test"})
		for pattern, route := range recommendationapi.Routes(recommendations, authenticator) {
			mux.Handle(pattern, route)
		}
		for pattern, route := range aiService.AIHandlers(authenticator) {
			mux.Handle(pattern, route)
		}
		handler = mux
		if _, err = aiService.SetConfig(t.Context(), RuntimeConfig{Chat: RoleConfig{BaseURL: model.URL + "/v1", Model: "replay"}}); err != nil {
			t.Fatal(err)
		}
	}
	open()
	defer func() { store.Close() }()
	call := func(method, path, body string) json.RawMessage {
		t.Helper()
		response := doAPI(handler, method, path, body, routeTestToken)
		if response.Code < 200 || response.Code >= 300 {
			t.Fatalf("%s %s = %d %s", method, path, response.Code, response.Body.String())
		}
		var envelope struct {
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
			t.Fatal(err)
		}
		return envelope.Data
	}
	call("PUT", accountPath+"/profile/corrections", `{"topic":"木工","polarity":"prefer"}`)
	hints := call("GET", accountPath+"/profile/discovery", "")
	if !strings.Contains(string(hints), "小木凳 榫卯 教程") {
		t.Fatalf("executable keyword absent: %s", hints)
	}
	call("POST", accountPath+"/profile/refresh", `{}`)

	// Execute the claimed search with the source API used by native workers.
	deliver := func(ids, titles []string) {
		t.Helper()
		raw := call("POST", accountPath+"/tasks:claim", `{"leaseDurationMs":120000,"discoveryOnly":true}`)
		var lease sourceapi.TaskLease
		if err := json.Unmarshal(raw, &lease); err != nil || lease.Task.TaskID == "" {
			t.Fatalf("source work missing: %s %v", raw, err)
		}
		var payload map[string]any
		if err := json.Unmarshal(lease.Task.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		items := make([]sourceapi.CandidateInput, 0, len(ids))
		for i, id := range ids {
			meta, _ := json.Marshal(map[string]any{"discoveryStrategy": payload["discoveryStrategy"], "topics": []string{titles[i]}, "sourceQuery": payload["query"]})
			items = append(items, sourceapi.CandidateInput{PlatformItemID: id, Kind: "video", Visibility: "public",
				URL: "https://www.bilibili.com/video/" + id, Title: titles[i], Metadata: meta})
		}
		batch, _ := json.Marshal(sourceapi.CandidateBatch{IdempotencyKey: "source-" + lease.Task.TaskID, Items: items})
		call("POST", accountPath+"/candidates:batch", string(batch))
		result, _ := json.Marshal(sourceapi.TaskResultInput{LeaseToken: lease.LeaseToken,
			TaskOutcome: sourceapi.TaskOutcome{ResultID: "source-result", Status: sourceapi.TaskSucceeded, Payload: json.RawMessage(`{}`)}})
		call("POST", accountPath+"/tasks/"+lease.Task.TaskID+"/result", string(result))
	}
	deliver([]string{"BV1xx411c7mD", "BV1xx411c7mE", "BV1xx411c7mF"}, []string{"木凳榫卯步骤", "木桌结构拆解", "木箱装配教程"})
	status := call("POST", accountPath+"/profile/refresh", `{}`)
	if !strings.Contains(string(status), `"available":3`) {
		t.Fatalf("pool was not copy-ready: %s", status)
	}
	var run rec.Run
	if err := json.Unmarshal(call("POST", accountPath+"/recommendations", `{"discovery":true,"idempotencyKey":"pipeline-first"}`), &run); err != nil {
		t.Fatal(err)
	}
	var page rec.Page
	if err := json.Unmarshal(call("GET", accountPath+"/recommendations/"+run.ID, ""), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 3 {
		t.Fatalf("first page has %d items", len(page.Items))
	}
	for _, item := range page.Items {
		if item.Expression == "" || item.TopicLabel == "" || strings.Contains(item.Expression, "内部诊断") {
			t.Fatalf("copy not ready: %+v", item)
		}
		call("PUT", fmt.Sprintf("%s/recommendations/%s/feedback/%d", accountPath, run.ID, item.Rank), `{"kind":"like"}`)
	}
	clock.Add(6000)
	background, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); recommendations.RunBackground(background, principal) }()
	defer func() { cancel(); <-done }()
	deadline := time.Now().Add(3 * time.Second)
	foundNewQuery := false
	for time.Now().Before(deadline) {
		tasks, err := store.DiscoveryTasks(t.Context(), scope, clock.Load())
		if err != nil {
			t.Fatal(err)
		}
		for _, task := range tasks {
			if strings.Contains(string(task.Payload), "本地 大模型 私有部署") {
				foundNewQuery = true
			}
		}
		if foundNewQuery {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if !foundNewQuery || feedbackCalls.Load() != 1 {
		t.Fatalf("background learning/refill not completed: feedback=%d newQuery=%v", feedbackCalls.Load(), foundNewQuery)
	}
	if !strings.Contains(string(call("GET", accountPath+"/profile", "")), "本地 ai 部署") {
		t.Fatal("feedback topic missing from profile")
	}
	// The committed cursor and ready pool survive a server restart.
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	open()
	learned, err := recommendations.LearnFeedback(t.Context(), principal, scope, true)
	if err != nil || learned.Triggered || feedbackCalls.Load() != 1 {
		t.Fatalf("feedback replayed after restart: %+v %v", learned, err)
	}
	deliver([]string{"BV1xx411c7mG"}, []string{"本地 AI 部署完整步骤"})
	call("POST", accountPath+"/profile/refresh", `{}`)
	if err := json.Unmarshal(call("POST", accountPath+"/recommendations", `{"discovery":true,"idempotencyKey":"pipeline-next"}`), &run); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(call("GET", accountPath+"/recommendations/"+run.ID, ""), &page); err != nil {
		t.Fatal(err)
	}
	hasNew := false
	for _, entry := range page.Items {
		if entry.Candidate.PlatformItemID == "BV1xx411c7mG" && entry.Expression != "" {
			hasNew = true
		}
	}
	if !hasNew {
		t.Fatal("updated query did not reach the next recommendation")
	}
	if keywordCalls.Load() < 2 || evaluationCalls.Load() < 2 || expressionCalls.Load() < 2 {
		t.Fatalf("stages not exercised: keywords=%d eval=%d copy=%d", keywordCalls.Load(), evaluationCalls.Load(), expressionCalls.Load())
	}
}
