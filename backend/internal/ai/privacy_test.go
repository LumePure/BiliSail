package ai

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/CKopoer/BiliSail/backend/internal/recommendation"
	"github.com/CKopoer/BiliSail/backend/internal/sqlite"
	"github.com/CKopoer/BiliSail/backend/platform/bilibili"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

const privateTitle = "PrivateHistoryMarker"
const privateDescription = "PrivateFavoriteDescription"

func seedCandidateVisibility(t *testing.T, h routeHarness) {
	t.Helper()
	const publicVideo = "https://www.bilibili.com/video/BV1AbCdEfGhJ"
	const privateVideo = "https://www.bilibili.com/video/BV1AbCdEfGhK"
	metadata := json.RawMessage(`{"categoryName":"science","durationMs":120000}`)
	_, err := h.store.IngestCandidates(t.Context(), "owner", bilibili.SourceID, "bilibili-42", sourceapi.CandidateBatch{
		IdempotencyKey: "privacy-candidates",
		Items: []sourceapi.CandidateInput{
			{PlatformItemID: "a", Kind: "video", Visibility: "public", Title: "PublicSearchCandidate", URL: publicVideo, Metadata: metadata},
			{PlatformItemID: "b", Kind: "video", Visibility: "private", Title: privateTitle, Description: privateDescription, URL: privateVideo, Metadata: metadata},
			{PlatformItemID: "c", Kind: "video", Visibility: "public", Title: "PublicHomeCandidate", URL: publicVideo, Metadata: metadata},
		},
	}, 2)
	if err != nil {
		t.Fatal(err)
	}
}

// Use a non-loopback URL through a trusted test TLS server without contacting
// an external service or changing production endpoint classification.
func remoteTestRole(t *testing.T, handler http.Handler) RoleConfig {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	transport := server.Client().Transport.(*http.Transport).Clone()
	dialer := &net.Dialer{}
	transport.Proxy = nil
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return dialer.DialContext(ctx, network, server.Listener.Addr().String())
	}
	transport.TLSClientConfig.ServerName = server.Certificate().DNSNames[0]
	original := http.DefaultTransport
	http.DefaultTransport = transport
	t.Cleanup(func() {
		http.DefaultTransport = original
		transport.CloseIdleConnections()
	})
	return RoleConfig{BaseURL: "https://model.example/v1", Model: "remote"}
}

func awaitIndex(t *testing.T, h routeHarness, acceptTotal string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		response := doAPI(h.handler, http.MethodGet, accountPath+"/embeddings:reindex", "", routeTestToken)
		body := response.Body.String()
		if response.Code == http.StatusOK && strings.Contains(body, `"state":"completed"`) {
			if !strings.Contains(body, acceptTotal) {
				t.Fatalf("unexpected eligibility total: %s", body)
			}
			return
		}
		if time.Now().After(deadline) || strings.Contains(body, `"state":"failed"`) {
			t.Fatalf("index did not complete: %d %s", response.Code, body)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func embeddingFixture(t *testing.T, w http.ResponseWriter, r io.Reader) {
	t.Helper()
	var request struct {
		Input []string `json:"input"`
	}
	if err := json.NewDecoder(r).Decode(&request); err != nil {
		t.Error(err)
		w.WriteHeader(400)
		return
	}
	data := make([]map[string]any, len(request.Input))
	for i := range request.Input {
		data[i] = map[string]any{"index": i, "embedding": []float32{1, 0}}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

func forbidPrivatePayload(t *testing.T, raw string) {
	t.Helper()
	for _, forbidden := range []string{privateTitle, privateDescription, "bilibili:b", "BV1AbCdEfGhK"} {
		if strings.Contains(raw, forbidden) {
			t.Errorf("private marker %q reached remote transport", forbidden)
		}
	}
}

func TestRemoteEmbeddingUsesOnlyPublicCandidateVisibility(t *testing.T) {
	publicPayload := make(chan struct{}, 4)
	embedding := remoteTestRole(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		forbidPrivatePayload(t, string(body))
		if r.URL.Path != "/v1/embeddings" {
			t.Errorf("unexpected embedding path: %s", r.URL.Path)
		}
		if strings.Contains(string(body), "PublicSearchCandidate") && strings.Contains(string(body), "PublicHomeCandidate") {
			publicPayload <- struct{}{}
		}
		embeddingFixture(t, w, strings.NewReader(string(body)))
	}))
	h := newRouteHarness(t, RoleConfig{})
	seedCandidateVisibility(t, h)
	if _, err := h.service.SetConfig(t.Context(), RuntimeConfig{
		Chat: RoleConfig{BaseURL: "http://127.0.0.1:11434/v1", Model: "local"}, Embedding: embedding,
	}); err != nil {
		t.Fatal(err)
	}
	assertCall(t, h, http.MethodPost, accountPath+"/semantic-search", `{"query":"science"}`, 202, `"total":2`)
	awaitIndex(t, h, `"total":2`)
	result := assertCall(t, h, http.MethodPost, accountPath+"/semantic-search", `{"query":"science"}`, 200, "PublicSearchCandidate")
	if strings.Contains(result.Body.String(), privateTitle) || !strings.Contains(result.Body.String(), "PublicHomeCandidate") {
		t.Fatalf("wrong search eligibility: %s", result.Body.String())
	}
	select {
	case <-publicPayload:
	default:
		t.Fatal("public candidates did not reach the configured remote embedding endpoint")
	}
}

func completionFixture(w http.ResponseWriter, response string) {
	_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"message": map[string]string{"content": response}}}})
}

