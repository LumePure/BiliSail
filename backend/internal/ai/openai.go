package ai

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

const (
	maxAPIResponseBytes = 2 << 20
	maxAPIErrorBytes    = 1024
	maxEmbeddingBatch   = 16
	maxEmbeddingBytes   = 4096
	maxEmbeddingSize    = 8192
)

type RoleConfig struct {
	BaseURL    string `json:"baseUrl"`
	Model      string `json:"model"`
	APIKey     string `json:"apiKey,omitempty"`
	Dimensions int    `json:"dimensions,omitempty"`
}

type RuntimeConfig struct {
	Chat      RoleConfig     `json:"chat"`
	Embedding RoleConfig     `json:"embedding"`
	Director  DirectorConfig `json:"director"`
}

type DirectorConfig struct {
	Mode     string `json:"mode"`
	Strategy string `json:"strategy"`
}

const defaultDirectorMode = "off"
const defaultDirectorStrategy = "agent_jev"

type RedactedRoleConfig struct {
	Configured    bool   `json:"configured"`
	BaseURL       string `json:"baseUrl"`
	Model         string `json:"model"`
	KeyConfigured bool   `json:"keyConfigured"`
	Dimensions    int    `json:"dimensions,omitempty"`
}

type RedactedConfig struct {
	Chat      RedactedRoleConfig `json:"chat"`
	Embedding RedactedRoleConfig `json:"embedding"`
	Director  DirectorConfig     `json:"director"`
}

