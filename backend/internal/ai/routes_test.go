package ai

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CKopoer/BiliSail/backend/internal/auth"
	"github.com/CKopoer/BiliSail/backend/internal/profile"
	"github.com/CKopoer/BiliSail/backend/internal/recommendation"
	"github.com/CKopoer/BiliSail/backend/internal/recommendationapi"
	"github.com/CKopoer/BiliSail/backend/internal/sqlite"
	"github.com/CKopoer/BiliSail/backend/platform/bilibili"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

type routeHarness struct {
	handler http.Handler
	service *Service
	store   *sqlite.Store
	auth    sourceapi.Authenticator
}

const routeTestToken = "route-test-token-for-ai-api-authentication"

func newRouteHarness(t *testing.T, model RoleConfig) routeHarness {
	t.Helper()
	store, err := sqlite.Open(t.TempDir() + "/ai.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if _, err := store.UpsertCapabilities(context.Background(), "owner", bilibili.SourceID, bilibili.Capabilities(), 1); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertAccount(context.Background(), "owner", bilibili.SourceID, "bilibili-42", "42", "test account", 1); err != nil {
		t.Fatal(err)
	}
	principal := sourceapi.Principal{ID: "owner", AllowedSources: []string{bilibili.SourceID}, RecommendationProfile: true}
	authenticator, err := auth.NewStaticTokenAuthenticator(routeTestToken, principal)
	if err != nil {
		t.Fatal(err)
	}
	recommendationService := recommendation.New(store, store, recommendation.Options{Now: func() time.Time { return time.UnixMilli(1000) }})
	service := NewService(store, recommendationService, func() time.Time { return time.UnixMilli(1000) })
	if model.BaseURL != "" {
		_, err := service.SetConfig(context.Background(), RuntimeConfig{Embedding: model})
		if err != nil {
			t.Fatal(err)
		}
	}
	mux := recommendationapi.NewHandler(recommendationService, authenticator)
	for pattern, handler := range service.AIHandlers(authenticator) {
		mux.Handle(pattern, handler)
	}
	return routeHarness{handler: mux, service: service, store: store, auth: authenticator}
}

