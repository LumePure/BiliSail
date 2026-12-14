package extensionbridge

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CKopoer/BiliSail/backend/internal/auth"
	"github.com/CKopoer/BiliSail/backend/internal/sqlite"
	"github.com/CKopoer/BiliSail/backend/platform/bilibili"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

const testOrigin = "chrome-extension://aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const testAttemptID = "12345678-1234-1234-1234-123456789012"

func TestNextTaskUsesAuthenticatedBilibiliScopeAndLegacyShape(t *testing.T) {
	lease := &sourceapi.TaskLease{
		Task: sourceapi.Task{
			TaskID: "business-task-1", SourceID: "bilibili", AccountID: "bilibili-12345",
			TaskType: "search", Payload: json.RawMessage(`{"query":"space cats","limit":20,"page":2,"page_size":10,"order":"pubdate","discovery_lane":"recent"}`),
		},
		AttemptID: testAttemptID,
	}
	server, repo, token := startBridge(t, Options{Origin: testOrigin, Repository: &fakeRepository{lease: lease}})
	response := doRequest(t, server.Client(), http.MethodGet, server.URL+"/api/sources/bili/next-task", testOrigin, token, nil)
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", response.StatusCode)
	}
	var task map[string]any
	if err := json.NewDecoder(response.Body).Decode(&task); err != nil {
		t.Fatal(err)
	}
	if task["id"] != testAttemptID || task["type"] != "search" || task["query"] != "space cats" || task["page"] != float64(2) || task["order"] != "pubdate" {
		t.Fatalf("legacy task = %#v", task)
	}
	if len(repo.claims) != 1 || repo.claims[0].principal != "test-principal" || repo.claims[0].source != "bilibili" || repo.claims[0].account != "bilibili-12345" || repo.claims[0].taskType != "search" {
		t.Fatalf("task claim scope = %#v", repo.claims)
	}
}

func TestLegacyHTTPRoutesRejectMismatchedOriginAndAuthenticateOriginlessGET(t *testing.T) {
	server, repo, token := startBridge(t, Options{Origin: testOrigin, Repository: &fakeRepository{}})
	for _, test := range []struct {
		origin, token string
		want          int
	}{
		{"chrome-extension://bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", token, http.StatusForbidden},
		{"", "", http.StatusUnauthorized},
		{"", token, http.StatusNoContent},
	} {
		response := doRequest(t, server.Client(), http.MethodGet, server.URL+"/api/sources/bili/next-task", test.origin, test.token, nil)
		response.Body.Close()
		if response.StatusCode != test.want {
			t.Errorf("origin %q status = %d, want %d", test.origin, response.StatusCode, test.want)
		}
	}
	if len(repo.claims) != 1 {
		t.Fatalf("unauthorized requests reached task repository: %#v", repo.claims)
	}
}

func TestTaskResultNormalizesCandidatesAndReplaysSameAttemptIdempotently(t *testing.T) {
	secret := randomHex(t, 16)
	server, repo, token := startBridge(t, Options{Origin: testOrigin, Repository: &fakeRepository{}})
	body, err := json.Marshal(map[string]any{
		"task_id": testAttemptID,
		"status":  "ok",
		"videos": []any{map[string]any{
			"bvid": "BV1AbCdEfGhJ", "title": "Public result", "pubdate": 1700000000,
			"cookie": secret, "pic": "https://i0.hdslb.com/bfs/archive/cover.jpg?token=discard-me",
		}},
		"debug": map[string]any{"cookie": secret},
	})
	if err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 2; attempt++ {
		response := doRequest(t, server.Client(), http.MethodPost, server.URL+"/api/sources/bili/task-result", testOrigin, token, body)
		if response.StatusCode != http.StatusOK {
			response.Body.Close()
			t.Fatalf("status = %d", response.StatusCode)
		}
		var receipt map[string]any
		if err := json.NewDecoder(response.Body).Decode(&receipt); err != nil {
			response.Body.Close()
			t.Fatal(err)
		}
		response.Body.Close()
		if receipt["ok"] != true || receipt["enqueued"] != float64(1) {
			t.Fatalf("legacy receipt = %#v", receipt)
		}
	}
	if len(repo.candidateBatches) != 2 || repo.candidateBatches[0].IdempotencyKey == "" || repo.candidateBatches[0].IdempotencyKey != repo.candidateBatches[1].IdempotencyKey {
		t.Fatalf("candidate batch keys = %#v", repo.candidateBatches)
	}
	if len(repo.outcomes) != 2 || repo.outcomes[0].ResultID != repo.outcomes[1].ResultID || repo.outcomes[0].Status != sourceapi.TaskSucceeded {
		t.Fatalf("recorded outcomes = %#v", repo.outcomes)
	}
	candidateJSON, _ := json.Marshal(repo.candidateBatches[0].Items[0])
	for _, forbidden := range []string{secret, "cookie", "discard-me", "token"} {
		if strings.Contains(strings.ToLower(string(candidateJSON)), strings.ToLower(forbidden)) {
			t.Errorf("normalized candidate contains %q: %s", forbidden, candidateJSON)
		}
	}
}

