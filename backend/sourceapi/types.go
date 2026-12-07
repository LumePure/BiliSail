// Package sourceapi defines the versioned source contract shared by the Go
// runtime, source adapters, and higher-level recommendation services.
package sourceapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

const ProtocolVersion = "v1"

const (
	TaskQueued    = "queued"
	TaskLeased    = "leased"
	TaskSucceeded = "succeeded"
	TaskFailed    = "failed"
	TaskCancelled = "cancelled"
)

type Principal struct {
	ID             string
	AllowedSources []string
	// RecommendationProfile grants access to personalized recommendations and
	// profile data. Only the application bearer issuer can grant it.
	RecommendationProfile bool
}

func (p Principal) AllowsSource(sourceID string) bool {
	for _, allowed := range p.AllowedSources {
		if allowed == sourceID {
			return true
		}
	}
	return false
}

type Authenticator interface {
	Authenticate(ctx context.Context, token string) (Principal, error)
}

// APIError is a safe, user-visible error. Internal errors are wrapped at the
// HTTP boundary and never copied into API responses.
type APIError struct {
	Status  int
	Code    string
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

func Error(status int, code, message string) *APIError {
	return &APIError{Status: status, Code: code, Message: message}
}

func AsAPIError(err error) (*APIError, bool) {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr, true
	}
	return nil, false
}

type Capabilities struct {
	SourceVersion  string   `json:"sourceVersion"`
	CandidateTypes []string `json:"candidateTypes"`
	EventTypes     []string `json:"eventTypes"`
	TaskTypes      []string `json:"taskTypes"`
	Operations     []string `json:"operations"`
}

type Source struct {
	SourceID     string       `json:"sourceId"`
	Capabilities Capabilities `json:"capabilities"`
	UpdatedAtMs  int64        `json:"updatedAtMs"`
}

type Account struct {
	SourceID          string `json:"sourceId"`
	AccountID         string `json:"accountId"`
	PlatformAccountID string `json:"platformAccountId"`
	DisplayName       string `json:"displayName,omitempty"`
	CreatedAtMs       int64  `json:"createdAtMs"`
	UpdatedAtMs       int64  `json:"updatedAtMs"`
}

type CandidateInput struct {
	PlatformItemID string          `json:"platformItemId"`
	Kind           string          `json:"kind"`
	Visibility     string          `json:"visibility,omitempty"`
	URL            string          `json:"url"`
	Title          string          `json:"title"`
	Description    string          `json:"description,omitempty"`
	PublishedAtMs  *int64          `json:"publishedAtMs,omitempty"`
	Metadata       json.RawMessage `json:"metadata,omitempty"`
}

type CandidateBatch struct {
	IdempotencyKey string           `json:"idempotencyKey"`
	Items          []CandidateInput `json:"items"`
}

type Candidate struct {
	CandidateID    string          `json:"candidateId"`
	PlatformItemID string          `json:"platformItemId"`
	Kind           string          `json:"kind"`
	Visibility     string          `json:"visibility"`
	URL            string          `json:"url"`
	Title          string          `json:"title"`
	Description    string          `json:"description,omitempty"`
	PublishedAtMs  *int64          `json:"publishedAtMs,omitempty"`
	Metadata       json.RawMessage `json:"metadata"`
	ReceivedAtMs   int64           `json:"receivedAtMs"`
}

type BatchReceipt struct {
	ReceiptID      string   `json:"receiptId"`
	AcceptedCount  int      `json:"acceptedCount"`
	DuplicateCount int      `json:"duplicateCount"`
	ItemIDs        []string `json:"itemIds"`
	Replayed       bool     `json:"replayed"`
}

type EventInput struct {
	PlatformEventID string          `json:"platformEventId"`
	CandidateID     string          `json:"candidateId"`
	EventType       string          `json:"eventType"`
	OccurredAtMs    int64           `json:"occurredAtMs"`
	Metadata        json.RawMessage `json:"metadata,omitempty"`
}

type EventBatch struct {
	IdempotencyKey string       `json:"idempotencyKey"`
	Items          []EventInput `json:"items"`
}

type Event struct {
	Sequence int64  `json:"sequence"`
	EventID  string `json:"eventId"`
	EventInput
	ReceivedAtMs int64 `json:"receivedAtMs"`
}