type openAIClient struct {
	config           RoleConfig
	baseURL          string
	client           *http.Client
	timeout          time.Duration
	local            bool
	deepSeekOfficial bool
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

func validateConfig(input RuntimeConfig) (RuntimeConfig, error) {
	roles := []struct {
		name   string
		config *RoleConfig
	}{
		{"chat", &input.Chat},
		{"embedding", &input.Embedding},
	}
	for _, role := range roles {
		cfg := role.config
		cfg.BaseURL = strings.TrimSpace(cfg.BaseURL)
		cfg.Model = strings.TrimSpace(cfg.Model)
		cfg.APIKey = strings.TrimSpace(cfg.APIKey)
		if cfg.BaseURL == "" {
			if cfg.Model != "" || cfg.APIKey != "" || cfg.Dimensions != 0 {
				return RuntimeConfig{}, sourceapi.Error(400, "invalid_ai_config", role.name+" must be disabled as a whole")
			}
			continue
		}
		if cfg.Model == "" || len(cfg.Model) > 256 || strings.ContainsAny(cfg.Model, "\r\n\x00") {
			return RuntimeConfig{}, sourceapi.Error(400, "invalid_ai_config", role.name+" model is invalid")
		}
		if len(cfg.APIKey) > 8192 || strings.ContainsAny(cfg.APIKey, "\r\n\x00") {
			return RuntimeConfig{}, sourceapi.Error(400, "invalid_ai_config", role.name+" API key is invalid")
		}
		if role.name == "embedding" && (cfg.Dimensions < 0 || cfg.Dimensions > maxEmbeddingSize) {
			return RuntimeConfig{}, sourceapi.Error(400, "invalid_ai_config", "embedding dimensions are invalid")
		}
		base, err := validateBaseURL(cfg.BaseURL)
		if err != nil {
			return RuntimeConfig{}, err
		}
		cfg.BaseURL = base
	}
	if input.Director.Mode == "" {
		input.Director.Mode = defaultDirectorMode
	}
	if input.Director.Strategy == "" {
		input.Director.Strategy = defaultDirectorStrategy
	}
	switch input.Director.Mode {
	case "off", "shadow", "enforce":
	default:
		return RuntimeConfig{}, sourceapi.Error(400, "invalid_ai_config", "director mode must be off, shadow or enforce")
	}
	switch input.Director.Strategy {
	case "agent_only", "agent_jev", "jev_recurrent":
	default:
		return RuntimeConfig{}, sourceapi.Error(400, "invalid_ai_config", "director strategy must be agent_only, agent_jev or jev_recurrent")
	}
	if input.Director.Mode != "off" {
		if input.Director.Strategy != "agent_only" {
			return RuntimeConfig{}, sourceapi.Error(400, "director_jev_required", "this director strategy requires a Jev provider")
		}
		if input.Chat.BaseURL == "" {
			return RuntimeConfig{}, sourceapi.Error(400, "director_chat_required", "the recommendation director requires a chat model")
		}
	}
	return input, nil
}

func redactedConfig(config RuntimeConfig) RedactedConfig {
	redact := func(cfg RoleConfig) RedactedRoleConfig {
		return RedactedRoleConfig{
			Configured: cfg.BaseURL != "" && cfg.Model != "",
			BaseURL:    cfg.BaseURL, Model: cfg.Model, KeyConfigured: cfg.APIKey != "", Dimensions: cfg.Dimensions,
		}
	}
	return RedactedConfig{Chat: redact(config.Chat), Embedding: redact(config.Embedding), Director: config.Director}
}

func validateBaseURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Hostname() == "" || u.User != nil || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return "", sourceapi.Error(400, "invalid_ai_config", "model baseUrl must be an absolute URL without credentials or query parameters")
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if u.Scheme != "https" && u.Scheme != "http" {
		return "", sourceapi.Error(400, "invalid_ai_config", "model baseUrl must use HTTPS or a loopback HTTP endpoint")
	}
	if u.Scheme == "http" && !isLoopbackHost(u.Hostname()) {
		return "", sourceapi.Error(400, "invalid_ai_config", "plain HTTP is allowed only for localhost or a loopback IP")
	}
	pathLower := strings.ToLower(u.Path)
	for _, marker := range []string{"api_key", "api-key", "apikey", "access_token", "access-token", "auth_token", "auth-token", "secret"} {
		if strings.Contains(pathLower, marker) {
			return "", sourceapi.Error(400, "invalid_ai_config", "model baseUrl path must not contain credential-like values")
		}
	}
	for _, segment := range strings.Split(strings.Trim(pathLower, "/"), "/") {
		if segment == "token" || segment == "key" {
			return "", sourceapi.Error(400, "invalid_ai_config", "model baseUrl path must not contain credential-like values")
		}
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func newOpenAIClient(config RoleConfig, timeout time.Duration) (*openAIClient, error) {
	if config.BaseURL == "" || config.Model == "" {
		return nil, sourceapi.Error(503, "ai_not_configured", "this AI role has not been configured")
	}
	baseURL, err := validateBaseURL(config.BaseURL)
	if err != nil {
		return nil, err
	}
	u, _ := url.Parse(baseURL)
	transport := http.DefaultTransport
	local := isLoopbackHost(u.Hostname())
	if local {
		transport = loopbackTransport
	}
	return &openAIClient{
		config:           config,
		baseURL:          baseURL,
		timeout:          timeout,
		local:            local,
		deepSeekOfficial: u.Scheme == "https" && strings.EqualFold(u.Hostname(), "api.deepseek.com"),
		client: &http.Client{
			Timeout:   timeout,
			Transport: transport,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

func (c *openAIClient) allowsCandidate(candidate sourceapi.Candidate) bool {
	return c.local || candidate.Visibility == "public"
}

var loopbackTransport = func() *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	dialer := &net.Dialer{
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			ip := net.ParseIP(host)
			if ip == nil || !ip.IsLoopback() {
				return errors.New("model loopback endpoint resolved outside loopback")
			}
			return nil
		},
	}
	transport.DialContext = dialer.DialContext
	return transport
}()

func (c *openAIClient) endpoint(path string) string {
	return c.baseURL + "/" + path
}

func (c *openAIClient) newRequest(ctx context.Context, endpoint string, body any) (*http.Request, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	if c.config.APIKey != "" {
		request.Header.Set("Authorization", "Bearer "+c.config.APIKey)
	}
	return request, nil
}

func (c *openAIClient) chat(ctx context.Context, messages []chatMessage, jsonMode bool) (string, error) {
	return c.chatWithTokenBudget(ctx, messages, jsonMode, 0)
}

func (c *openAIClient) chatWithTokenBudget(ctx context.Context, messages []chatMessage, jsonMode bool, maxTokens int) (string, error) {
	body := map[string]any{"model": c.config.Model, "messages": messages}
	if jsonMode {
		body["response_format"] = map[string]string{"type": "json_object"}
		// DeepSeek enables thinking by default. These calls select from a
		// bounded schema, so use its documented non-thinking mode.
		if c.deepSeekOfficial {
			body["thinking"] = map[string]string{"type": "disabled"}
			if maxTokens == 0 {
				maxTokens = 2048
			}
		}
	}
	if maxTokens > 0 {
		body["max_tokens"] = maxTokens
	}
	request, err := c.newRequest(ctx, c.endpoint("chat/completions"), body)
	if err != nil {
		return "", err
	}
	response, err := c.client.Do(request)
	if err != nil {
		return "", providerError(err, c.timeout)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return "", providerHTTPError(response)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxAPIResponseBytes+1))
	if err != nil {
		return "", providerError(err, c.timeout)
	}
	if len(data) > maxAPIResponseBytes {
		return "", sourceapi.Error(502, "ai_invalid_response", "model response exceeded the configured limit")
	}
	var result struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(data, &result); err != nil || len(result.Choices) != 1 {
		return "", sourceapi.Error(502, "ai_invalid_response", "model returned an invalid chat response")
	}
	if reason := result.Choices[0].FinishReason; reason != "" && reason != "stop" {
		return "", sourceapi.Error(502, "ai_incomplete_response", "model did not finish the response")
	}
	if strings.TrimSpace(result.Choices[0].Message.Content) == "" {
		return "", sourceapi.Error(502, "ai_invalid_response", "model returned no final answer")
	}
	return result.Choices[0].Message.Content, nil
}

func (c *openAIClient) chatStream(ctx context.Context, messages []chatMessage, onDelta func(string) error) error {
	request, err := c.newRequest(ctx, c.endpoint("chat/completions"), map[string]any{
		"model": c.config.Model, "messages": messages, "stream": true,
	})
	if err != nil {
		return err
	}
	request.Header.Set("Accept", "text/event-stream")
	response, err := c.client.Do(request)
	if err != nil {
		return providerError(err, c.timeout)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return providerHTTPError(response)
	}
	if !strings.Contains(strings.ToLower(response.Header.Get("Content-Type")), "text/event-stream") {
		return sourceapi.Error(502, "ai_invalid_response", "model did not return an event stream")
	}
	scanner := bufio.NewScanner(io.LimitReader(response.Body, maxAPIResponseBytes+1))
	scanner.Buffer(make([]byte, 0, 4096), 1<<20)
	var total int
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			return nil
		}
		var frame struct {
			Choices []struct {
				FinishReason string `json:"finish_reason"`
				Delta        struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(data), &frame); err != nil {
			return sourceapi.Error(502, "ai_invalid_response", "model stream contained an invalid event")
		}
		if len(frame.Choices) == 0 {
			continue
		}
		if reason := frame.Choices[0].FinishReason; reason != "" && reason != "stop" {
			return sourceapi.Error(502, "ai_incomplete_response", "model did not finish the response")
		}
		if frame.Choices[0].Delta.Content == "" {
			continue
		}
		delta := frame.Choices[0].Delta.Content
		total += len(delta)
		if total > 64*1024 {
			return sourceapi.Error(502, "ai_invalid_response", "model response exceeded the configured limit")
		}
		if err := onDelta(delta); err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return sourceapi.Error(502, "ai_provider_failed", "model stream ended unexpectedly")
	}
	return sourceapi.Error(502, "ai_provider_failed", "model stream ended before completion")
}

func (c *openAIClient) embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 || len(texts) > maxEmbeddingBatch {
		return nil, sourceapi.Error(400, "invalid_embedding_batch", "embedding batch size is invalid")
	}
	input := make([]any, len(texts))
	for i, text := range texts {
		if len(text) == 0 || len(text) > maxEmbeddingBytes {
			return nil, sourceapi.Error(400, "invalid_embedding_input", "embedding input is empty or exceeds 4096 bytes")
		}
		input[i] = text
	}
	body := map[string]any{"model": c.config.Model, "input": input}
	if c.config.Dimensions > 0 {
		body["dimensions"] = c.config.Dimensions
	}
	request, err := c.newRequest(ctx, c.endpoint("embeddings"), body)
	if err != nil {
		return nil, err
	}
	response, err := c.client.Do(request)
	if err != nil {
		return nil, providerError(err, c.timeout)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, providerHTTPError(response)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxAPIResponseBytes+1))
	if err != nil {
		return nil, providerError(err, c.timeout)
	}
	if len(data) > maxAPIResponseBytes {
		return nil, sourceapi.Error(502, "ai_invalid_response", "embedding response exceeded the configured limit")
	}
	var result struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &result); err != nil || len(result.Data) != len(texts) {
		return nil, sourceapi.Error(502, "ai_invalid_response", "model returned an invalid embedding response")
	}
	sort.Slice(result.Data, func(i, j int) bool { return result.Data[i].Index < result.Data[j].Index })
	vectors := make([][]float32, len(texts))
	dimensions := c.config.Dimensions
	for i, item := range result.Data {
		if item.Index != i || len(item.Embedding) == 0 || len(item.Embedding) > maxEmbeddingSize ||
			(dimensions > 0 && len(item.Embedding) != dimensions) {
			return nil, sourceapi.Error(502, "embedding_invalid_vector", "model returned an invalid embedding vector")
		}
		if dimensions == 0 {
			dimensions = len(item.Embedding)
		}
		norm := 0.0
		vector := make([]float32, len(item.Embedding))
		for j, value := range item.Embedding {
			if math.IsNaN(float64(value)) || math.IsInf(float64(value), 0) {
				return nil, sourceapi.Error(502, "embedding_invalid_vector", "model returned an invalid embedding vector")
			}
			norm += float64(value) * float64(value)
			vector[j] = value
		}
		if norm <= 0 {
			return nil, sourceapi.Error(502, "embedding_invalid_vector", "model returned a zero-length embedding vector")
		}
		scale := float32(1 / math.Sqrt(norm))
		for j := range vector {
			vector[j] *= scale
		}
		vectors[i] = vector
	}
	return vectors, nil
}