func TestRemoteChatNeverReceivesLocalPrivateCandidatesOrPriorTurn(t *testing.T) {
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/embeddings") {
			embeddingFixture(t, w, r.Body)
			return
		}
		completionFixture(w, "Local response: "+privateTitle)
	}))
	defer local.Close()
	h := newRouteHarness(t, RoleConfig{})
	seedCandidateVisibility(t, h)
	localRole := RoleConfig{BaseURL: local.URL + "/v1", Model: "local"}
	if _, err := h.service.SetConfig(t.Context(), RuntimeConfig{Chat: localRole, Embedding: localRole}); err != nil {
		t.Fatal(err)
	}
	assertCall(t, h, http.MethodPost, accountPath+"/semantic-search", `{"query":"science"}`, 202, `"total":3`)
	awaitIndex(t, h, `"total":3`)
	assertCall(t, h, http.MethodPost, accountPath+"/semantic-search", `{"query":"science"}`, 200, privateTitle)
	first := assertCall(t, h, http.MethodPost, accountPath+"/chat/turn", `{"requestId":"local-chat","message":"Find a video"}`, 200, privateTitle)
	var turn struct {
		Data sqlite.AIChatResult `json:"data"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &turn); err != nil {
		t.Fatal(err)
	}

	chatPayload := make(chan string, 4)
	remote := remoteTestRole(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		forbidPrivatePayload(t, string(body))
		if strings.Contains(string(body), "rank already-filtered") {
			completionFixture(w, `{"candidateIds":["bilibili:c","bilibili:a"]}`)
			return
		}
		chatPayload <- string(body)
		completionFixture(w, "Remote public response")
	}))
	if _, err := h.service.SetConfig(t.Context(), RuntimeConfig{
		Chat: remote, Embedding: localRole,
		Director: DirectorConfig{Mode: "enforce", Strategy: "agent_only"},
	}); err != nil {
		t.Fatal(err)
	}
	followup, _ := json.Marshal(map[string]string{
		"requestId": "remote-chat", "conversationId": turn.Data.ConversationID, "message": "Find more videos",
	})
	second := assertCall(t, h, http.MethodPost, accountPath+"/chat/turn", string(followup), 200, "PublicSearchCandidate")
	if strings.Contains(second.Body.String(), privateTitle) {
		t.Fatalf("private candidate was returned as related to remote chat: %s", second.Body.String())
	}
	if body := <-chatPayload; !strings.Contains(body, "PublicHomeCandidate") || strings.Contains(body, "Find a video") {
		t.Fatalf("remote context should include public candidates but not the previous local turn")
	}
	followup, _ = json.Marshal(map[string]string{
		"requestId": "remote-chat-followup", "conversationId": turn.Data.ConversationID, "message": "One more",
	})
	assertCall(t, h, http.MethodPost, accountPath+"/chat/turn", string(followup), 200, "Remote public response")
	if body := <-chatPayload; !strings.Contains(body, "Find more videos") {
		t.Fatal("remote chat should retain prior eligible conversation turns")
	}

	run := assertCall(t, h, http.MethodPost, accountPath+"/recommendations", `{"idempotencyKey":"remote-ranking"}`, 201, `"directorMode":"enforce"`)
	var runData struct {
		Data recommendation.Run `json:"data"`
	}
	if err := json.Unmarshal(run.Body.Bytes(), &runData); err != nil {
		t.Fatal(err)
	}
	page := assertCall(t, h, http.MethodGet, accountPath+"/recommendations/"+runData.Data.ID, "", 200, privateTitle)
	var pageData struct {
		Data recommendation.Page `json:"data"`
	}
	if err := json.Unmarshal(page.Body.Bytes(), &pageData); err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(pageData.Data.Items))
	for _, entry := range pageData.Data.Items {
		id := entry.Candidate.CandidateID
		got = append(got, id)
		isModel := slices.ContainsFunc(entry.Reasons, func(r recommendation.Reason) bool { return r.Code == "director" })
		if isModel != (id != "bilibili:b") {
			t.Errorf("incorrect model label for %s", id)
		}
	}
	if want := []string{"bilibili:c", "bilibili:b", "bilibili:a"}; !slices.Equal(got, want) {
		t.Fatalf("remote director reordered private slot: got %v want %v", got, want)
	}
}