type EventPage struct {
	Items      []Event `json:"items"`
	NextCursor int64   `json:"nextCursor"`
}

type CandidatePage struct {
	Items      []Candidate `json:"items"`
	NextCursor string      `json:"nextCursor,omitempty"`
}

type TaskInput struct {
	IdempotencyKey string          `json:"idempotencyKey"`
	TaskType       string          `json:"taskType"`
	Payload        json.RawMessage `json:"payload"`
	MaxAttempts    int             `json:"maxAttempts,omitempty"`
}

type Task struct {
	TaskID        string          `json:"taskId"`
	SourceID      string          `json:"sourceId"`
	AccountID     string          `json:"accountId"`
	TaskType      string          `json:"taskType"`
	Payload       json.RawMessage `json:"payload"`
	Status        string          `json:"status"`
	Attempts      int             `json:"attempts"`
	MaxAttempts   int             `json:"maxAttempts"`
	AvailableAtMs int64           `json:"availableAtMs"`
	CreatedAtMs   int64           `json:"createdAtMs"`
	UpdatedAtMs   int64           `json:"updatedAtMs"`
	Result        json.RawMessage `json:"result,omitempty"`
	Error         *TaskError      `json:"error,omitempty"`
}

type TaskLease struct {
	Task             Task   `json:"task"`
	Attempt          int    `json:"attempt"`
	AttemptID        string `json:"attemptId"`
	LeaseToken       string `json:"leaseToken"`
	LeaseExpiresAtMs int64  `json:"leaseExpiresAtMs"`
}

type TaskLeaseRenewalInput struct {
	LeaseToken      string `json:"leaseToken,omitempty"`
	AttemptID       string `json:"attemptId,omitempty"`
	LeaseDurationMs int64  `json:"leaseDurationMs"`
}

type TaskLeaseRenewal struct {
	TaskID           string `json:"taskId"`
	Attempt          int    `json:"attempt"`
	LeaseExpiresAtMs int64  `json:"leaseExpiresAtMs"`
}

type TaskResultInput struct {
	LeaseToken string `json:"leaseToken"`
	TaskOutcome
}

type TaskOutcome struct {
	ResultID string          `json:"resultId"`
	Status   string          `json:"status"`
	Payload  json.RawMessage `json:"payload,omitempty"`
	Error    *TaskError      `json:"error,omitempty"`
}

type TaskError struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}

type TaskResultReceipt struct {
	TaskID                 string `json:"taskId"`
	Status                 string `json:"status"`
	Attempt                int    `json:"attempt"`
	NextRetryAtMs          int64  `json:"nextRetryAtMs,omitempty"`
	Replayed               bool   `json:"replayed"`
	CandidateAcceptedCount int    `json:"-"`
}

type StreamEvent struct {
	ID          int64           `json:"id"`
	SourceID    string          `json:"sourceId"`
	AccountID   string          `json:"accountId"`
	EventType   string          `json:"eventType"`
	CreatedAtMs int64           `json:"createdAtMs"`
	Data        json.RawMessage `json:"data"`
}

func NormalizeJSONObject(raw json.RawMessage) (json.RawMessage, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return json.RawMessage(`{}`), nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if _, ok := value.(map[string]any); !ok {
		return nil, errors.New("expected JSON object")
	}
	if hasCredentialKey(value) {
		return nil, errors.New("credential fields cannot be stored")
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, errors.New("multiple JSON values")
		}
		return nil, err
	}
	canonical, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return canonical, nil
}

func IsCredentialKey(key string) bool {
	normalized := strings.NewReplacer("-", "", "_", "").Replace(strings.ToLower(key))
	switch normalized {
	case "cookie", "setcookie", "cookieheader", "sessdata", "bilijct", "csrf", "csrftoken",
		"authorization", "token", "accesstoken", "refreshtoken", "apikey", "password", "sessiontoken",
		"devicekey", "leasetoken", "signature", "xamzsignature":
		return true
	}
	return false
}

func hasCredentialKey(value any) bool {
	switch value := value.(type) {
	case map[string]any:
		for key, nested := range value {
			if IsCredentialKey(key) || hasCredentialKey(nested) {
				return true
			}
		}
	case []any:
		for _, nested := range value {
			if hasCredentialKey(nested) {
				return true
			}
		}
	}
	return false
}