func TestPartialTaskResultIngestsCandidatesWithoutEndingTheLease(t *testing.T) {
	repository := &fakeRepository{lease: &sourceapi.TaskLease{
		AttemptID: testAttemptID, LeaseExpiresAtMs: time.Now().Add(time.Minute).UnixMilli(),
		Task: sourceapi.Task{TaskID: "task-1", Payload: json.RawMessage(`{"query":"cats"}`)},
	}}
	server, repo, token := startBridge(t, Options{Origin: testOrigin, Repository: repository})
	response := doRequest(t, server.Client(), http.MethodGet, server.URL+"/api/sources/bili/next-task", testOrigin, token, nil)
	response.Body.Close()
	body, _ := json.Marshal(map[string]any{"task_id": testAttemptID, "status": "partial", "videos": []any{map[string]any{"bvid": "BV1AbCdEfGhJ", "title": "Partial result"}}})
	response = doRequest(t, server.Client(), http.MethodPost, server.URL+"/api/sources/bili/task-result", testOrigin, token, body)
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || len(repo.candidateBatches) != 1 || len(repo.outcomes) != 0 {
		t.Fatalf("status=%d candidate batches=%d terminal outcomes=%d", response.StatusCode, len(repo.candidateBatches), len(repo.outcomes))
	}
}

