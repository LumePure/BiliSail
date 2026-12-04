package httpapi_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CKopoer/BiliSail/backend/internal/auth"
	"github.com/CKopoer/BiliSail/backend/internal/httpapi"
	"github.com/CKopoer/BiliSail/backend/internal/sqlite"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

type tokenAuthenticator map[string]sourceapi.Principal

func (a tokenAuthenticator) Authenticate(_ context.Context, token string) (sourceapi.Principal, error) {
	principal, ok := a[token]
	if !ok {
		return sourceapi.Principal{}, errors.New("invalid token")
	}
	return principal, nil
}

type testClock struct {
	mu  sync.RWMutex
	now time.Time
}

func newTestClock() *testClock {
	return &testClock{now: time.Date(2026, time.December, 3, 12, 0, 0, 0, time.UTC)}
}

func (c *testClock) Now() time.Time {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type runningAPI struct {
	server *httptest.Server
	store  *sqlite.Store
	once   sync.Once
}

func startAPI(t *testing.T, dbPath string, clock *testClock) *runningAPI {
	t.Helper()

	store, err := sqlite.Open(dbPath)
	if err != nil {
		t.Fatalf("open SQLite store: %v", err)
	}
	auth := tokenAuthenticator{
		"owner-token": {ID: "owner", AllowedSources: []string{"demo"}},
		"other-token": {ID: "other", AllowedSources: []string{"demo"}},
	}
	handler := httpapi.NewHandler(store, auth, httpapi.Options{
		Now:                clock.Now,
		StreamPollInterval: 10 * time.Millisecond,
	})
	api := &runningAPI{server: httptest.NewServer(handler), store: store}
	t.Cleanup(api.close)
	return api
}

func (a *runningAPI) close() {
	a.once.Do(func() {
		a.server.Close()
		_ = a.store.Close()
	})
}

func requestJSON(t *testing.T, client *http.Client, baseURL, token, method, path string, payload any) (int, map[string]any) {
	t.Helper()

	var body bytes.Buffer
	if payload != nil {
		if err := json.NewEncoder(&body).Encode(payload); err != nil {
			t.Fatalf("encode request: %v", err)
		}
	}
	req, err := http.NewRequest(method, baseURL+path, &body)
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("send %s %s: %v", method, path, err)
	}
	defer resp.Body.Close()

	var decoded map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&decoded); err != nil {
		t.Fatalf("decode %s response (status %d): %v", path, resp.StatusCode, err)
	}
	return resp.StatusCode, decoded
}

func createAccountAndCapabilities(t *testing.T, api *runningAPI) {
	t.Helper()

	client := api.server.Client()
	status, _ := requestJSON(t, client, api.server.URL, "owner-token", http.MethodPut,
		"/api/v1/sources/demo/capabilities", map[string]any{
			"sourceVersion":  "2026-12-03",
			"candidateTypes": []string{"video"},
			"eventTypes":     []string{"watch.completed"},
			"taskTypes":      []string{"search"},
			"operations":     []string{"candidate.ingest", "event.ingest", "task.claim"},
		})
	if status != http.StatusOK {
		t.Fatalf("register capabilities status = %d, want %d", status, http.StatusOK)
	}
	status, _ = requestJSON(t, client, api.server.URL, "owner-token", http.MethodPut,
		"/api/v1/sources/demo/accounts/acct-1", map[string]any{
			"platformAccountId": "42",
			"displayName":       "Demo account",
		})
	if status != http.StatusOK {
		t.Fatalf("register account status = %d, want %d", status, http.StatusOK)
	}
}

func envelopeData(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	data, ok := body["data"].(map[string]any)
	if !ok {
		t.Fatalf("response data = %#v, want object", body["data"])
	}
	return data
}

