package ai

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	rec "github.com/CKopoer/BiliSail/backend/internal/recommendation"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

func TestFeedbackLearningProviderUsesCurrentProfileAndNewFeedbackText(t *testing.T) {
	var payload string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []chatMessage `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		payload = body.Messages[1].Content
		content := `{"layers":{"surface":{"context":"偏好实际部署过程"}},"evidenceIds":{"surface":["bilibili:feedback-comment"]},"interests":[{"name":"本地 AI 部署","polarity":"prefer","evidenceIds":["bilibili:feedback-comment"]}]}`
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": content}}}})
	}))
	defer server.Close()
	h := newRouteHarness(t, RoleConfig{})
	scope := profile.Scope{Principal: "owner", Source: "bilibili", Account: "bilibili-42"}
	_, err := h.store.IngestCandidates(t.Context(), scope.Principal, scope.Source, scope.Account, sourceapi.CandidateBatch{
		IdempotencyKey: "feedback-video", Items: []sourceapi.CandidateInput{{PlatformItemID: "video", Kind: "video", Visibility: "public", URL: "https://www.bilibili.com/video/BV1AbCdEfGhJ", Title: "家庭服务器部署模型", Description: "在家中部署推理服务", Metadata: json.RawMessage(`{"authorName":"实践者","tags":["模型部署"]}`)}},
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.store.IngestEvents(t.Context(), scope.Principal, scope.Source, scope.Account, sourceapi.EventBatch{
		IdempotencyKey: "feedback-comment", Items: []sourceapi.EventInput{{PlatformEventID: "feedback-comment", CandidateID: "bilibili:video", EventType: "interaction", OccurredAtMs: 2,
			Metadata: json.RawMessage(`{"action":"feedback","feedback_type":"comment","feedback_note":"想看这种实际部署过程"}`)}},
	}, 2)
	if err != nil {
		t.Fatal(err)
	}
	events, err := h.store.ListEvents(t.Context(), scope.Principal, scope.Source, scope.Account, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.service.SetConfig(t.Context(), RuntimeConfig{Chat: RoleConfig{BaseURL: server.URL + "/v1", Model: "fixture"}})
	if err != nil {
		t.Fatal(err)
	}
	provider := &feedbackLearningProvider{service: h.service}
	result, err := provider.LearnFeedback(t.Context(), rec.FeedbackLearningRequest{
		Scope: scope, Profile: profile.View{Core: profile.Core{Portrait: "已有技术兴趣"}},
		Evidence: []profile.Evidence{{ID: "bilibili:feedback-comment", Sequence: events.Items[0].Sequence, CandidateID: "bilibili:video", Kind: "comment", AtMs: 2}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"已有技术兴趣", "家庭服务器部署模型", "想看这种实际部署过程", "bilibili:feedback-comment"} {
		if !strings.Contains(payload, want) {
			t.Errorf("missing %q in %s", want, payload)
		}
	}
	if len(result.Interests) != 1 || result.Layers.Surface == nil || !result.InterestsLocal {
		t.Fatalf("incremental response: %+v", result)
	}
}

func TestFeedbackLearningProviderRejectsMalformedResult(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"layers\":{},\"evidenceIds\":{},\"extra\":true}"}}]}`)
	}))
	defer server.Close()
	h := newRouteHarness(t, RoleConfig{})
	_, err := h.service.SetConfig(t.Context(), RuntimeConfig{Chat: RoleConfig{BaseURL: server.URL + "/v1", Model: "fixture"}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = (&feedbackLearningProvider{service: h.service}).LearnFeedback(t.Context(), rec.FeedbackLearningRequest{
		Evidence: []profile.Evidence{{ID: "new-feedback", Kind: "like"}},
	})
	apiErr, ok := sourceapi.AsAPIError(err)
	if !ok || apiErr.Code != "invalid_provider_result" {
		t.Fatalf("malformed response: %v", err)
	}
}
