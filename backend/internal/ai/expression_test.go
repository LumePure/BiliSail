package ai

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	rec "github.com/CKopoer/BiliSail/backend/internal/recommendation"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

func TestExpressionProviderRepairsOnlyMissingCopyAndKeepsCandidateIdentity(t *testing.T) {
	var calls atomic.Int32
	now := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Messages  []chatMessage `json:"messages"`
			MaxTokens int           `json:"max_tokens"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || len(request.Messages) != 2 || request.MaxTokens != 8192 {
			t.Errorf("copy request invalid: %+v, %v", request, err)
			w.WriteHeader(400)
			return
		}
		_, payload, ok := strings.Cut(request.Messages[1].Content, "<content_batch>\n")
		var batch []expressionItem
		if err := json.Unmarshal([]byte(strings.TrimSuffix(payload, "\n</content_batch>")), &batch); err != nil || !ok {
			t.Errorf("copy batch invalid: %v", err)
			w.WriteHeader(400)
			return
		}
		call := calls.Add(1)
		if call == 1 && len(batch) != 3 || call == 2 && (len(batch) != 1 || batch[0].Title != "second") {
			t.Errorf("copy batch %d = %+v", call, batch)
		}
		rows := make([]map[string]any, 0, len(batch))
		for i := len(batch) - 1; i >= 0; i-- {
			item := batch[i]
			if item.Evaluated != now.Format(time.RFC3339) || item.Published != now.Add(-time.Hour).Format(time.RFC3339) {
				t.Errorf("copy clock = %+v", item)
			}
			if strings.Contains(request.Messages[1].Content, "diagnostic secret") || strings.Contains(request.Messages[1].Content, "https://") {
				t.Error("diagnostic or URL leaked into copy prompt")
			}
			var expression any = item.Title + " 的木工接头切口很具体。"
			if call == 1 && item.Title == "second" {
				expression = []string{"invalid nested model payload"}
			}
			rows = append(rows, map[string]any{"id": item.ID, "expression": expression, "topic_label": "木工结构"})
		}
		content, _ := json.Marshal(map[string]any{"results": rows})
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": string(content)}}}})
	}))
	defer server.Close()
	provider := expressionProvider{config: RoleConfig{BaseURL: server.URL, Model: "chat"}}
	request := rec.ExpressionRequest{Scope: profile.Scope{Source: "bilibili"}, At: now}
	published := now.Add(-time.Hour).UnixMilli()
	for _, id := range []string{"first", "second", "third"} {
		request.Candidates = append(request.Candidates, rec.ExpressionCandidate{
			Candidate:  sourceapi.Candidate{CandidateID: "bilibili:" + id, Title: id, Kind: "video", Visibility: "public", PublishedAtMs: &published},
			Assessment: rec.DiscoveryAssessment{EvaluatedAtMs: now.UnixMilli(), Reason: "diagnostic secret"},
		})
	}
	result, err := provider.Write(t.Context(), request)
	if err != nil || len(result) != 3 || calls.Load() != 2 {
		t.Fatalf("copy result = %+v, %v, requests = %d", result, err, calls.Load())
	}
	for _, id := range []string{"first", "second", "third"} {
		if result["bilibili:"+id].Expression != id+" 的木工接头切口很具体。" {
			t.Fatalf("wrong copy for %s: %+v", id, result)
		}
	}
}

func TestExpressionCopyValidationRejectsEmptyNestedDuplicateAndUnkeyedBatches(t *testing.T) {
	for _, content := range []string{
		`{"results":[{"id":"0","expression":"same","topic_label":"one"},{"id":"1","expression":"same","topic_label":"two"}]}`,
		`{"results":[{"id":"0","expression":"one","topic_label":"x"},{"id":"0","expression":"two","topic_label":"y"}]}`,
		`{"results":[{"id":"0","expression":["nested"],"topic_label":"x"},{"id":"1","expression":"one","topic_label":" "}]}`,
		`[{"expression":"one","topic_label":"x"},{"expression":"two","topic_label":"y"}]`,
	} {
		if got := parseExpressionCopies(content, 2); len(got) != 0 {
			t.Fatalf("accepted invalid copy %s: %+v", content, got)
		}
	}
	if got := parseExpressionCopies(`{"expression":"single","topic_label":"topic"}`, 1); got["0"].Expression != "single" {
		t.Fatalf("single copy = %+v", got)
	}
}