func TestSourceBatchContractIsScopedIdempotentStreamableAndDurable(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "runtime.sqlite")
	clock := newTestClock()
	api := startAPI(t, dbPath, clock)
	createAccountAndCapabilities(t, api)
	client := api.server.Client()

	status, discovery := requestJSON(t, client, api.server.URL, "owner-token", http.MethodGet, "/api/v1/sources", nil)
	if status != http.StatusOK {
		t.Fatalf("source discovery status = %d, want %d", status, http.StatusOK)
	}
	sources, ok := envelopeData(t, discovery)["sources"].([]any)
	if !ok || len(sources) != 1 {
		t.Fatalf("discovered sources = %#v, want one source", envelopeData(t, discovery)["sources"])
	}

	batch := map[string]any{
		"idempotencyKey": "batch-1",
		"items": []any{map[string]any{
			"platformItemId": "item:42",
			"kind":           "video",
			"url":            "https://example.test/items/42",
			"title":          "First item",
			"publishedAtMs":  int64(1764763200123),
			"metadata":       map[string]any{"durationMs": int64(180000)},
		}},
	}
	path := "/api/v1/sources/demo/accounts/acct-1/candidates:batch"
	status, first := requestJSON(t, client, api.server.URL, "owner-token", http.MethodPost, path, batch)
	if status != http.StatusOK {
		t.Fatalf("candidate batch status = %d, want %d: %#v", status, http.StatusOK, first)
	}
	firstData := envelopeData(t, first)
	if firstData["acceptedCount"] != float64(1) || firstData["itemIds"].([]any)[0] != "demo:item:42" {
		t.Fatalf("candidate receipt = %#v", firstData)
	}
	receiptID := firstData["receiptId"]

	status, replay := requestJSON(t, client, api.server.URL, "owner-token", http.MethodPost, path, batch)
	if status != http.StatusOK {
		t.Fatalf("candidate replay status = %d, want %d", status, http.StatusOK)
	}
	if data := envelopeData(t, replay); data["receiptId"] != receiptID || data["replayed"] != true {
		t.Fatalf("candidate replay receipt = %#v, want same receipt marked replayed", data)
	}

	conflict := map[string]any{
		"idempotencyKey": "batch-1",
		"items": []any{map[string]any{
			"platformItemId": "item:42",
			"kind":           "video",
			"url":            "https://example.test/items/42",
			"title":          "Changed body",
		}},
	}
	status, conflictBody := requestJSON(t, client, api.server.URL, "owner-token", http.MethodPost, path, conflict)
	if status != http.StatusConflict || conflictBody["error"].(map[string]any)["code"] != "idempotency_conflict" {
		t.Fatalf("conflicting idempotency key = status %d body %#v", status, conflictBody)
	}

	status, denied := requestJSON(t, client, api.server.URL, "other-token", http.MethodGet,
		"/api/v1/sources/demo/accounts/acct-1/candidates", nil)
	if status != http.StatusForbidden || denied["error"].(map[string]any)["code"] != "account_scope_denied" {
		t.Fatalf("cross-principal account read = status %d body %#v", status, denied)
	}

	eventBatch := map[string]any{
		"idempotencyKey": "events-1",
		"items": []any{map[string]any{
			"platformEventId": "evt-1",
			"candidateId":     "demo:item:42",
			"eventType":       "watch.completed",
			"occurredAtMs":    int64(1764763200999),
			"metadata":        map[string]any{"progressMs": int64(180000)},
		}},
	}
	status, _ = requestJSON(t, client, api.server.URL, "owner-token", http.MethodPost,
		"/api/v1/sources/demo/accounts/acct-1/events:batch", eventBatch)
	if status != http.StatusOK {
		t.Fatalf("event batch status = %d, want %d", status, http.StatusOK)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	streamRequest, err := http.NewRequestWithContext(ctx, http.MethodGet,
		api.server.URL+"/api/v1/sources/demo/accounts/acct-1/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	streamRequest.Header.Set("Authorization", "Bearer owner-token")
	streamRequest.Header.Set("Last-Event-ID", "0")
	streamResponse, err := client.Do(streamRequest)
	if err != nil {
		t.Fatalf("open event stream: %v", err)
	}
	if streamResponse.StatusCode != http.StatusOK || !strings.HasPrefix(streamResponse.Header.Get("Content-Type"), "text/event-stream") {
		streamResponse.Body.Close()
		t.Fatalf("stream status/content type = %d/%q", streamResponse.StatusCode, streamResponse.Header.Get("Content-Type"))
	}
	scanner := bufio.NewScanner(streamResponse.Body)
	foundEvent := false
	for scanner.Scan() {
		if strings.HasPrefix(scanner.Text(), "event: source.candidates.accepted") {
			foundEvent = true
			break
		}
	}
	streamResponse.Body.Close()
	if err := scanner.Err(); err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("read event stream: %v", err)
	}
	if !foundEvent {
		t.Fatal("event stream did not replay the persisted candidate receipt")
	}

	api.close()
	api = startAPI(t, dbPath, clock)
	status, persisted := requestJSON(t, api.server.Client(), api.server.URL, "owner-token", http.MethodGet,
		"/api/v1/sources/demo/accounts/acct-1/candidates", nil)
	if status != http.StatusOK {
		t.Fatalf("candidate read after restart status = %d, want %d", status, http.StatusOK)
	}
	items, ok := envelopeData(t, persisted)["items"].([]any)
	if !ok || len(items) != 1 || items[0].(map[string]any)["candidateId"] != "demo:item:42" {
		t.Fatalf("persisted candidates = %#v", envelopeData(t, persisted)["items"])
	}
}