func TestCancelledAndUnknownAttemptsCannotPublishCandidates(t *testing.T) {
	store, err := sqlite.Open(t.TempDir() + "/source.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	now := time.Now().UnixMilli()
	if _, err := bilibili.RegisterAccount(ctx, store, "test-principal", "12345", "", now); err != nil {
		t.Fatal(err)
	}
	task, _, err := store.EnqueueTask(ctx, "test-principal", "bilibili", "bilibili-12345", sourceapi.TaskInput{
		IdempotencyKey: "query-1", TaskType: "search", Payload: json.RawMessage(`{"query":"cats"}`),
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	server, _, token := startBridge(t, Options{Repository: store})
	response := doRequest(t, server.Client(), http.MethodGet, server.URL+"/api/sources/bili/next-task", testOrigin, token, nil)
	var lease struct {
		ID string `json:"id"`
	}
	err = json.NewDecoder(response.Body).Decode(&lease)
	response.Body.Close()
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("claim: %d %v", response.StatusCode, err)
	}
	if _, err := store.CancelTask(ctx, "test-principal", "bilibili", "bilibili-12345", task.TaskID, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	for _, result := range []struct{ id, status string }{{lease.ID, "ok"}, {lease.ID, "partial"}, {testAttemptID, "ok"}} {
		body := fmt.Appendf(nil, `{"task_id":%q,"status":%q,"videos":[{"bvid":"BV1AbCdEfGhJ","title":"Cancelled"}]}`, result.id, result.status)
		response := doRequest(t, server.Client(), http.MethodPost, server.URL+"/api/sources/bili/task-result", testOrigin, token, body)
		response.Body.Close()
		if response.StatusCode != http.StatusConflict {
			t.Errorf("%s result: status %d, want 409", result.status, response.StatusCode)
		}
	}
	page, err := store.ListCandidates(ctx, "test-principal", "bilibili", "bilibili-12345", "", 10)
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("cancelled/unknown task published candidates: %v %v", page, err)
	}
}

func TestTerminalResultReplaysThroughSQLiteAndCannotChangeCandidates(t *testing.T) {
	store, err := sqlite.Open(t.TempDir() + "/source.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	now := time.Now().UnixMilli()
	if _, err := bilibili.RegisterAccount(ctx, store, "test-principal", "12345", "", now); err != nil {
		t.Fatal(err)
	}
	_, _, err = store.EnqueueTask(ctx, "test-principal", "bilibili", "bilibili-12345", sourceapi.TaskInput{
		IdempotencyKey: "query-1", TaskType: "search", Payload: json.RawMessage(`{"query":"cats"}`),
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	server, _, token := startBridge(t, Options{Repository: store})
	response := doRequest(t, server.Client(), http.MethodGet, server.URL+"/api/sources/bili/next-task", testOrigin, token, nil)
	var lease struct {
		ID string `json:"id"`
	}
	err = json.NewDecoder(response.Body).Decode(&lease)
	response.Body.Close()
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("claim: %d %v", response.StatusCode, err)
	}
	post := func(server *httptest.Server, token, title string) (int, int) {
		t.Helper()
		body := fmt.Appendf(nil, `{"task_id":%q,"status":"ok","videos":[{"bvid":"BV1AbCdEfGhJ","title":%q}]}`, lease.ID, title)
		result := doRequest(t, server.Client(), http.MethodPost, server.URL+"/api/sources/bili/task-result", testOrigin, token, body)
		defer result.Body.Close()
		var receipt struct {
			Enqueued int `json:"enqueued"`
		}
		if err := json.NewDecoder(result.Body).Decode(&receipt); err != nil {
			t.Fatal(err)
		}
		return result.StatusCode, receipt.Enqueued
	}
	if status, n := post(server, token, "Original"); status != 200 || n != 1 {
		t.Fatalf("initial result = %d, %d", status, n)
	}
	restarted, _, token := startBridge(t, Options{Repository: store})
	if status, n := post(restarted, token, "Original"); status != 200 || n != 1 {
		t.Fatalf("replay = %d, %d", status, n)
	}
	if status, _ := post(restarted, token, "Changed"); status != 409 {
		t.Fatalf("changed result = %d", status)
	}
	page, err := store.ListCandidates(ctx, "test-principal", "bilibili", "bilibili-12345", "", 10)
	if err != nil || len(page.Items) != 1 || page.Items[0].Title != "Original" {
		t.Fatalf("candidates = %v, %v", page, err)
	}
}

func TestEventsRouteBindsAccountFiltersOtherPlatformsAndUsesStableBatchKey(t *testing.T) {
	server, repo, token := startBridge(t, Options{Origin: testOrigin, Repository: &fakeRepository{}})
	body := []byte(`{"events":[{"event_id":"event-1","source_platform":"bilibili","type":"like","timestamp":1730000000123,"metadata":{"content_id":"BV1AbCdEfGhJ"}},{"event_id":"event-2","source_platform":"x","type":"click","timestamp":1730000000124}]}`)
	for attempt := 0; attempt < 2; attempt++ {
		response := doRequest(t, server.Client(), http.MethodPost, server.URL+"/api/events", testOrigin, token, body)
		if response.StatusCode != http.StatusOK {
			response.Body.Close()
			t.Fatalf("status = %d", response.StatusCode)
		}
		var result struct {
			Accepted int `json:"accepted"`
			Rejected []struct {
				Index  int    `json:"index"`
				Reason string `json:"reason"`
			} `json:"rejected"`
		}
		if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
			response.Body.Close()
			t.Fatal(err)
		}
		response.Body.Close()
		if result.Accepted != 1 || len(result.Rejected) != 1 || result.Rejected[0].Index != 1 {
			t.Fatalf("legacy event receipt = %#v", result)
		}
	}
	if len(repo.eventBatches) != 2 || repo.eventBatches[0].IdempotencyKey == "" || repo.eventBatches[0].IdempotencyKey != repo.eventBatches[1].IdempotencyKey {
		t.Fatalf("event batch keys = %#v", repo.eventBatches)
	}
	if len(repo.eventBatches[0].Items) != 1 || repo.eventBatches[0].Items[0].PlatformEventID != "event-1" || repo.eventBatches[0].Items[0].CandidateID != "" {
		t.Fatalf("normalized event batch = %#v", repo.eventBatches[0])
	}
}

func TestCookieRouteHandsOffOnlyWithinAuthenticatedAccountScope(t *testing.T) {
	secret := randomHex(t, 20)
	var gotScope AccountScope
	var gotCookie []byte
	handoff := testHandoff{accept: func(_ context.Context, scope AccountScope, cookie []byte) error {
		gotScope = scope
		gotCookie = append([]byte(nil), cookie...)
		return nil
	}}
	requests := make(chan struct{}, 1)
	requests <- struct{}{}
	var cookieRequestStreams atomic.Int64
	server, repo, token := startBridge(t, Options{
		Origin: testOrigin, Repository: &fakeRepository{}, CookieHandoff: handoff,
		CookieRequests: func(context.Context, AccountScope) <-chan struct{} {
			cookieRequestStreams.Add(1)
			return requests
		}, PollInterval: time.Hour,
	})
	connection, reader := openRuntimeStream(t, server, token, "12345", 1)
	defer connection.Close()
	wake, err := readServerTextFrame(reader)
	if err != nil {
		t.Fatalf("cookie request wake failed (epoch=%d mid=%q streamSubscriptions=%d): %v", repo.currentEpoch, repo.currentMID, cookieRequestStreams.Load(), err)
	}
	var wakeMessage map[string]any
	if err := json.Unmarshal(wake, &wakeMessage); err != nil {
		t.Fatal(err)
	}
	requestID, ok := wakeMessage["request_id"].(string)
	if wakeMessage["type"] != "bilibili_cookie_sync_requested" || !ok || requestID == "" {
		t.Fatalf("cookie wake = %#v", wakeMessage)
	}
	body, err := json.Marshal(map[string]any{"cookie": secret, "source": "browser-extension", "validate_with_bilibili": true})
	if err != nil {
		t.Fatal(err)
	}
	availability := doCookieRequest(t, server.Client(), http.MethodGet, server.URL+"/api/bilibili/cookie", testOrigin, token, requestID, nil)
	availability.Body.Close()
	if availability.StatusCode != http.StatusNoContent {
		t.Fatalf("availability status = %d", availability.StatusCode)
	}
	response := doCookieRequest(t, server.Client(), http.MethodPost, server.URL+"/api/bilibili/cookie", testOrigin, token, requestID, body)
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", response.StatusCode)
	}
	responseBody, _ := io.ReadAll(response.Body)
	if strings.Contains(string(responseBody), secret) {
		t.Fatal("cookie value was copied into the response")
	}
	if !strings.Contains(string(responseBody), `"authenticated":true`) {
		t.Fatalf("legacy extension would reject response: %s", responseBody)
	}
	if gotScope.PrincipalID != "test-principal" || gotScope.SourceID != "bilibili" || gotScope.AccountID != "bilibili-12345" || gotScope.PlatformAccountID != "12345" || string(gotCookie) != secret {
		t.Fatalf("cookie handoff scope mismatch: %#v", gotScope)
	}
	replay := doCookieRequest(t, server.Client(), http.MethodPost, server.URL+"/api/bilibili/cookie", testOrigin, token, requestID, body)
	replay.Body.Close()
	if replay.StatusCode != http.StatusConflict {
		t.Fatalf("replayed approval status = %d", replay.StatusCode)
	}
}

type testHandoff struct {
	accept func(context.Context, AccountScope, []byte) error
}

func (h testHandoff) BilibiliCookieWindow(context.Context, AccountScope) string {
	if h.accept == nil {
		return ""
	}
	return "test-window"
}

func (h testHandoff) AcceptBilibiliCookie(ctx context.Context, scope AccountScope, _ string, cookie []byte) error {
	return h.accept(ctx, scope, cookie)
}

func TestCookieAvailabilityNeedsAnOpenImportWindow(t *testing.T) {
	server, _, token := startBridge(t, Options{CookieHandoff: testHandoff{}})
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		response := doRequest(t, server.Client(), method, server.URL+"/api/bilibili/cookie", testOrigin, token, nil)
		response.Body.Close()
		if response.StatusCode != http.StatusConflict {
			t.Errorf("%s status = %d, want 409", method, response.StatusCode)
		}
	}
}

func TestCookieApprovalIsRemovedWhenItsRuntimeStreamCloses(t *testing.T) {
	requests := make(chan struct{}, 1)
	requests <- struct{}{}
	server, _, token := startBridge(t, Options{
		CookieHandoff:  testHandoff{accept: func(context.Context, AccountScope, []byte) error { return nil }},
		CookieRequests: func(context.Context, AccountScope) <-chan struct{} { return requests },
	})
	connection, reader := openRuntimeStream(t, server, token, "12345", 1)
	wake, err := readServerTextFrame(reader)
	if err != nil {
		connection.Close()
		t.Fatal(err)
	}
	var message map[string]any
	if err := json.Unmarshal(wake, &message); err != nil {
		connection.Close()
		t.Fatal(err)
	}
	requestID, _ := message["request_id"].(string)
	if requestID == "" {
		connection.Close()
		t.Fatalf("cookie wake omitted request ID: %#v", message)
	}
	if err := connection.Close(); err != nil {
		t.Fatal(err)
	}
	// Closing the client socket schedules the server's EOF read. Observe the
	// resulting stream cleanup before asserting the approval was removed.
	deadline := time.Now().Add(time.Second)
	for {
		response := doCookieRequest(t, server.Client(), http.MethodGet, server.URL+"/api/bilibili/cookie", testOrigin, token, requestID, nil)
		response.Body.Close()
		if response.StatusCode == http.StatusConflict {
			break
		}
		if response.StatusCode != http.StatusNoContent || time.Now().After(deadline) {
			t.Fatalf("closed stream cookie approval status = %d", response.StatusCode)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestRuntimeStreamPerformsWebSocketUpgradeAndSendsTaskNotification(t *testing.T) {
	var milliseconds atomic.Int64
	milliseconds.Store(time.Now().UnixMilli())
	now := func() time.Time { return time.UnixMilli(milliseconds.Load()) }
	repo := &fakeRepository{streamEvents: []sourceapi.StreamEvent{{ID: 1, SourceID: "bilibili", AccountID: "bilibili-12345", EventType: "source.task.created"}}}
	server, _, token := startBridge(t, Options{Origin: testOrigin, Repository: repo, Now: now, PollInterval: 20 * time.Millisecond})
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	connection, err := net.Dial("tcp", parsed.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	if err := connection.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	key := base64.StdEncoding.EncodeToString(randomBytes(t, 16))
	_, _ = fmt.Fprintf(connection, "GET /api/runtime-stream?client=background&token=%s&mid=12345&epoch=1 HTTP/1.1\r\nHost: %s\r\nOrigin: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n", url.QueryEscape(token), parsed.Host, testOrigin, key)
	reader := bufio.NewReader(connection)
	status, err := reader.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(status, "101 Switching Protocols") {
		t.Fatalf("WebSocket handshake status = %q", status)
	}
	for {
		line, readErr := reader.ReadString('\n')
		if readErr != nil {
			t.Fatal(readErr)
		}
		if line == "\r\n" {
			break
		}
	}
	message, err := readServerTextFrame(reader)
	if err != nil {
		t.Fatalf("read WebSocket notification (stream polls %d): %v", repo.streamPolls, err)
	}
	var event map[string]any
	if err := json.Unmarshal(message, &event); err != nil {
		t.Fatal(err)
	}
	if event["type"] != "bili_task_available" {
		t.Fatalf("runtime event = %#v", event)
	}
	milliseconds.Add(time.Hour.Milliseconds() + 1000)
	var closeFrame [4]byte
	if _, err := io.ReadFull(reader, closeFrame[:]); err != nil {
		t.Fatal(err)
	}
	if closeFrame != [4]byte{0x88, 2, 0x11, 0x31} {
		t.Fatalf("expected close 4401 at expiry; got %x", closeFrame)
	}
}

func TestRuntimeStreamWaitsForRetryAtBeforeTaskWake(t *testing.T) {
	var milliseconds atomic.Int64
	milliseconds.Store(time.Now().UnixMilli())
	now := func() time.Time { return time.UnixMilli(milliseconds.Load()) }
	retryAt := milliseconds.Load() + 300
	data, _ := json.Marshal(map[string]any{"taskType": "search", "nextRetryAtMs": retryAt})
	repo := &fakeRepository{streamEvents: []sourceapi.StreamEvent{{ID: 1, SourceID: "bilibili", AccountID: "bilibili-12345", EventType: "source.task.retry_scheduled", Data: data}}}
	server, _, token := startBridge(t, Options{Origin: testOrigin, Repository: repo, Now: now, PollInterval: 20 * time.Millisecond})
	connection, reader := openRuntimeStream(t, server, token, "12345", 1)
	defer connection.Close()
	if err := connection.SetReadDeadline(time.Now().Add(120 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.ReadByte(); err == nil {
		t.Fatal("task wake was sent before nextRetryAtMs")
	}
	if err := connection.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	milliseconds.Store(retryAt + 1)
	message, err := readServerTextFrame(reader)
	if err != nil {
		t.Fatal(err)
	}
	var event map[string]any
	if err := json.Unmarshal(message, &event); err != nil || event["type"] != "bili_task_available" {
		t.Fatalf("retry wake = %#v, %v", event, err)
	}
}

func TestLoggedOutBrowserKeepsRuntimeStreamOpenButGetsNoBiliWakeOrCookieRequest(t *testing.T) {
	for _, mid := range []string{"0", "99999"} {
		t.Run("mid="+mid, func(t *testing.T) {
			var milliseconds atomic.Int64
			milliseconds.Store(time.Now().UnixMilli())
			now := func() time.Time { return time.UnixMilli(milliseconds.Load()) }
			requests := make(chan struct{}, 1)
			requests <- struct{}{}
			repo := &fakeRepository{streamEvents: []sourceapi.StreamEvent{{ID: 1, SourceID: "bilibili", AccountID: "bilibili-12345", EventType: "source.task.created"}}}
			server, _, token := startBridge(t, Options{
				Origin: testOrigin, Repository: repo, CookieHandoff: testHandoff{accept: func(context.Context, AccountScope, []byte) error { return nil }},
				CookieRequests: func(context.Context, AccountScope) <-chan struct{} { return requests },
				Now:            now, PollInterval: 20 * time.Millisecond,
			})
			connection, reader := openRuntimeStream(t, server, token, mid, 2)
			defer connection.Close()
			if err := connection.SetReadDeadline(time.Now().Add(150 * time.Millisecond)); err != nil {
				t.Fatal(err)
			}
			if _, err := reader.ReadByte(); err == nil {
				t.Fatal("mismatched browser received a Bili task or Cookie wake instead of an idle shared runtime stream")
			}
			if err := connection.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
				t.Fatal(err)
			}
			payload := []byte{0xca, 0xfe}
			mask := randomBytes(t, 4)
			frame := []byte{0x89, 0x80 | byte(len(payload)), mask[0], mask[1], mask[2], mask[3]}
			for index, value := range payload {
				frame = append(frame, value^mask[index%len(mask)])
			}
			if _, err := connection.Write(frame); err != nil {
				t.Fatal(err)
			}
			var pong [4]byte
			if _, err := io.ReadFull(reader, pong[:]); err != nil {
				t.Fatalf("shared runtime stream closed while Bilibili was logged out: %v", err)
			}
			if pong != [4]byte{0x8a, 2, payload[0], payload[1]} {
				t.Fatalf("runtime stream control response = %x", pong)
			}
		})
	}
}

func TestPopupRuntimeStreamWithoutBiliIdentityStillUpgradesWithoutBiliWake(t *testing.T) {
	requests := make(chan struct{}, 1)
	requests <- struct{}{}
	repo := &fakeRepository{streamEvents: []sourceapi.StreamEvent{{ID: 1, SourceID: "bilibili", AccountID: "bilibili-12345", EventType: "source.task.created"}}}
	server, _, token := startBridge(t, Options{
		Origin: testOrigin, Repository: repo, CookieHandoff: testHandoff{accept: func(context.Context, AccountScope, []byte) error { return nil }},
		CookieRequests: func(context.Context, AccountScope) <-chan struct{} { return requests }, PollInterval: 20 * time.Millisecond,
	})
	connection, reader := openRuntimeStreamUnscoped(t, server, token)
	defer connection.Close()
	if err := connection.SetReadDeadline(time.Now().Add(150 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.ReadByte(); err == nil {
		t.Fatal("popup runtime stream without Bili identity received a Bili wake")
	}
	if err := connection.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	payload := []byte{0xca, 0xfe}
	mask := randomBytes(t, 4)
	frame := []byte{0x89, 0x80 | byte(len(payload)), mask[0], mask[1], mask[2], mask[3]}
	for index, value := range payload {
		frame = append(frame, value^mask[index%len(mask)])
	}
	if _, err := connection.Write(frame); err != nil {
		t.Fatal(err)
	}
	var pong [4]byte
	if _, err := io.ReadFull(reader, pong[:]); err != nil || pong != [4]byte{0x8a, 2, payload[0], payload[1]} {
		t.Fatalf("popup runtime stream was not kept alive: pong=%x err=%v", pong, err)
	}
}

func TestRuntimeStreamRejectsPartialBilibiliIdentity(t *testing.T) {
	server, _, token := startBridge(t, Options{Origin: testOrigin, Repository: &fakeRepository{}})
	for _, identity := range []string{"mid=12345", "epoch=1"} {
		response := doRequest(t, server.Client(), http.MethodGet, server.URL+"/api/runtime-stream?client=background&"+identity, testOrigin, token, nil)
		response.Body.Close()
		if response.StatusCode != http.StatusBadRequest {
			t.Errorf("runtime stream with only %s returned %d, want 400", identity, response.StatusCode)
		}
	}
}

type taskClaim struct {
	principal string
	source    string
	account   string
	taskType  string
}

type fakeRepository struct {
	mu               sync.Mutex
	currentEpoch     int64
	currentMID       string
	lease            *sourceapi.TaskLease
	claims           []taskClaim
	candidateBatches []sourceapi.CandidateBatch
	eventBatches     []sourceapi.EventBatch
	outcomes         []sourceapi.TaskOutcome
	streamEvents     []sourceapi.StreamEvent
	streamPolls      int
}

func (f *fakeRepository) GetAccount(_ context.Context, principal, source, account string) (sourceapi.Account, error) {
	return sourceapi.Account{SourceID: source, AccountID: account, PlatformAccountID: "12345"}, nil
}

func (f *fakeRepository) ClaimExtensionTask(_ context.Context, principal, source, account, taskType string, _, _ int64) (*sourceapi.TaskLease, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.claims = append(f.claims, taskClaim{principal: principal, source: source, account: account, taskType: taskType})
	return f.lease, nil
}

func (f *fakeRepository) ClaimExtensionTaskForSession(_ context.Context, principal, source, account, taskType string, _, _ int64, _ int64) (*sourceapi.TaskLease, error) {
	return f.ClaimExtensionTask(context.Background(), principal, source, account, taskType, 0, 0)
}

func (f *fakeRepository) RenewTaskLease(_ context.Context, _, _, _, taskID string, _ sourceapi.TaskLeaseRenewalInput, nowMs int64) (sourceapi.TaskLeaseRenewal, error) {
	return sourceapi.TaskLeaseRenewal{TaskID: taskID, LeaseExpiresAtMs: nowMs + 60_000}, nil
}

func (f *fakeRepository) IngestCandidates(_ context.Context, _, _, _ string, batch sourceapi.CandidateBatch, _ int64) (sourceapi.BatchReceipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.candidateBatches = append(f.candidateBatches, batch)
	return sourceapi.BatchReceipt{AcceptedCount: len(batch.Items)}, nil
}

func (f *fakeRepository) IngestEvents(_ context.Context, _, _, _ string, batch sourceapi.EventBatch, _ int64) (sourceapi.BatchReceipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.eventBatches = append(f.eventBatches, batch)
	return sourceapi.BatchReceipt{AcceptedCount: len(batch.Items)}, nil
}

func (f *fakeRepository) IngestExtensionEventsForSession(ctx context.Context, principal, source, account string, sessionEpoch int64, batch sourceapi.EventBatch, nowMs int64) (sourceapi.BatchReceipt, error) {
	matches, currentEpoch, err := f.ObserveBilibiliSession(ctx, principal, source, account, "12345", sessionEpoch, nowMs)
	if err != nil {
		return sourceapi.BatchReceipt{}, err
	}
	if !matches || currentEpoch != sessionEpoch {
		return sourceapi.BatchReceipt{}, sourceapi.Error(http.StatusConflict, "stale_lease", "event batch does not match the current browser session")
	}
	return f.IngestEvents(ctx, principal, source, account, batch, nowMs)
}

func (f *fakeRepository) RecordExtensionTaskResult(_ context.Context, _, _, _, _ string, outcome sourceapi.TaskOutcome, _ int64) (sourceapi.TaskResultReceipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.outcomes = append(f.outcomes, outcome)
	return sourceapi.TaskResultReceipt{Status: outcome.Status}, nil
}

func (f *fakeRepository) RecordExtensionTaskResultForSession(_ context.Context, _, _, _, _ string, _ int64, outcome sourceapi.TaskOutcome, candidates sourceapi.CandidateBatch, _ int64) (sourceapi.TaskResultReceipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.outcomes = append(f.outcomes, outcome)
	if len(candidates.Items) > 0 {
		f.candidateBatches = append(f.candidateBatches, candidates)
	}
	return sourceapi.TaskResultReceipt{Status: outcome.Status, CandidateAcceptedCount: len(candidates.Items)}, nil
}

func (f *fakeRepository) IngestExtensionPartialCandidates(_ context.Context, _, _, _, _ string, _ int64, batch sourceapi.CandidateBatch, _ int64) (sourceapi.BatchReceipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.candidateBatches = append(f.candidateBatches, batch)
	return sourceapi.BatchReceipt{AcceptedCount: len(batch.Items)}, nil
}

func (f *fakeRepository) ObserveBilibiliSession(_ context.Context, _, _, _, mid string, epoch, _ int64) (bool, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if mid != "0" && mid != "12345" {
		return false, f.currentEpoch, nil
	}
	if epoch < f.currentEpoch || (epoch == f.currentEpoch && f.currentMID != "" && mid != f.currentMID) {
		return false, f.currentEpoch, nil
	}
	if epoch > f.currentEpoch {
		f.currentEpoch, f.currentMID = epoch, mid
	}
	return mid == "12345", f.currentEpoch, nil
}

func TestBrowserSessionEpochInvalidatesQueuedEventsAfterLogout(t *testing.T) {
	server, repo, token := startBridge(t, Options{Origin: testOrigin, Repository: &fakeRepository{}})
	logout := doSessionObservationRequest(t, server.Client(), server.URL+"/api/bilibili/session", testOrigin, token, "0", 2)
	logout.Body.Close()
	if logout.StatusCode != http.StatusNoContent {
		t.Fatalf("logout observation status = %d", logout.StatusCode)
	}
	body := []byte(`{"events":[{"event_id":"old-account-event","source_platform":"bilibili","type":"click","timestamp":1730000000123,"mid":"12345","url":"https://www.bilibili.com/video/BV1AbCdEfGhJ"}]}`)
	response := doRequest(t, server.Client(), http.MethodPost, server.URL+"/api/events", testOrigin, token, body)
	response.Body.Close()
	if response.StatusCode != http.StatusConflict || len(repo.eventBatches) != 0 {
		t.Fatalf("stale event status=%d batches=%d", response.StatusCode, len(repo.eventBatches))
	}
	relogin := doSessionObservationRequest(t, server.Client(), server.URL+"/api/bilibili/session", testOrigin, token, "12345", 3)
	relogin.Body.Close()
	if relogin.StatusCode != http.StatusNoContent {
		t.Fatalf("relogin observation status = %d", relogin.StatusCode)
	}
	response = doBiliRequest(t, server.Client(), http.MethodPost, server.URL+"/api/events", testOrigin, token, "12345", 3, body)
	response.Body.Close()
	if response.StatusCode != http.StatusOK || len(repo.eventBatches) != 1 {
		t.Fatalf("current event status=%d batches=%d", response.StatusCode, len(repo.eventBatches))
	}
	if strings.Contains(string(repo.eventBatches[0].Items[0].Metadata), "mid") {
		t.Fatalf("body-asserted MID leaked into event metadata: %s", repo.eventBatches[0].Items[0].Metadata)
	}
}

func TestSessionObservationRejectsMismatchedMIDWithoutPoisoningThePairedAccount(t *testing.T) {
	server, repo, token := startBridge(t, Options{Origin: testOrigin, Repository: &fakeRepository{}})
	wrongAccount := doSessionObservationRequest(t, server.Client(), server.URL+"/api/bilibili/session", testOrigin, token, "54321", 99)
	wrongAccount.Body.Close()
	if wrongAccount.StatusCode != http.StatusConflict {
		t.Fatalf("mismatched MID status = %d", wrongAccount.StatusCode)
	}
	if repo.currentEpoch != 0 || repo.currentMID != "" {
		t.Fatalf("mismatched MID changed the paired session: epoch=%d mid=%q", repo.currentEpoch, repo.currentMID)
	}

	pairedAccount := doSessionObservationRequest(t, server.Client(), server.URL+"/api/bilibili/session", testOrigin, token, "12345", 1)
	pairedAccount.Body.Close()
	if pairedAccount.StatusCode != http.StatusNoContent {
		t.Fatalf("paired account status after rejected MID = %d", pairedAccount.StatusCode)
	}
}

func TestMismatchedBiliRequestMIDDoesNotInvalidateThePairedSession(t *testing.T) {
	server, repo, token := startBridge(t, Options{Origin: testOrigin, Repository: &fakeRepository{}})
	registered := doSessionObservationRequest(t, server.Client(), server.URL+"/api/bilibili/session", testOrigin, token, "12345", 1)
	registered.Body.Close()
	if registered.StatusCode != http.StatusNoContent {
		t.Fatalf("initial session status = %d", registered.StatusCode)
	}

	body := []byte(`{"events":[{"event_id":"wrong-mid-event","source_platform":"bilibili","type":"click","timestamp":1730000000123,"url":"https://www.bilibili.com/video/BV1AbCdEfGhJ"}]}`)
	wrongMID := doBiliRequest(t, server.Client(), http.MethodPost, server.URL+"/api/events", testOrigin, token, "54321", 99, body)
	wrongMID.Body.Close()
	if wrongMID.StatusCode != http.StatusConflict {
		t.Fatalf("wrong MID event status = %d", wrongMID.StatusCode)
	}
	if repo.currentEpoch != 1 || repo.currentMID != "12345" {
		t.Fatalf("wrong MID request changed server session: epoch=%d mid=%q", repo.currentEpoch, repo.currentMID)
	}

	current := doBiliRequest(t, server.Client(), http.MethodPost, server.URL+"/api/events", testOrigin, token, "12345", 1, body)
	current.Body.Close()
	if current.StatusCode != http.StatusOK || len(repo.eventBatches) != 1 {
		t.Fatalf("current session event status=%d batches=%d", current.StatusCode, len(repo.eventBatches))
	}
}

func TestOversizedEventBatchReturns413(t *testing.T) {
	server, _, token := startBridge(t, Options{Origin: testOrigin, Repository: &fakeRepository{}})
	large := strings.Repeat("x", maximumLegacyBody)
	body := []byte(`{"events":[{"event_id":"large","source_platform":"bilibili","type":"click","timestamp":1,"title":"` + large + `"}]}`)
	response := doRequest(t, server.Client(), http.MethodPost, server.URL+"/api/events", testOrigin, token, body)
	defer response.Body.Close()
	if response.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized events status = %d", response.StatusCode)
	}
}

func (f *fakeRepository) ListStreamEvents(_ context.Context, _, _, _ string, afterID int64, _ int) ([]sourceapi.StreamEvent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.streamPolls++
	var result []sourceapi.StreamEvent
	for _, event := range f.streamEvents {
		if event.ID > afterID {
			result = append(result, event)
		}
	}
	return result, nil
}

func startBridge(t *testing.T, options Options) (*httptest.Server, *fakeRepository, string) {
	t.Helper()
	if options.Pairing == nil {
		pairing, token := newPairing(t, testOrigin, "bilibili", "bilibili-12345", options.Now)
		options.Pairing = pairing
		options.Origin = testOrigin
		if options.Repository == nil {
			options.Repository = &fakeRepository{}
		}
		mux := http.NewServeMux()
		pairing.Register(mux)
		if err := RegisterRoutes(mux, options); err != nil {
			t.Fatal(err)
		}
		server := httptest.NewServer(pairing.WithCORS(mux))
		t.Cleanup(server.Close)
		repo, _ := options.Repository.(*fakeRepository)
		return server, repo, token
	}
	panic("test helper expects a generated pairing")
}

func newPairing(t *testing.T, origin, source, account string, now func() time.Time) (*auth.Extension, string) {
	t.Helper()
	secret := randomHex(t, 32)
	keyID := randomHex(t, 6)
	digest := sha256.Sum256([]byte(secret))
	pairing, err := auth.NewExtension(auth.ExtensionConfig{
		Record: "test",
		Origin: origin, PrincipalID: "test-principal", SourceID: source, AccountID: account,
	}, randomHex(t, 32), now)
	if err == nil {
		t.Fatal("pairing unexpectedly accepted an invalid device record")
	}
	pairing, err = auth.NewExtension(auth.ExtensionConfig{
		Record: keyID + ":" + hex.EncodeToString(digest[:]),
		Origin: origin, PrincipalID: "test-principal", SourceID: source, AccountID: account,
	}, randomHex(t, 32), now)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	pairing.Register(mux)
	body := strings.NewReader(fmt.Sprintf(`{"key":"obc_ext_%s.%s"}`, keyID, secret))
	request := httptest.NewRequest(http.MethodPost, "/api/auth/extension-token", body)
	request.Header.Set("Origin", origin)
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("extension token exchange status = %d", response.Code)
	}
	var result struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if result.Token == "" {
		t.Fatal("extension token exchange returned no token")
	}
	return pairing, result.Token
}

func doRequest(t *testing.T, client *http.Client, method, target, origin, token string, body []byte) *http.Response {
	t.Helper()
	request, err := http.NewRequest(method, target, strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	if origin != "" {
		request.Header.Set("Origin", origin)
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if strings.Contains(target, "/api/sources/bili/") || strings.Contains(target, "/api/events") || strings.Contains(target, "/api/bilibili/cookie") {
		request.Header.Set("X-Bili-Account-MID", "12345")
		request.Header.Set("X-Bili-Session-Epoch", "1")
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func doCookieRequest(t *testing.T, client *http.Client, method, target, origin, token, requestID string, body []byte) *http.Response {
	t.Helper()
	request, err := http.NewRequest(method, target, strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Origin", origin)
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("X-Bili-Account-MID", "12345")
	request.Header.Set("X-Bili-Session-Epoch", "1")
	request.Header.Set("X-Bili-Cookie-Request-ID", requestID)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func doBiliRequest(t *testing.T, client *http.Client, method, target, origin, token, mid string, epoch int64, body []byte) *http.Response {
	t.Helper()
	request, err := http.NewRequest(method, target, strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Origin", origin)
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("X-Bili-Account-MID", mid)
	request.Header.Set("X-Bili-Session-Epoch", fmt.Sprint(epoch))
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func doSessionObservationRequest(t *testing.T, client *http.Client, target, origin, token, mid string, epoch int64) *http.Response {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, target, strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Origin", origin)
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("X-Bili-Account-MID", mid)
	request.Header.Set("X-Bili-Session-Epoch", fmt.Sprint(epoch))
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func openRuntimeStream(t *testing.T, server *httptest.Server, token, mid string, epoch int64) (net.Conn, *bufio.Reader) {
	t.Helper()
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	connection, err := net.Dial("tcp", parsed.Host)
	if err != nil {
		t.Fatal(err)
	}
	if err := connection.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	key := base64.StdEncoding.EncodeToString(randomBytes(t, 16))
	_, _ = fmt.Fprintf(connection, "GET /api/runtime-stream?client=background&token=%s&mid=%s&epoch=%d HTTP/1.1\r\nHost: %s\r\nOrigin: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n", url.QueryEscape(token), mid, epoch, parsed.Host, testOrigin, key)
	reader := bufio.NewReader(connection)
	status, err := reader.ReadString('\n')
	if err != nil || !strings.Contains(status, "101 Switching Protocols") {
		connection.Close()
		t.Fatalf("WebSocket handshake status = %q, err = %v", status, err)
	}
	for {
		line, readErr := reader.ReadString('\n')
		if readErr != nil {
			connection.Close()
			t.Fatal(readErr)
		}
		if line == "\r\n" {
			break
		}
	}
	return connection, reader
}

func openRuntimeStreamUnscoped(t *testing.T, server *httptest.Server, token string) (net.Conn, *bufio.Reader) {
	t.Helper()
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	connection, err := net.Dial("tcp", parsed.Host)
	if err != nil {
		t.Fatal(err)
	}
	if err := connection.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	key := base64.StdEncoding.EncodeToString(randomBytes(t, 16))
	_, _ = fmt.Fprintf(connection, "GET /api/runtime-stream?client=popup&token=%s HTTP/1.1\r\nHost: %s\r\nOrigin: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n", url.QueryEscape(token), parsed.Host, testOrigin, key)
	reader := bufio.NewReader(connection)
	status, err := reader.ReadString('\n')
	if err != nil || !strings.Contains(status, "101 Switching Protocols") {
		connection.Close()
		t.Fatalf("WebSocket handshake status = %q, err = %v", status, err)
	}
	for {
		line, readErr := reader.ReadString('\n')
		if readErr != nil {
			connection.Close()
			t.Fatal(readErr)
		}
		if line == "\r\n" {
			break
		}
	}
	return connection, reader
}

func randomBytes(t *testing.T, size int) []byte {
	t.Helper()
	result := make([]byte, size)
	if _, err := rand.Read(result); err != nil {
		t.Fatal(err)
	}
	return result
}

func randomHex(t *testing.T, size int) string {
	t.Helper()
	return hex.EncodeToString(randomBytes(t, size))
}

func readServerTextFrame(reader *bufio.Reader) ([]byte, error) {
	first, err := reader.ReadByte()
	if err != nil {
		return nil, err
	}
	second, err := reader.ReadByte()
	if err != nil {
		return nil, err
	}
	if first&0x0f != 1 || second&0x80 != 0 {
		return nil, fmt.Errorf("unexpected server WebSocket frame: opcode=%d masked=%t", first&0x0f, second&0x80 != 0)
	}
	length := int64(second & 0x7f)
	if length == 126 {
		var extended [2]byte
		if _, err := io.ReadFull(reader, extended[:]); err != nil {
			return nil, err
		}
		length = int64(extended[0])<<8 | int64(extended[1])
	} else if length == 127 {
		return nil, fmt.Errorf("unexpected oversized server frame")
	}
	if length > 1<<20 {
		return nil, fmt.Errorf("server frame exceeds test limit")
	}
	message := make([]byte, length)
	_, err = io.ReadFull(reader, message)
	return message, err
}
