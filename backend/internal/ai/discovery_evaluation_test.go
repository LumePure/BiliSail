package ai

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	rec "github.com/CKopoer/BiliSail/backend/internal/recommendation"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

func TestDiscoveryAPIUsesSparseIDsAndReusesCompletedAssessments(t *testing.T) {
	var calls atomic.Int32
	var expressionCalls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Messages  []chatMessage `json:"messages"`
			MaxTokens int           `json:"max_tokens"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || len(request.Messages) != 2 {
			t.Errorf("evaluation request invalid: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		prompt := request.Messages[1].Content
		_, payload, ok := strings.Cut(prompt, "<content_batch>\n")
		if request.MaxTokens == 8192 {
			expressionCalls.Add(1)
			var items []expressionItem
			if err := json.Unmarshal([]byte(strings.TrimSuffix(payload, "\n</content_batch>")), &items); err != nil || !ok || len(items) != 2 {
				t.Errorf("expression payload invalid: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			rows := make([]map[string]string, 0, len(items))
			for _, item := range items {
				if item.Evaluated == "" || strings.Contains(prompt, "diagnostic only") {
					t.Errorf("copy lost evaluation clock or received diagnostic: %s", prompt)
				}
				rows = append(rows, map[string]string{"id": item.ID, "expression": item.Title + " 有具体的内容切口。", "topic_label": "木工结构"})
			}
			content, _ := json.Marshal(map[string]any{"results": rows})
			_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": string(content)}}}})
			return
		}
		if request.MaxTokens != 16384 {
			t.Errorf("evaluation token budget = %d", request.MaxTokens)
		}
		var batch struct {
			Items []discoveryItem `json:"items"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSuffix(payload, "\n</content_batch>")), &batch); err != nil || !ok || strings.Contains(prompt, "https://") {
			t.Errorf("evaluation payload invalid: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		call := calls.Add(1)
		rows := make([]map[string]any, 0, len(batch.Items))
		for i := len(batch.Items) - 1; i >= 0; i-- {
			item := batch.Items[i]
			if item.Title == "A normal" && call == 1 {
				continue // Retry only the missing item.
			}
			score := "0.59"
			if item.Title == "C exact" {
				score = "0.60"
			}
			if (item.Title == "B explore") != (item.Mode == "explore") {
				t.Errorf("incorrect mode for %s: %q", item.Title, item.Mode)
			}
			rows = append(rows, map[string]any{"id": item.ID, "score": score, "topic_group": "wood", "reason": "diagnostic only"})
		}
		if (call == 1 && len(batch.Items) != 3) || (call == 2 && (len(batch.Items) != 1 || batch.Items[0].Title != "A normal")) {
			t.Errorf("batch %d had unexpected members: %+v", call, batch.Items)
		}
		content, _ := json.Marshal(map[string]any{"results": rows})
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": string(content)}}}})
	}))
	defer provider.Close()
	h := newRouteHarness(t, RoleConfig{})
	batch := sourceapi.CandidateBatch{IdempotencyKey: "discovery-content"}
	for _, tc := range []struct{ id, title, strategy string }{
		{"disc-a", "A normal", "search"}, {"disc-b", "B explore", "explore"},
		{"disc-c", "C exact", "trending"}, {"hist", "Historical activity", "history"},
	} {
		metadata, _ := json.Marshal(map[string]string{"discoveryStrategy": tc.strategy})
		batch.Items = append(batch.Items, sourceapi.CandidateInput{
			PlatformItemID: tc.id, Kind: "video", Visibility: "public", URL: "https://www.bilibili.com/video/" + tc.id, Title: tc.title, Metadata: metadata,
		})
	}
	if _, err := h.store.IngestCandidates(t.Context(), "owner", "bilibili", "bilibili-42", batch, 1); err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf(`{"chat":{"baseUrl":%q,"model":"chat"}}`, provider.URL)
	assertCall(t, h, http.MethodPut, "/api/v1/ai/config", config, 200, `"mode":"off"`)
	for _, key := range []string{"first-discovery", "cached-discovery"} {
		path := accountPath + "/recommendations"
		res := assertCall(t, h, http.MethodPost, path, fmt.Sprintf(`{"idempotencyKey":%q,"discovery":true}`, key), 201, `"count":2`)
		var run struct {
			Data rec.Run `json:"data"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &run); err != nil {
			t.Fatal(err)
		}
		res = assertCall(t, h, http.MethodGet, path+"/"+run.Data.ID, "", 200, `"score":0.59`)
		for _, title := range []string{"B explore", "C exact"} {
			if !strings.Contains(res.Body.String(), title) {
				t.Fatalf("%s absent from page: %s", title, res.Body.String())
			}
		}
		for _, forbidden := range []string{"A normal", "Historical activity", "diagnostic only"} {
			if strings.Contains(res.Body.String(), forbidden) {
				t.Fatalf("%s leaked into page: %s", forbidden, res.Body.String())
			}
		}
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("model requests = %d, want one initial batch and one repair", got)
	}
	if got := expressionCalls.Load(); got != 1 {
		t.Fatalf("copy requests = %d, want one reusable batch", got)
	}
}

func TestDiscoveryTemporalRequiresGroundedCoreEvidence(t *testing.T) {
	now, _ := time.Parse(time.RFC3339, "2026-12-08T00:00:00Z")
	raw := discoveryResponse{Score: json.RawMessage(`0.70`), TemporalClass: "current", Confidence: 0.9,
		Validity: "explicit_deadline", Scope: "core", State: "unknown",
		Until: "2026-12-08T08:00:00+08:00", Evidence: "2026-12-08T08:00:00+08:00",
	}
	item := discoveryItem{Title: "Registration closes at 2026-12-08T08:00:00+08:00"}
	got, ok := normalizeDiscoveryResult(raw, item, now)
	if !ok || got.ValidUntilMs != now.UnixMilli() {
		t.Fatalf("grounded deadline = %+v", got)
	}
	raw.Scope = "hook"
	if got, _ := normalizeDiscoveryResult(raw, item, now); got.ValidUntilMs != 0 {
		t.Fatalf("title hook prevented consumption: %+v", got)
	}
	raw.Scope, raw.Until = "core", "2026-12-09T08:00:00+08:00"
	if got, _ := normalizeDiscoveryResult(raw, item, now); got.ValidUntilMs != 0 {
		t.Fatalf("invented deadline prevented consumption: %+v", got)
	}
}