func TestExpiredTaskLeaseRetriesAndLateResultCannotOverwriteCurrentAttempt(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "tasks.sqlite")
	clock := newTestClock()
	api := startAPI(t, dbPath, clock)
	createAccountAndCapabilities(t, api)
	client := api.server.Client()

	status, created := requestJSON(t, client, api.server.URL, "owner-token", http.MethodPost,
		"/api/v1/sources/demo/accounts/acct-1/tasks", map[string]any{
			"idempotencyKey": "task-1",
			"taskType":       "search",
			"payload":        map[string]any{"query": "music"},
			"maxAttempts":    2,
		})
	if status != http.StatusAccepted {
		t.Fatalf("create task status = %d, want %d: %#v", status, http.StatusAccepted, created)
	}
	createdTask, ok := envelopeData(t, created)["task"].(map[string]any)
	if !ok {
		t.Fatalf("created task = %#v", envelopeData(t, created)["task"])
	}
	taskID := createdTask["taskId"].(string)
	claimPath := "/api/v1/sources/demo/accounts/acct-1/tasks:claim"
	claim := func() map[string]any {
		t.Helper()
		status, response := requestJSON(t, client, api.server.URL, "owner-token", http.MethodPost, claimPath,
			map[string]any{"leaseDurationMs": int64(1000)})
		if status != http.StatusOK {
			t.Fatalf("claim task status = %d: %#v", status, response)
		}
		data := envelopeData(t, response)
		task, ok := data["task"].(map[string]any)
		if !ok {
			t.Fatalf("claimed task = %#v", data["task"])
		}
		task["attempt"] = data["attempt"]
		task["leaseToken"] = data["leaseToken"]
		return task
	}

	firstClaim := claim()
	if firstClaim["taskId"] != taskID || firstClaim["attempt"] != float64(1) {
		t.Fatalf("first lease = %#v", firstClaim)
	}
	firstLease := firstClaim["leaseToken"].(string)

	api.close()
	api = startAPI(t, dbPath, clock)
	client = api.server.Client()
	clock.Advance(2100 * time.Millisecond)
	secondClaim := claim()
	if secondClaim["taskId"] != taskID || secondClaim["attempt"] != float64(2) || secondClaim["leaseToken"] == firstLease {
		t.Fatalf("retried lease = %#v", secondClaim)
	}

	resultPath := "/api/v1/sources/demo/accounts/acct-1/tasks/" + taskID + "/result"
	lateStatus, late := requestJSON(t, client, api.server.URL, "owner-token", http.MethodPost, resultPath,
		map[string]any{"leaseToken": firstLease, "resultId": "result-1", "status": "succeeded", "payload": map[string]any{}})
	if lateStatus != http.StatusConflict || late["error"].(map[string]any)["code"] != "stale_lease" {
		t.Fatalf("late result = status %d body %#v", lateStatus, late)
	}

	currentResult := map[string]any{
		"leaseToken": secondClaim["leaseToken"],
		"resultId":   "result-2",
		"status":     "succeeded",
		"payload":    map[string]any{"found": 1},
	}
	status, accepted := requestJSON(t, client, api.server.URL, "owner-token", http.MethodPost, resultPath, currentResult)
	if status != http.StatusOK || envelopeData(t, accepted)["status"] != "succeeded" {
		t.Fatalf("current result = status %d body %#v", status, accepted)
	}
	status, replay := requestJSON(t, client, api.server.URL, "owner-token", http.MethodPost, resultPath, currentResult)
	if status != http.StatusOK || envelopeData(t, replay)["replayed"] != true {
		t.Fatalf("result replay = status %d body %#v", status, replay)
	}

	api.close()
	api = startAPI(t, dbPath, clock)
	status, persisted := requestJSON(t, api.server.Client(), api.server.URL, "owner-token", http.MethodGet,
		"/api/v1/sources/demo/accounts/acct-1/tasks/"+taskID, nil)
	if status != http.StatusOK {
		t.Fatalf("task read after restart status = %d", status)
	}
	persistedTask := envelopeData(t, persisted)
	if persistedTask["status"] != "succeeded" || persistedTask["attempts"] != float64(2) ||
		persistedTask["result"].(map[string]any)["found"] != float64(1) {
		t.Fatalf("task after restart = %#v", persistedTask)
	}
}