func providerHTTPError(response *http.Response) error {
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, maxAPIErrorBytes))
	switch response.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return sourceapi.Error(502, "ai_provider_auth", "model service rejected the credentials or model access")
	case http.StatusPaymentRequired:
		return sourceapi.Error(503, "ai_provider_billing", "model service requires a balance or quota")
	case http.StatusTooManyRequests:
		return sourceapi.Error(503, "ai_provider_rate_limited", "model service rate limit was reached")
	case http.StatusNotFound:
		return sourceapi.Error(502, "ai_provider_not_found", "model endpoint or model name was not found")
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return sourceapi.Error(502, "ai_provider_rejected", "model service did not accept the request parameters")
	}
	if response.StatusCode >= 300 && response.StatusCode < 400 {
		return sourceapi.Error(502, "ai_provider_failed", "model service attempted a redirect")
	}
	return sourceapi.Error(502, "ai_provider_failed", "model service rejected the request")
}

func providerError(err error, timeout time.Duration) error {
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return sourceapi.Error(504, "ai_provider_timeout", fmt.Sprintf("model request exceeded %d seconds", int(timeout.Seconds())))
	}
	return sourceapi.Error(502, "ai_provider_failed", "model service could not be reached")
}

func (c *openAIClient) testChat(ctx context.Context) error {
	call, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	content, err := c.chat(call, []chatMessage{
		{Role: "system", Content: `Return one JSON object only: {"ok":true}.`},
		{Role: "user", Content: "Check JSON output."},
	}, true)
	if err != nil {
		return err
	}
	var probe struct {
		OK bool `json:"ok"`
	}
	if json.Unmarshal([]byte(content), &probe) != nil || !probe.OK {
		return sourceapi.Error(502, "ai_invalid_response", "chat model did not return a valid check response")
	}
	return nil
}

func (c *openAIClient) testEmbedding(ctx context.Context) error {
	call, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	_, err := c.embed(call, []string{"BiliSail embedding connection check"})
	return err
}