func doAPI(handler http.Handler, method, path, body, token string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func TestAIConfigurationRoutesAreBearerOnlyAndNeverReturnTheAPIKey(t *testing.T) {
	h := newRouteHarness(t, RoleConfig{})
	path := "/api/v1/ai/config"
	if response := doAPI(h.handler, http.MethodGet, path, "", ""); response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET = %d", response.Code)
	}
	if response := doAPI(h.handler, http.MethodGet, path, "", routeTestToken); response.Code != http.StatusOK {
		t.Fatalf("authenticated GET = %d body=%s", response.Code, response.Body.String())
	}
	body := `{"chat":{"baseUrl":"http://localhost:11434/v1","model":"qwen"},"embedding":{"baseUrl":"http://localhost:11434/v1","model":"bge-m3","apiKey":"test-secret"}}`
	response := doAPI(h.handler, http.MethodPut, path, body, routeTestToken)
	if response.Code != http.StatusOK || strings.Contains(response.Body.String(), "test-secret") {
		t.Fatalf("PUT = %d body=%s", response.Code, response.Body.String())
	}
	var envelope struct {
		Data RedactedConfig `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if !envelope.Data.Embedding.KeyConfigured || envelope.Data.Chat.KeyConfigured {
		t.Fatalf("redacted data = %+v", envelope.Data)
	}
	if status := doAPI(h.handler, http.MethodGet, "/api/v1/ai/status", "", routeTestToken); status.Code != http.StatusOK {
		t.Fatalf("GET status = %d", status.Code)
	}
	sourceOnly, err := auth.NewStaticTokenAuthenticator(routeTestToken, sourceapi.Principal{ID: "owner", AllowedSources: []string{bilibili.SourceID}})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	for pattern, handler := range h.service.AIHandlers(sourceOnly) {
		mux.Handle(pattern, handler)
	}
	if denied := doAPI(mux, http.MethodPut, path, body, routeTestToken); denied.Code != http.StatusForbidden {
		t.Fatalf("source-only credentials changed model configuration: %d", denied.Code)
	}
	if missing := doAPI(h.handler, http.MethodGet, "/api/v1/sources/bilibili/accounts/bilibili-99/chat/conversations", "", routeTestToken); missing.Code != http.StatusForbidden {
		t.Fatalf("unbound account read: %d", missing.Code)
	}
}

func TestConfigRejectsRemoteHTTPAndRedirectOnProbe(t *testing.T) {
	h := newRouteHarness(t, RoleConfig{})
	bad := `{"chat":{"baseUrl":"http://model.example/v1","model":"model"},"embedding":{}}`
	response := doAPI(h.handler, http.MethodPut, "/api/v1/ai/config", bad, routeTestToken)
	if response.Code != http.StatusBadRequest || strings.Contains(response.Body.String(), "model.example") {
		t.Fatalf("remote HTTP config = %d body=%s", response.Code, response.Body.String())
	}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/redirected", http.StatusTemporaryRedirect)
	}))
	defer provider.Close()
	probe := map[string]any{"role": "embedding", "baseUrl": provider.URL, "model": "model", "apiKey": "secret"}
	encoded, _ := json.Marshal(probe)
	response = doAPI(h.handler, http.MethodPost, "/api/v1/ai/config/test", string(encoded), routeTestToken)
	if response.Code != http.StatusBadGateway || strings.Contains(response.Body.String(), "secret") {
		t.Fatalf("redirect probe = %d body=%s", response.Code, response.Body.String())
	}
}

func TestChatConfigurationLeavesRecommendationDirectorOffByDefault(t *testing.T) {
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "the director must not be called by default", http.StatusBadRequest)
	}))
	defer provider.Close()
	h := newRouteHarness(t, RoleConfig{})
	addCandidates(t, h)
	config := fmt.Sprintf(`{"chat":{"baseUrl":%q,"model":"chat"},"embedding":{}}`, provider.URL)
	assertCall(t, h, http.MethodPut, "/api/v1/ai/config", config, http.StatusOK, "chat")
	assertCall(t, h, http.MethodPost, accountPath+"/recommendations", `{"idempotencyKey":"director-default"}`, http.StatusCreated, `"directorMode":"off"`)
	assertCall(t, h, http.MethodGet, "/api/v1/ai/config", "", http.StatusOK, `"director":{"mode":"off","strategy":"agent_jev"}`)
	if calls.Load() != 0 {
		t.Fatalf("configured chat made %d unexpected model calls", calls.Load())
	}
}

func TestDirectorConfigurationRejectsMissingDependencies(t *testing.T) {
	h := newRouteHarness(t, RoleConfig{})
	const path = "/api/v1/ai/config"
	assertCall(t, h, http.MethodPut, path, `{"director":{"mode":"enforce","strategy":"agent_only"}}`, http.StatusBadRequest, "requires a chat model")
	assertCall(t, h, http.MethodPut, path, `{"chat":{"baseUrl":"http://localhost:11434/v1","model":"qwen"},"director":{"mode":"shadow"}}`, http.StatusBadRequest, "requires a Jev provider")
	assertCall(t, h, http.MethodGet, path, "", http.StatusOK, `"director":{"mode":"off","strategy":"agent_jev"}`)
}

func TestSemanticSearchReturns202UntilEveryCandidateIsIndexed(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/embeddings" {
			t.Fatalf("provider path = %s", r.URL.Path)
		}
		var request struct {
			Input []string `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Fatal(err)
		}
		data := make([]map[string]any, len(request.Input))
		for i := range request.Input {
			data[i] = map[string]any{"index": i, "embedding": []float32{1, 0}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer provider.Close()
	h := newRouteHarness(t, RoleConfig{BaseURL: provider.URL + "/v1", Model: "embedding"})
	_, err := h.store.IngestCandidates(context.Background(), "owner", bilibili.SourceID, "bilibili-42", sourceapi.CandidateBatch{IdempotencyKey: "batch-1", Items: []sourceapi.CandidateInput{{PlatformItemID: "a", Kind: "video", Visibility: "private", URL: "https://www.bilibili.com/video/BV1AbCdEfGhJ", Title: "A video"}}}, 2)
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/sources/bilibili/accounts/bilibili-42/semantic-search"
	request := `{"query":"science"}`
	first := doAPI(h.handler, http.MethodPost, path, request, routeTestToken)
	if first.Code != http.StatusAccepted || !strings.Contains(first.Body.String(), `"state":"indexing"`) {
		t.Fatalf("first search = %d body=%s", first.Code, first.Body.String())
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		status := doAPI(h.handler, http.MethodGet, "/api/v1/sources/bilibili/accounts/bilibili-42/embeddings:reindex", "", routeTestToken)
		if strings.Contains(status.Body.String(), `"state":"completed"`) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	second := doAPI(h.handler, http.MethodPost, path, request, routeTestToken)
	if second.Code != http.StatusOK || !strings.Contains(second.Body.String(), "BV1AbCdEfGhJ") || strings.Contains(second.Body.String(), "nextCursor") {
		t.Fatalf("completed search = %d body=%s", second.Code, second.Body.String())
	}
}

func TestChatStoreDoesNotCommitPartialOutput(t *testing.T) {
	h := newRouteHarness(t, RoleConfig{})
	scope := profile.Scope{Principal: "owner", Source: bilibili.SourceID, Account: "bilibili-42"}
	if _, _, err := h.store.CommitAIChatTurn(context.Background(), scope, "req", "fingerprint", "conversation", "u", "a", "", true, "hi", "answer", json.RawMessage("[]"), 10, false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.store.AIChatMessages(context.Background(), scope, "missing", 0, 20); err == nil {
		t.Fatal("read exposed another conversation")
	}
}

func TestConversationRouteAndScope(t *testing.T) {
	h := newRouteHarness(t, RoleConfig{})
	request := httptest.NewRequest(http.MethodGet, "/api/v1/sources/bilibili/accounts/bilibili-42/chat/conversations?limit=20", nil)
	request.Header.Set("Authorization", "Bearer "+routeTestToken)
	response := httptest.NewRecorder()
	h.handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"items":[]`) {
		t.Fatalf("conversations = %d body=%s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), "test-secret") {
		t.Fatal("response included a model credential")
	}
}

func TestStartAIHandlersDoesNotAcceptUnknownPaths(t *testing.T) {
	h := newRouteHarness(t, RoleConfig{})
	response := doAPI(h.handler, http.MethodPost, "/api/v1/ai/no-such-feature", "{}", routeTestToken)
	if response.Code != http.StatusNotFound {
		t.Fatalf("unknown route = %d", response.Code)
	}
}

const accountPath = "/api/v1/sources/bilibili/accounts/bilibili-42"

func TestSSECommitReplayAndCancellation(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"答案\"}}]}\n\n")
		w.(http.Flusher).Flush()
		if strings.Contains(string(body), "cancel me") {
			<-r.Context().Done()
			return
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer provider.Close()
	h := newRouteHarness(t, RoleConfig{})
	role := RoleConfig{BaseURL: provider.URL, Model: "model"}
	if _, err := h.service.SetConfig(t.Context(), RuntimeConfig{Chat: role, Embedding: role}); err != nil {
		t.Fatal(err)
	}
	const complete = `{"requestId":"first","message":"say answer"}`
	stream := doAPI(h.handler, http.MethodPost, accountPath+"/chat/stream", complete, routeTestToken)
	result := stream.Body.String()
	for _, event := range []string{"start", "related", "delta", "done"} {
		if stream.Code != 200 || !strings.Contains(result, "event: "+event+"\n") {
			t.Fatalf("missing %s in %d: %s", event, stream.Code, result)
		}
	}
	request := httptest.NewRequest(http.MethodPost, accountPath+"/chat/stream", strings.NewReader(complete))
	request.Header.Set("Authorization", "Bearer "+routeTestToken)
	request.Header.Set("Last-Event-ID", "4")
	replay := httptest.NewRecorder()
	h.handler.ServeHTTP(replay, request)
	if !strings.Contains(replay.Body.String(), "id: 5\nevent: replay\n") || strings.Contains(replay.Body.String(), "event: delta") {
		t.Fatalf("replay: %s", replay.Body.String())
	}
	server := httptest.NewServer(h.handler)
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+accountPath+"/chat/stream", strings.NewReader(`{"requestId":"cancel-me","message":"cancel me"}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+routeTestToken)
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	lines := bufio.NewScanner(response.Body)
	for lines.Scan() && lines.Text() != "event: delta" {
	}
	if lines.Text() != "event: delta" {
		t.Fatalf("cancel test did not get partial output: %v", lines.Err())
	}
	cancelled := doAPI(h.handler, http.MethodPost, accountPath+"/chat/cancel/cancel-me", "", routeTestToken)
	if cancelled.Code != 200 {
		t.Fatalf("cancel = %d: %s", cancelled.Code, cancelled.Body.String())
	}
	for lines.Scan() && lines.Text() != "event: cancelled" {
	}
	if lines.Text() != "event: cancelled" {
		t.Fatalf("missing cancelled event: %v", lines.Err())
	}
	scope := profile.Scope{Principal: "owner", Source: bilibili.SourceID, Account: "bilibili-42"}
	if _, _, found, err := h.store.AIChatRequest(t.Context(), scope, "cancel-me"); found || err != nil {
		t.Fatalf("cancelled chat saved=%v err=%v", found, err)
	}
	items, _, err := h.store.AIChatConversations(t.Context(), scope, "", 20)
	if err != nil || len(items) != 1 || items[0].LastMessage != "答案" {
		t.Fatalf("conversations = %+v; err = %v", items, err)
	}
}

func TestModelProfilePreservesLastGoodResultAndReportsProviderError(t *testing.T) {
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Messages []chatMessage `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || len(request.Messages) != 2 {
			t.Errorf("invalid model request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var input struct {
			Evidence []profile.Evidence `json:"evidence"`
		}
		if err := json.Unmarshal([]byte(request.Messages[1].Content), &input); err != nil || len(input.Evidence) == 0 {
			t.Errorf("invalid model evidence: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if strings.HasPrefix(request.Messages[0].Content, "Extract concrete Bilibili") {
			if !strings.Contains(request.Messages[1].Content, "Aquarium fish") {
				t.Error("interest extraction received no title for its candidate")
			}
			content := fmt.Sprintf(`{"interests":[{"name":"水族造景","polarity":"prefer","evidenceIds":[%q]}]}`, input.Evidence[0].ID)
			_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{
				"finish_reason": "stop", "message": map[string]string{"content": content},
			}}})
			return
		}
		var content string
		switch calls.Add(1) {
		case 1:
			content = fmt.Sprintf(`{"layers":{"core":{"portrait":"retained profile"}},"evidenceIds":{"core":[%q]}}`, input.Evidence[0].ID)
		case 2:
			content = `{"unexpected":true}`
		default:
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte("private upstream body"))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{
			"finish_reason": "stop", "message": map[string]string{"content": content},
		}}})
	}))
	defer provider.Close()
	h := newRouteHarness(t, RoleConfig{})
	addCandidates(t, h)
	if _, err := h.store.IngestEvents(t.Context(), "owner", bilibili.SourceID, "bilibili-42", sourceapi.EventBatch{
		IdempotencyKey: "with-evidence",
		Items:          []sourceapi.EventInput{{PlatformEventID: "liked", CandidateID: "bilibili:a", EventType: "interaction", OccurredAtMs: 10, Metadata: json.RawMessage(`{"action":"like"}`)}},
	}, 20); err != nil {
		t.Fatal(err)
	}
	if _, err := h.service.SetConfig(t.Context(), RuntimeConfig{Chat: RoleConfig{BaseURL: provider.URL, Model: "chat"}}); err != nil {
		t.Fatal(err)
	}
	assertCall(t, h, http.MethodPost, accountPath+"/profile/rebuild", `{"model":true}`, 200, "retained profile")
	assertCall(t, h, http.MethodGet, accountPath+"/profile", "", 200, "水族造景")
	assertCall(t, h, http.MethodPost, accountPath+"/profile/rebuild", `{"model":true}`, 502, "invalid_provider_result")
	assertCall(t, h, http.MethodGet, accountPath+"/profile", "", 200, "retained profile")
	response := assertCall(t, h, http.MethodPost, accountPath+"/profile/rebuild", `{"model":true}`, 503, "ai_provider_rate_limited")
	if strings.Contains(response.Body.String(), "private upstream body") {
		t.Fatal("response leaked upstream error body")
	}
	evidence := assertCall(t, h, http.MethodGet, accountPath+"/profile/evidence", "", 200, "liked")
	var page struct {
		Data struct {
			Items []profile.Evidence `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(evidence.Body.Bytes(), &page); err != nil || len(page.Data.Items) != 1 {
		t.Fatalf("profile evidence page: %s", evidence.Body.String())
	}
	assertCall(t, h, http.MethodDelete, fmt.Sprintf("%s/profile/evidence/%d", accountPath, page.Data.Items[0].Sequence), "", 200, "ok")
	result := assertCall(t, h, http.MethodGet, accountPath+"/profile", "", 200, "interests")
	if strings.Contains(result.Body.String(), "水族造景") {
		t.Fatal("model interest survived retraction of its underlying evidence")
	}
}

func TestModelProfileProbesAndDirectorAreActuallyInvoked(t *testing.T) {
	seen := make(chan string, 3)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Messages []chatMessage `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || len(request.Messages) != 2 {
			t.Errorf("provider request: %v", err)
			w.WriteHeader(400)
			return
		}
		system, user := request.Messages[0].Content, request.Messages[1].Content
		var output any
		if strings.HasPrefix(system, "Extract concrete Bilibili") {
			output = map[string]any{"interests": []any{}}
		} else if strings.Contains(system, "rank already-filtered") {
			seen <- "director"
			output = map[string]any{"candidateIds": []string{"bilibili:b", "bilibili:a"}}
		} else {
			var payload struct {
				Evidence []profile.Evidence `json:"evidence"`
			}
			if err := json.Unmarshal([]byte(user), &payload); err != nil || len(payload.Evidence) == 0 {
				t.Errorf("model evidence missing: %v", err)
				w.WriteHeader(400)
				return
			}
			id := payload.Evidence[0].ID
			if strings.Contains(system, "reversible interest hypotheses") {
				seen <- "probe"
				output = map[string]any{"probes": []map[string]any{{"topic": "probability", "kind": "interest", "evidenceIds": []string{id}}}}
			} else {
				seen <- "profile"
				output = map[string]any{"layers": map[string]any{"surface": map[string]string{"context": "喜欢动手学习"}}, "evidenceIds": map[string][]string{"surface": {id}}}
			}
		}
		text, _ := json.Marshal(output)
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"message": map[string]string{"content": string(text)}}}})
	}))
	defer provider.Close()
	h := newRouteHarness(t, RoleConfig{})
	addCandidates(t, h)
	if _, err := h.store.IngestEvents(t.Context(), "owner", bilibili.SourceID, "bilibili-42", sourceapi.EventBatch{
		IdempotencyKey: "with-evidence",
		Items:          []sourceapi.EventInput{{PlatformEventID: "liked", CandidateID: "bilibili:a", EventType: "interaction", OccurredAtMs: 10, Metadata: json.RawMessage(`{"action":"like"}`)}},
	}, 20); err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf(`{"chat":{"baseUrl":%q,"model":"chat"},"director":{"mode":"enforce","strategy":"agent_only"}}`, provider.URL)
	assertCall(t, h, http.MethodPut, "/api/v1/ai/config", config, http.StatusOK, `"director":{"mode":"enforce","strategy":"agent_only"}`)
	assertCall(t, h, http.MethodPost, accountPath+"/profile/rebuild", `{"model":true}`, 200, "喜欢动手学习")
	assertCall(t, h, http.MethodPost, accountPath+"/profile/probes:generate", `{"mode":"model"}`, 200, "probability")
	run := assertCall(t, h, http.MethodPost, accountPath+"/recommendations", `{"idempotencyKey":"model-ranking"}`, 201, `"directorMode":"enforce"`)
	var data struct {
		Data recommendation.Run `json:"data"`
	}
	if err := json.Unmarshal(run.Body.Bytes(), &data); err != nil {
		t.Fatal(err)
	}
	page := assertCall(t, h, http.MethodGet, accountPath+"/recommendations/"+data.Data.ID, "", 200, `"code":"director"`)
	if strings.Index(page.Body.String(), "bilibili:b") > strings.Index(page.Body.String(), "bilibili:a") {
		t.Fatalf("director order not applied: %s", page.Body.String())
	}
	for _, want := range []string{"profile", "probe", "director"} {
		select {
		case got := <-seen:
			if got != want {
				t.Fatalf("called %s; want %s", got, want)
			}
		default:
			t.Fatalf("missing call %s", want)
		}
	}
}

func addCandidates(t *testing.T, h routeHarness) {
	t.Helper()
	_, err := h.store.IngestCandidates(t.Context(), "owner", bilibili.SourceID, "bilibili-42", sourceapi.CandidateBatch{
		IdempotencyKey: "ranking-candidates",
		Items: []sourceapi.CandidateInput{
			{PlatformItemID: "a", Kind: "video", URL: "https://www.bilibili.com/video/BV1AbCdEfGhJ", Title: "Aquarium fish"},
			{PlatformItemID: "b", Kind: "video", URL: "https://www.bilibili.com/video/BV1AbCdEfGhK", Title: "Orbital mechanics"},
		},
	}, 2)
	if err != nil {
		t.Fatal(err)
	}
}

func assertCall(t *testing.T, h routeHarness, method, path, body string, code int, part string) *httptest.ResponseRecorder {
	t.Helper()
	result := doAPI(h.handler, method, path, body, routeTestToken)
	if result.Code != code || !strings.Contains(result.Body.String(), part) {
		t.Fatalf("%s %s = %d %s; want %d with %s", method, path, result.Code, result.Body.String(), code, part)
	}
	return result
}

func TestCandidateAndProfileVectorsChangeRecommendationOrder(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Input []string `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		data := make([]map[string]any, len(request.Input))
		for i, text := range request.Input {
			vector := []float32{1, 0}
			if strings.Contains(text, "Orbital mechanics") || strings.Contains(text, "astronomy") {
				vector = []float32{0, 1}
			}
			data[i] = map[string]any{"index": i, "embedding": vector}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer provider.Close()
	h := newRouteHarness(t, RoleConfig{BaseURL: provider.URL, Model: "embedding"})
	addCandidates(t, h)
	assertCall(t, h, http.MethodPut, accountPath+"/profile/corrections", `{"topic":"astronomy","polarity":"prefer"}`, 200, "astronomy")
	assertCall(t, h, http.MethodPost, accountPath+"/semantic-search", `{"query":"astronomy"}`, 202, `"state":"indexing"`)
	for attempt := 0; attempt < 100; attempt++ {
		status := assertCall(t, h, http.MethodGet, accountPath+"/embeddings:reindex", "", 200, "")
		if strings.Contains(status.Body.String(), `"state":"completed"`) {
			break
		}
		if attempt == 99 {
			t.Fatalf("index did not finish: %s", status.Body.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	run := assertCall(t, h, http.MethodPost, accountPath+"/recommendations", `{"idempotencyKey":"semantic-ranking"}`, 201, `"semanticStatus":"completed"`)
	var data struct {
		Data recommendation.Run `json:"data"`
	}
	if err := json.Unmarshal(run.Body.Bytes(), &data); err != nil {
		t.Fatal(err)
	}
	page := assertCall(t, h, http.MethodGet, accountPath+"/recommendations/"+data.Data.ID, "", 200, `"code":"semantic_similarity"`)
	var ranked struct {
		Data recommendation.Page `json:"data"`
	}
	if err := json.Unmarshal(page.Body.Bytes(), &ranked); err != nil {
		t.Fatal(err)
	}
	if len(ranked.Data.Items) != 2 || ranked.Data.Items[0].Candidate.CandidateID != "bilibili:b" || ranked.Data.Items[0].Score <= ranked.Data.Items[1].Score {
		t.Fatalf("expected embedding to put b before a: %+v", ranked.Data.Items)
	}
}

func TestSearchAndRecommendationReachCandidatesBeyondTheFirstTwoThousand(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Input []string `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		data := make([]map[string]any, len(request.Input))
		for i, text := range request.Input {
			vector := []float32{1, 0}
			if strings.Contains(text, "astronomy") {
				vector = []float32{0, 1}
			}
			data[i] = map[string]any{"index": i, "embedding": vector}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer provider.Close()
	h := newRouteHarness(t, RoleConfig{BaseURL: provider.URL, Model: "embedding"})
	const total = 2001
	for batchStart := 0; batchStart < total; batchStart += 100 {
		items := make([]sourceapi.CandidateInput, 0, 100)
		for i := batchStart; i < min(batchStart+100, total); i++ {
			item := sourceapi.CandidateInput{PlatformItemID: fmt.Sprintf("%04d", i), Kind: "video",
				URL: "https://www.bilibili.com/video/BV1AbCdEfGhJ", Title: "Aquarium fish"}
			if i == total-1 {
				item.Title = "astronomy"
			}
			items = append(items, item)
		}
		if _, err := h.store.IngestCandidates(t.Context(), "owner", bilibili.SourceID, "bilibili-42", sourceapi.CandidateBatch{
			IdempotencyKey: fmt.Sprintf("bulk-%d", batchStart), Items: items,
		}, 2); err != nil {
			t.Fatal(err)
		}
	}
	const search = `{"query":"astronomy","limit":1}`
	first := assertCall(t, h, http.MethodPost, accountPath+"/semantic-search", search, 202, `"total":2001`)
	if strings.Contains(first.Body.String(), `"items"`) {
		t.Fatalf("partial results escaped: %s", first.Body.String())
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		status := assertCall(t, h, http.MethodGet, accountPath+"/embeddings:reindex", "", 200, "")
		if strings.Contains(status.Body.String(), `"state":"completed"`) {
			break
		}
		if time.Now().After(deadline) || strings.Contains(status.Body.String(), `"state":"failed"`) {
			t.Fatalf("index did not finish: %s", status.Body.String())
		}
		time.Sleep(25 * time.Millisecond)
	}
	assertCall(t, h, http.MethodPost, accountPath+"/semantic-search", search, 200, `"candidateId":"bilibili:2000"`)
	assertCall(t, h, http.MethodPut, accountPath+"/profile/corrections", `{"topic":"astronomy","polarity":"prefer"}`, 200, "astronomy")
	run := assertCall(t, h, http.MethodPost, accountPath+"/recommendations", `{"idempotencyKey":"large-pool"}`, 201, `"total":2001`)
	var result struct {
		Data recommendation.Run `json:"data"`
	}
	if err := json.Unmarshal(run.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	assertCall(t, h, http.MethodGet, accountPath+"/recommendations/"+result.Data.ID+"?limit=1", "", 200, `"candidateId":"bilibili:2000"`)
}