func TestEventBatchRollsBackAndCursorReadsOnlyCommittedUniqueEvents(t *testing.T) {
	api := startAPI(t, filepath.Join(t.TempDir(), "events.sqlite"), newTestClock())
	createAccountAndCapabilities(t, api)
	base := "/api/v1/sources/demo/accounts/acct-1/events"
	send := func(method, path string, payload any) (int, map[string]any) {
		t.Helper()
		return requestJSON(t, api.server.Client(), api.server.URL, "owner-token", method, path, payload)
	}
	item := map[string]any{"platformEventId": "e1", "eventType": "watch.completed", "occurredAtMs": int64(1764763200999)}
	missing := map[string]any{"platformEventId": "e2", "eventType": "watch.completed", "occurredAtMs": int64(1764763200999), "candidateId": "demo:missing"}
	status, _ := send("POST", base+":batch", map[string]any{"idempotencyKey": "a", "items": []any{item, missing}})
	if status != 422 {
		t.Fatalf("invalid batch status = %d", status)
	}
	_, page := send("GET", base, nil)
	if len(envelopeData(t, page)["items"].([]any)) != 0 {
		t.Fatalf("partial batch persisted: %#v", page)
	}
	for _, key := range []string{"a", "b"} {
		status, receipt := send("POST", base+":batch", map[string]any{"idempotencyKey": key, "items": []any{item}})
		if status != 200 || (key == "b" && envelopeData(t, receipt)["duplicateCount"] != float64(1)) {
			t.Fatalf("event key %s = %d %#v", key, status, receipt)
		}
	}
	_, page = send("GET", base, nil)
	data := envelopeData(t, page)
	if len(data["items"].([]any)) != 1 || data["nextCursor"].(float64) < 1 {
		t.Fatalf("committed events = %#v", page)
	}
	_, following := send("GET", fmt.Sprintf("%s?after=%.0f", base, data["nextCursor"]), nil)
	if len(envelopeData(t, following)["items"].([]any)) != 0 {
		t.Fatalf("cursor replayed previously read events: %#v", following)
	}
}

func TestTaskLeaseCanBeRenewedBeforeExpiration(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "renew.sqlite")
	clock := newTestClock()
	api := startAPI(t, dbPath, clock)
	createAccountAndCapabilities(t, api)
	client := api.server.Client()
	base := "/api/v1/sources/demo/accounts/acct-1/tasks"

	status, created := requestJSON(t, client, api.server.URL, "owner-token", http.MethodPost,
		base, map[string]any{"idempotencyKey": "renew", "taskType": "search", "payload": map[string]any{}})
	if status != http.StatusAccepted {
		t.Fatalf("create task status = %d, want %d: %#v", status, http.StatusAccepted, created)
	}
	taskID := envelopeData(t, created)["task"].(map[string]any)["taskId"].(string)
	status, claimed := requestJSON(t, client, api.server.URL, "owner-token", http.MethodPost,
		base+":claim", map[string]any{"leaseDurationMs": 1500})
	if status != http.StatusOK {
		t.Fatalf("claim task status = %d, want %d: %#v", status, http.StatusOK, claimed)
	}
	leaseToken := envelopeData(t, claimed)["leaseToken"].(string)
	initialExpiresAt := envelopeData(t, claimed)["leaseExpiresAtMs"].(float64)

	clock.Advance(500 * time.Millisecond)
	status, renewed := requestJSON(t, client, api.server.URL, "owner-token", http.MethodPost,
		base+"/"+taskID+"/renew", map[string]any{
			"leaseToken": leaseToken, "leaseDurationMs": 2000,
		})
	data := envelopeData(t, renewed)
	if status != http.StatusOK || data["taskId"] != taskID || data["attempt"] != float64(1) ||
		data["leaseExpiresAtMs"].(float64) <= initialExpiresAt {
		t.Fatalf("renew lease = status %d body %#v; initial expiry %v", status, renewed, initialExpiresAt)
	}
	renewedExpiresAt := data["leaseExpiresAtMs"].(float64)
	status, repeated := requestJSON(t, client, api.server.URL, "owner-token", http.MethodPost,
		base+"/"+taskID+"/renew", map[string]any{
			"leaseToken": leaseToken, "leaseDurationMs": 1000,
		})
	if status != http.StatusOK || envelopeData(t, repeated)["leaseExpiresAtMs"] != renewedExpiresAt {
		t.Fatalf("short renewal shortened lease: status %d body %#v", status, repeated)
	}

	clock.Advance(700 * time.Millisecond)
	status, current := requestJSON(t, client, api.server.URL, "owner-token", http.MethodPost,
		base+":claim", map[string]any{"leaseDurationMs": 1000})
	if status != http.StatusOK || envelopeData(t, current)["task"] != nil {
		t.Fatalf("unexpired task was claimed while renewal remained valid: status %d body %#v", status, current)
	}
}

