package ai

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

func TestDeepSeekStructuredRequestUsesNonThinkingMode(t *testing.T) {
	var body struct {
		Model    string            `json:"model"`
		Thinking map[string]string `json:"thinking"`
		Format   map[string]string `json:"response_format"`
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{}"},"finish_reason":"stop"}]}`))
	}))
	defer server.Close()
	client, err := newOpenAIClient(RoleConfig{BaseURL: "https://api.deepseek.com/v1", Model: "deepseek-flash"}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	target, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	client.client.Transport = chatTestTransport(func(r *http.Request) (*http.Response, error) {
		copy := r.Clone(r.Context())
		copy.URL.Scheme, copy.URL.Host = target.Scheme, target.Host
		return http.DefaultTransport.RoundTrip(copy)
	})
	if _, err := client.chat(t.Context(), []chatMessage{{Role: "user", Content: "Return a JSON object."}}, true); err != nil {
		t.Fatal(err)
	}
	if body.Model != "deepseek-flash" || body.Thinking["type"] != "disabled" || body.Format["type"] != "json_object" {
		t.Fatalf("structured request = %+v", body)
	}
}

type chatTestTransport func(*http.Request) (*http.Response, error)

func (f chatTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestChatReportsTruncationWhenFinalContentIsEmpty(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":null,"reasoning_content":"private thoughts"},"finish_reason":"length"}]}`))
	}))
	defer server.Close()
	client, err := newOpenAIClient(RoleConfig{BaseURL: server.URL, Model: "test"}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.chat(t.Context(), nil, true)
	if apiErr, ok := sourceapi.AsAPIError(err); !ok || apiErr.Code != "ai_incomplete_response" || strings.Contains(err.Error(), "private thoughts") {
		t.Fatalf("got %v instead of a safe truncation error", err)
	}
}

func TestValidateBaseURLKeepsCredentialsOutOfURL(t *testing.T) {
	for _, test := range []struct {
		name  string
		url   string
		valid bool
	}{
		{"remote TLS", "https://api.example/v1", true},
		{"Ollama loopback", "http://localhost:11434/v1", true},
		{"remote HTTP", "http://api.example/v1", false},
		{"userinfo", "https://user:secret@api.example/v1", false},
		{"query key", "https://api.example/v1?api_key=secret", false},
		{"key path", "https://api.example/api_key/secret/v1", false},
		{"token path", "https://api.example/v1/token", false},
		{"fragment", "https://api.example/v1#token", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := validateBaseURL(test.url)
			if (err == nil) != test.valid {
				t.Fatalf("validateBaseURL() error = %v, valid=%v", err, test.valid)
			}
		})
	}
}

func TestEmbeddingUsesExplicitResponseIndexAndNormalizesFiniteVectors(t *testing.T) {
	var requestBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/embeddings" || r.Method != http.MethodPost {
			t.Fatalf("request = %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer private-test-key" {
			t.Fatalf("authorization = %q", got)
		}
		if err := json.NewDecoder(r.Body).Decode(&requestBody); err != nil {
			t.Fatal(err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"index":1,"embedding":[0,3]},{"index":0,"embedding":[4,0]}]}`))
	}))
	defer server.Close()

	client, err := newOpenAIClient(RoleConfig{BaseURL: server.URL + "/v1", Model: "test-embed", APIKey: "private-test-key"}, time.Second*2)
	if err != nil {
		t.Fatal(err)
	}
	vectors, err := client.embed(context.Background(), []string{"first", "second"})
	if err != nil {
		t.Fatal(err)
	}
	if len(vectors) != 2 || len(vectors[0]) != 2 || vectors[0][0] != 1 || vectors[0][1] != 0 || vectors[1][0] != 0 || vectors[1][1] != 1 {
		t.Fatalf("normalized, index-ordered vectors = %#v", vectors)
	}
	input, ok := requestBody["input"].([]any)
	if !ok || len(input) != 2 {
		t.Fatalf("embedding request input = %#v", requestBody["input"])
	}
}

func TestEmbeddingRejectsMissingDuplicateOrInvalidVectorAndDimensionDrift(t *testing.T) {
	for _, test := range []struct {
		name       string
		response   string
		dimensions int
		inputCount int
	}{
		{"missing response index", `{"data":[{"index":0,"embedding":[1,0]},{"embedding":[0,1]}]}`, 0, 2},
		{"duplicate response index", `{"data":[{"index":0,"embedding":[1,0]},{"index":0,"embedding":[0,1]}]}`, 0, 2},
		{"zero vector", `{"data":[{"index":0,"embedding":[0,0]}]}`, 0, 1},
		{"configured dimension mismatch", `{"data":[{"index":0,"embedding":[1,0]}]}`, 3, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(test.response))
			}))
			defer server.Close()
			client, err := newOpenAIClient(RoleConfig{BaseURL: server.URL, Model: "test", Dimensions: test.dimensions}, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.embed(context.Background(), []string{"text", "other"}[:test.inputCount])
			var apiErr *sourceapi.APIError
			if !errors.As(err, &apiErr) || apiErr.Code != "embedding_invalid_vector" {
				t.Fatalf("embed() error = %v, want embedding_invalid_vector", err)
			}
		})
	}
}

func TestChatStreamingEmitsOnlyValidatedTextDeltas(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Accept") != "text/event-stream" {
			t.Fatalf("stream request path/accept = %s / %s", r.URL.Path, r.Header.Get("Accept"))
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Hello \"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"BiliSail\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer server.Close()
	client, err := newOpenAIClient(RoleConfig{BaseURL: server.URL + "/v1", Model: "test"}, time.Second*2)
	if err != nil {
		t.Fatal(err)
	}
	var got strings.Builder
	err = client.chatStream(context.Background(), []chatMessage{{Role: "user", Content: "hi"}}, func(delta string) error {
		got.WriteString(delta)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.String() != "Hello BiliSail" {
		t.Fatalf("stream text = %q", got.String())
	}
}

func TestChatStreamingReturnsSafeErrorForMalformedProviderEvent(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {bad json}\n\n"))
	}))
	defer server.Close()
	client, err := newOpenAIClient(RoleConfig{BaseURL: server.URL, Model: "test"}, time.Second*2)
	if err != nil {
		t.Fatal(err)
	}
	err = client.chatStream(context.Background(), []chatMessage{{Role: "user", Content: "hello"}}, func(string) error { return nil })
	var apiErr *sourceapi.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != "ai_invalid_response" || strings.Contains(err.Error(), "bad json") {
		t.Fatalf("chatStream() error = %#v", err)
	}
}