func TestExpiredAndCancelledTaskLeasesCannotBeRenewed(t *testing.T) {
	clock := newTestClock()
	api := startAPI(t, filepath.Join(t.TempDir(), "lease-state.sqlite"), clock)
	createAccountAndCapabilities(t, api)
	client := api.server.Client()
	base := "/api/v1/sources/demo/accounts/acct-1/tasks"
	status, created := requestJSON(t, client, api.server.URL, "owner-token", http.MethodPost,
		base, map[string]any{"idempotencyKey": "renew-state", "taskType": "search", "payload": map[string]any{}})
	if status != http.StatusAccepted {
		t.Fatalf("create task status = %d: %#v", status, created)
	}
	taskID := envelopeData(t, created)["task"].(map[string]any)["taskId"].(string)
	status, claim := requestJSON(t, client, api.server.URL, "owner-token", http.MethodPost,
		base+":claim", map[string]any{"leaseDurationMs": 1000})
	if status != http.StatusOK {
		t.Fatalf("claim task status = %d: %#v", status, claim)
	}
	leaseToken := envelopeData(t, claim)["leaseToken"].(string)
	renewPath := base + "/" + taskID + "/renew"

	clock.Advance(time.Second)
	status, expired := requestJSON(t, client, api.server.URL, "owner-token", http.MethodPost,
		renewPath, map[string]any{"leaseToken": leaseToken, "leaseDurationMs": 2000})
	if status != http.StatusConflict || expired["error"].(map[string]any)["code"] != "lease_expired" {
		t.Fatalf("expired lease renewal = status %d body %#v", status, expired)
	}
	status, expiredTask := requestJSON(t, client, api.server.URL, "owner-token", http.MethodGet,
		base+"/"+taskID, nil)
	if status != http.StatusOK || envelopeData(t, expiredTask)["status"] != "queued" {
		t.Fatalf("expired task was not requeued: status %d body %#v", status, expiredTask)
	}

	clock.Advance(time.Second)
	status, retry := requestJSON(t, client, api.server.URL, "owner-token", http.MethodPost,
		base+":claim", map[string]any{"leaseDurationMs": 2000})
	if status != http.StatusOK {
		t.Fatalf("claim retry status = %d: %#v", status, retry)
	}
	retryData := envelopeData(t, retry)
	if retryData["task"].(map[string]any)["attempts"] != float64(2) {
		t.Fatalf("retry was not a new attempt: %#v", retryData)
	}
	retryToken := retryData["leaseToken"].(string)
	status, staleAttempt := requestJSON(t, client, api.server.URL, "owner-token", http.MethodPost,
		renewPath, map[string]any{"leaseToken": leaseToken, "leaseDurationMs": 2000})
	if status != http.StatusConflict || staleAttempt["error"].(map[string]any)["code"] != "stale_lease" {
		t.Fatalf("prior attempt lease renewal = status %d body %#v", status, staleAttempt)
	}
	status, cancelled := requestJSON(t, client, api.server.URL, "owner-token", http.MethodPost,
		base+"/"+taskID+"/cancel", nil)
	if status != http.StatusOK || envelopeData(t, cancelled)["status"] != "cancelled" {
		t.Fatalf("cancel task = status %d body %#v", status, cancelled)
	}
	status, afterCancel := requestJSON(t, client, api.server.URL, "owner-token", http.MethodPost,
		renewPath, map[string]any{"leaseToken": retryToken, "leaseDurationMs": 2000})
	if status != http.StatusConflict || afterCancel["error"].(map[string]any)["code"] != "stale_lease" {
		t.Fatalf("cancelled lease renewal = status %d body %#v", status, afterCancel)
	}
}

func TestExtensionTaskLeaseCanBeRenewedByAttemptID(t *testing.T) {
	clock := newTestClock()
	api := startAPI(t, filepath.Join(t.TempDir(), "extension-renew.sqlite"), clock)
	createAccountAndCapabilities(t, api)
	client := api.server.Client()
	base := "/api/v1/sources/demo/accounts/acct-1/tasks"
	status, created := requestJSON(t, client, api.server.URL, "owner-token", http.MethodPost,
		base, map[string]any{"idempotencyKey": "extension-renew", "taskType": "search", "payload": map[string]any{}})
	if status != http.StatusAccepted {
		t.Fatalf("create task status = %d: %#v", status, created)
	}
	taskID := envelopeData(t, created)["task"].(map[string]any)["taskId"].(string)
	lease, err := api.store.ClaimExtensionTask(context.Background(), "owner", "demo", "acct-1", "search", 1500, clock.Now().UnixMilli())
	if err != nil || lease == nil || lease.LeaseToken != "" {
		t.Fatalf("extension task claim = %#v, %v", lease, err)
	}
	clock.Advance(500 * time.Millisecond)
	status, renewed := requestJSON(t, client, api.server.URL, "owner-token", http.MethodPost,
		base+"/"+taskID+"/renew", map[string]any{
			"attemptId": lease.AttemptID, "leaseDurationMs": 2000,
		})
	data := envelopeData(t, renewed)
	if status != http.StatusOK || data["taskId"] != taskID || data["attempt"] != float64(1) ||
		data["leaseExpiresAtMs"].(float64) <= float64(lease.LeaseExpiresAtMs) {
		t.Fatalf("extension lease renewal = status %d body %#v; initial expiry %d", status, renewed, lease.LeaseExpiresAtMs)
	}
	status, unauthorized := requestJSON(t, client, api.server.URL, "other-token", http.MethodPost,
		base+"/"+taskID+"/renew", map[string]any{
			"attemptId": lease.AttemptID, "leaseDurationMs": 2000,
		})
	if status != http.StatusForbidden || unauthorized["error"].(map[string]any)["code"] != "account_scope_denied" {
		t.Fatalf("cross-principal extension lease renewal = status %d body %#v", status, unauthorized)
	}
}

func TestRetryReceiptSurvivesNewAttemptAndCancellation(t *testing.T) {
	clock := newTestClock()
	api := startAPI(t, filepath.Join(t.TempDir(), "retry.sqlite"), clock)
	createAccountAndCapabilities(t, api)
	base := "/api/v1/sources/demo/accounts/acct-1/tasks"
	send := func(path string, payload any) (int, map[string]any) {
		t.Helper()
		return requestJSON(t, api.server.Client(), api.server.URL, "owner-token", "POST", path, payload)
	}
	_, created := send(base, map[string]any{"idempotencyKey": "search", "taskType": "search", "payload": map[string]any{}})
	taskID := envelopeData(t, created)["task"].(map[string]any)["taskId"].(string)
	_, claimed := send(base+":claim", map[string]any{"leaseDurationMs": 2000})
	firstToken := envelopeData(t, claimed)["leaseToken"]
	_, none := send(base+":claim", map[string]any{"leaseDurationMs": 2000})
	if envelopeData(t, none)["task"] != nil {
		t.Fatalf("task was leased twice: %#v", none)
	}
	failure := map[string]any{
		"leaseToken": firstToken, "resultId": "result", "status": "failed",
		"error": map[string]any{"code": "transient", "retryable": true},
	}
	resultPath := base + "/" + taskID + "/result"
	status, failed := send(resultPath, failure)
	if status != 200 || envelopeData(t, failed)["status"] != "queued" {
		t.Fatalf("retry outcome = %d %#v", status, failed)
	}
	clock.Advance(time.Second)
	_, second := send(base+":claim", map[string]any{"leaseDurationMs": 2000})
	secondToken := envelopeData(t, second)["leaseToken"]
	if secondToken == nil || secondToken == firstToken {
		t.Fatalf("second claim = %#v", second)
	}
	status, cancelled := send(base+"/"+taskID+"/cancel", nil)
	if status != 200 || envelopeData(t, cancelled)["status"] != "cancelled" {
		t.Fatalf("cancel outcome = %d %#v", status, cancelled)
	}
	status, afterCancel := send(resultPath, map[string]any{"leaseToken": secondToken, "resultId": "result", "status": "succeeded"})
	if status != 409 || afterCancel["error"].(map[string]any)["code"] != "stale_lease" {
		t.Fatalf("cancelled attempt changed result: %d %#v", status, afterCancel)
	}
	status, repeated := send(resultPath, failure)
	data := envelopeData(t, repeated)
	original := envelopeData(t, failed)
	if status != 200 || data["replayed"] != true || data["attempt"] != float64(1) ||
		data["status"] != "queued" || data["nextRetryAtMs"] != original["nextRetryAtMs"] {
		t.Fatalf("original attempt receipt was lost: %d %#v", status, repeated)
	}
}

func TestExtensionPairingKeepsLegacyWireAndAccountBoundSession(t *testing.T) {
	clock := newTestClock()
	store, err := sqlite.Open(filepath.Join(t.TempDir(), "pairing.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	apiToken := strings.Repeat("a", 64)
	apiAuth, err := auth.NewStaticTokenAuthenticator(apiToken, sourceapi.Principal{ID: "local", AllowedSources: []string{"bili"}})
	if err != nil {
		t.Fatal(err)
	}
	const origin = "chrome-extension://abcdefghijklmnopabcdefghijklmnop"
	const deviceSecret = "test-device-secret"
	ext, err := auth.NewExtension(auth.ExtensionConfig{
		Record: fmt.Sprintf("abc123def456:%x", sha256.Sum256([]byte(deviceSecret))),
		Origin: origin, PrincipalID: "local", SourceID: "bili", AccountID: "test-1",
	}, apiToken, clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	mux := httpapi.NewHandler(store, apiAuth, httpapi.Options{Now: clock.Now})
	ext.Register(mux)
	server := httptest.NewServer(ext.WithCORS(mux))
	defer server.Close()
	status, body := requestJSON(t, server.Client(), server.URL, "", "POST", "/api/auth/extension-token",
		map[string]any{"key": "obc_ext_abc123def456." + deviceSecret})
	token, ok := body["token"].(string)
	if status != 200 || !ok || body["ok"] != true || body["expires_at"] != float64(clock.Now().Unix()+3600) {
		t.Fatalf("pairing response does not match the extension contract: status %d", status)
	}
	status, body = requestJSON(t, server.Client(), server.URL, token, "GET", "/api/auth/status", nil)
	if status != 200 || body["authenticated"] != true {
		t.Fatalf("extension bearer is not recognized: %d %#v", status, body)
	}
	status, _ = requestJSON(t, server.Client(), server.URL, token, "GET", "/api/v1/sources", nil)
	if status != 401 {
		t.Fatalf("extension token inherited service API authority, status %d", status)
	}
	ws := httptest.NewRequest("GET", "/api/runtime-stream?client=background&token="+token, nil)
	ws.Header.Set("Origin", "https://example.test")
	if _, err := ext.AuthorizeWebSocket(ws); err == nil {
		t.Fatal("unconfigured origin accepted")
	}
	ws.Header.Set("Origin", origin)
	if _, err := ext.AuthorizeHTTP(ws); err == nil {
		t.Fatal("query token accepted for ordinary HTTP")
	}
	session, err := ext.AuthorizeWebSocket(ws)
	if err != nil || session.PrincipalID != "local" || session.SourceID != "bili" || session.AccountID != "test-1" {
		t.Fatalf("socket handshake authorization did not preserve account scope: %v", err)
	}
	clock.Advance(time.Hour)
	if _, err := ext.AuthorizeWebSocket(ws); err == nil {
		t.Fatal("expired extension session accepted")
	}
}

func TestLegacyClaimIdentitySurvivesRestartAndKeepsAccountScope(t *testing.T) {
	clock := newTestClock()
	dbPath := filepath.Join(t.TempDir(), "legacy.sqlite")
	api := startAPI(t, dbPath, clock)
	createAccountAndCapabilities(t, api)
	ctx := context.Background()
	base := "/api/v1/sources/demo/accounts/"
	status, _ := requestJSON(t, api.server.Client(), api.server.URL, "other-token", "PUT", base+"acct-1",
		map[string]any{"platformAccountId": "42"})
	if status != 200 {
		t.Fatalf("independent mapping status = %d", status)
	}
	status, _ = requestJSON(t, api.server.Client(), api.server.URL, "owner-token", "POST", base+"acct-1/tasks",
		map[string]any{"idempotencyKey": "legacy-search", "taskType": "search", "payload": map[string]any{"query": "demo"}})
	if status != 202 {
		t.Fatalf("create status = %d", status)
	}
	lease, err := api.store.ClaimExtensionTask(ctx, "owner", "demo", "acct-1", "search", 5000, clock.Now().UnixMilli())
	if err != nil || lease == nil || lease.AttemptID == "" || lease.LeaseToken != "" {
		t.Fatalf("legacy claim failed or exported a lease credential: %v", err)
	}
	api.close()
	api = startAPI(t, dbPath, clock)
	outcome := sourceapi.TaskOutcome{ResultID: "final", Status: "succeeded", Payload: json.RawMessage(`{"found":1}`)}
	_, err = api.store.RecordExtensionTaskResult(ctx, "other", "demo", "acct-1", lease.AttemptID, outcome, clock.Now().UnixMilli())
	if apiErr, ok := sourceapi.AsAPIError(err); !ok || apiErr.Code != "stale_lease" {
		t.Fatalf("cross-principal attempt resolution returned %v", err)
	}
	receipt, err := api.store.RecordExtensionTaskResult(ctx, "owner", "demo", "acct-1", lease.AttemptID, outcome, clock.Now().UnixMilli())
	if err != nil || receipt.TaskID != lease.Task.TaskID || receipt.Status != "succeeded" {
		t.Fatalf("legacy attempt could not be resolved after restart: %+v %v", receipt, err)
	}
}

func TestConcurrentHTTPClaimsIssueOnlyOneLease(t *testing.T) {
	clock := newTestClock()
	api := startAPI(t, filepath.Join(t.TempDir(), "concurrent.sqlite"), clock)
	createAccountAndCapabilities(t, api)
	base := api.server.URL + "/api/v1/sources/demo/accounts/acct-1/tasks"
	status, _ := requestJSON(t, api.server.Client(), api.server.URL, "owner-token", "POST",
		"/api/v1/sources/demo/accounts/acct-1/tasks", map[string]any{"idempotencyKey": "task", "taskType": "search"})
	if status != http.StatusAccepted {
		t.Fatalf("enqueue returned %d", status)
	}
	type reply struct {
		Data struct {
			Task *sourceapi.Task `json:"task"`
		} `json:"data"`
		Err error `json:"-"`
	}
	start := make(chan struct{})
	results := make(chan reply, 2)
	for range 2 {
		go func() {
			<-start
			var result reply
			defer func() { results <- result }()
			req, err := http.NewRequest(http.MethodPost, base+":claim", strings.NewReader(`{"leaseDurationMs":5000}`))
			if err != nil {
				result.Err = err
				return
			}
			req.Header.Set("Authorization", "Bearer owner-token")
			req.Header.Set("Content-Type", "application/json")
			resp, err := api.server.Client().Do(req)
			if err != nil {
				result.Err = err
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				result.Err = fmt.Errorf("claim returned %d", resp.StatusCode)
				return
			}
			result.Err = json.NewDecoder(resp.Body).Decode(&result)
		}()
	}
	close(start)
	leases := 0
	for range 2 {
		result := <-results
		if result.Err != nil {
			t.Error(result.Err)
		}
		if result.Data.Task != nil {
			leases++
		}
	}
	if leases != 1 {
		t.Fatalf("expected one lease across both responses, got %d", leases)
	}
}
