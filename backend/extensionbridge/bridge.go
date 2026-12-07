// Package extensionbridge adapts the existing browser extension wires to the
// authenticated, account-bound Source API v1 repository.
package extensionbridge

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/CKopoer/BiliSail/backend/internal/auth"
	"github.com/CKopoer/BiliSail/backend/platform/bilibili"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

const (
	defaultExtensionLease = 5 * time.Minute
	maximumLegacyBody     = 1 << 20
	legacyEventLimit      = 100
)

var stableAttemptID = regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`)

// Options are explicit composition inputs. Pairing provides the existing
// extension-only authentication scope; Repository is the already-wired v1
// service port and CookieHandoff is the BiliSail-owned credential boundary.
type Options struct {
	Pairing       *auth.Extension
	Repository    Repository
	CookieHandoff CredentialHandoff
	// CookieRequests emits one wake-up per user-approved, account-bound import.
	// The acceptance window is checked again by CookieHandoff on POST.
	CookieRequests func(context.Context, AccountScope) <-chan struct{}
	Origin         string
	// Context is cancelled by the service when it stops accepting work.
	Context       context.Context
	Now           func() time.Time
	LeaseDuration time.Duration
	PollInterval  time.Duration
}

// Repository is the narrow Source API v1 surface used by the legacy browser
// bridge; the composition root can pass its existing v1 implementation.
type Repository interface {
	GetAccount(ctx context.Context, principalID, sourceID, accountID string) (sourceapi.Account, error)
	ClaimExtensionTask(ctx context.Context, principalID, sourceID, accountID, taskType string, leaseDurationMs, nowMs int64) (*sourceapi.TaskLease, error)
	ClaimExtensionTaskForSession(ctx context.Context, principalID, sourceID, accountID, taskType string, leaseDurationMs, sessionEpoch, nowMs int64) (*sourceapi.TaskLease, error)
	RenewTaskLease(ctx context.Context, principalID, sourceID, accountID, taskID string, input sourceapi.TaskLeaseRenewalInput, nowMs int64) (sourceapi.TaskLeaseRenewal, error)
	IngestCandidates(ctx context.Context, principalID, sourceID, accountID string, batch sourceapi.CandidateBatch, nowMs int64) (sourceapi.BatchReceipt, error)
	IngestEvents(ctx context.Context, principalID, sourceID, accountID string, batch sourceapi.EventBatch, nowMs int64) (sourceapi.BatchReceipt, error)
	IngestExtensionEventsForSession(ctx context.Context, principalID, sourceID, accountID string, sessionEpoch int64, batch sourceapi.EventBatch, nowMs int64) (sourceapi.BatchReceipt, error)
	RecordExtensionTaskResult(ctx context.Context, principalID, sourceID, accountID, attemptID string, outcome sourceapi.TaskOutcome, nowMs int64) (sourceapi.TaskResultReceipt, error)
	RecordExtensionTaskResultForSession(ctx context.Context, principalID, sourceID, accountID, attemptID string, sessionEpoch int64, outcome sourceapi.TaskOutcome, candidates sourceapi.CandidateBatch, nowMs int64) (sourceapi.TaskResultReceipt, error)
	IngestExtensionPartialCandidates(ctx context.Context, principalID, sourceID, accountID, attemptID string, sessionEpoch int64, batch sourceapi.CandidateBatch, nowMs int64) (sourceapi.BatchReceipt, error)
	ObserveBilibiliSession(ctx context.Context, principalID, sourceID, accountID, mid string, sessionEpoch, nowMs int64) (bool, int64, error)
	ListStreamEvents(ctx context.Context, principalID, sourceID, accountID string, afterID int64, limit int) ([]sourceapi.StreamEvent, error)
}

// AccountScope is the authenticated scope established by the paired extension
// session and the stable Bilibili account mapping in Source API v1.
type AccountScope struct {
	PrincipalID       string
	SourceID          string
	AccountID         string
	PlatformAccountID string
}

// CredentialHandoff accepts transient bytes only during an explicit local
// BiliSail import. A nil error means BiliSail has validated the Cookie against
// Bilibili, matched the bound MID and committed it in its existing secure
// storage. The caller must not skip validation based on the legacy flag.
type CredentialHandoff interface {
	BilibiliCookieWindow(ctx context.Context, scope AccountScope) string
	AcceptBilibiliCookie(ctx context.Context, scope AccountScope, window string, cookie []byte) error
}

type bridge struct {
	options         Options
	mu              sync.Mutex
	active          map[string]claimedAttempt
	cookieApprovals map[string]cookieApproval
	importSession   struct {
		window string
		mid    string
		epoch  int64
	}
}

type claimedAttempt struct {
	scope        AccountScope
	taskID       string
	query        string
	lane         string
	expiresAtMs  int64
	sessionEpoch int64
}

type cookieApproval struct {
	sessionKey string
	host       string
	scheme     string
	scope      AccountScope
	window     string
	mid        string
	epoch      int64
	expiresAt  time.Time
	stream     context.Context
}

// RegisterRoutes mounts the legacy HTTP and WebSocket routes onto the same mux
// as Pairing.Register. The caller retains ownership of service composition.
func RegisterRoutes(mux *http.ServeMux, options Options) error {
	if mux == nil || options.Pairing == nil || options.Repository == nil || options.Origin == "" {
		return errors.New("extension bridge requires a mux, pairing, repository and explicit extension origin")
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	if options.Context == nil {
		options.Context = context.Background()
	}
	if options.LeaseDuration == 0 {
		options.LeaseDuration = defaultExtensionLease
	}
	if options.LeaseDuration < time.Second || options.LeaseDuration > 5*time.Minute {
		return errors.New("extension lease duration must be between 1 and 300 seconds")
	}
	if options.PollInterval <= 0 {
		options.PollInterval = 500 * time.Millisecond
	}
	handler := &bridge{options: options, active: make(map[string]claimedAttempt), cookieApprovals: make(map[string]cookieApproval)}
	mux.Handle("GET /api/sources/bili/next-task", handler.authorized(handler.nextTask))
	mux.Handle("POST /api/sources/bili/task-result", handler.authorized(handler.taskResult))
	mux.Handle("POST /api/events", handler.authorized(handler.events))
	mux.Handle("POST /api/bilibili/cookie", handler.authorized(handler.cookie))
	mux.Handle("GET /api/bilibili/cookie", handler.authorized(handler.cookieAvailability))
	mux.Handle("POST /api/bilibili/session", handler.authorizedSession(handler.observeSession))
	mux.Handle("GET /api/runtime-stream", http.HandlerFunc(handler.runtimeStream))
	for _, path := range []string{
		"/api/sources/bili/next-task", "/api/sources/bili/task-result",
		"/api/events", "/api/bilibili/cookie", "/api/bilibili/session", "/api/runtime-stream",
	} {
		mux.Handle("OPTIONS "+path, http.HandlerFunc(handler.preflight))
	}
	return nil
}

func (b *bridge) originAllowed(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Origin") != b.options.Origin {
		writeLegacyError(w, http.StatusForbidden, "origin_denied")
		return false
	}
	w.Header().Add("Vary", "Origin")
	w.Header().Set("Access-Control-Allow-Origin", b.options.Origin)
	return true
}

func (b *bridge) preflight(w http.ResponseWriter, r *http.Request) {
	if !b.originAllowed(w, r) {
		return
	}
	w.Header().Set("Access-Control-Allow-Methods", allowedMethods(r.URL.Path))
	w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-Bili-Account-MID, X-Bili-Session-Epoch, X-Bili-Cookie-Request-ID")
	w.Header().Set("Access-Control-Max-Age", "600")
	w.WriteHeader(http.StatusNoContent)
}

func allowedMethods(path string) string {
	if path == "/api/sources/bili/next-task" || path == "/api/runtime-stream" {
		return "GET, OPTIONS"
	}
	if path == "/api/bilibili/cookie" {
		return "GET, POST, OPTIONS"
	}
	return "POST, OPTIONS"
}

func (b *bridge) authorized(next func(http.ResponseWriter, *http.Request, AccountScope)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Some extension fetches omit Origin on GET. The signed bearer still
		// binds the request to the configured device, source and account.
		originlessGET := r.Method == http.MethodGet && r.Header.Get("Origin") == ""
		if !originlessGET && !b.originAllowed(w, r) {
			return
		}
		session, err := b.options.Pairing.AuthorizeHTTP(r)
		if err != nil {
			writeLegacyError(w, http.StatusUnauthorized, "extension_unauthenticated")
			return
		}
		if session.CookieImportOnly && r.URL.Path != "/api/bilibili/cookie" {
			writeLegacyError(w, http.StatusForbidden, "cookie_import_only")
			return
		}
		scope, err := b.scopeFor(r.Context(), session)
		if err != nil {
			writeBridgeError(w, err)
			return
		}
		mid, epoch, err := sessionHeaders(r)
		if err != nil {
			writeLegacyError(w, http.StatusBadRequest, "invalid_bilibili_session")
			return
		}
		if mid != "0" && mid != scope.PlatformAccountID {
			writeLegacyError(w, http.StatusConflict, "bilibili_account_mismatch")
			return
		}
		matches, currentEpoch, err := b.observeBrowserSession(r.Context(), session, scope, mid, epoch)
		if err != nil {
			writeBridgeError(w, err)
			return
		}
		if epoch != currentEpoch {
			writeLegacyError(w, http.StatusConflict, "stale_bilibili_session")
			return
		}
		if !matches {
			writeLegacyError(w, http.StatusConflict, "bilibili_account_mismatch")
			return
		}
		next(w, r, scope)
	})
}

func (b *bridge) authorizedSession(next func(http.ResponseWriter, *http.Request, auth.ExtensionSession, AccountScope, string, int64)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		originlessGET := r.Method == http.MethodGet && r.Header.Get("Origin") == ""
		if !originlessGET && !b.originAllowed(w, r) {
			return
		}
		session, err := b.options.Pairing.AuthorizeHTTP(r)
		if err != nil {
			writeLegacyError(w, http.StatusUnauthorized, "extension_unauthenticated")
			return
		}
		scope, err := b.scopeFor(r.Context(), session)
		if err != nil {
			writeBridgeError(w, err)
			return
		}
		mid, epoch, err := sessionHeaders(r)
		if err != nil {
			writeLegacyError(w, http.StatusBadRequest, "invalid_bilibili_session")
			return
		}
		next(w, r, session, scope, mid, epoch)
	})
}

func (b *bridge) observeSession(w http.ResponseWriter, r *http.Request, session auth.ExtensionSession, scope AccountScope, mid string, epoch int64) {
	if mid != "0" && mid != scope.PlatformAccountID {
		writeLegacyError(w, http.StatusConflict, "bilibili_account_mismatch")
		return
	}
	matches, currentEpoch, err := b.observeBrowserSession(r.Context(), session, scope, mid, epoch)
	if err != nil {
		writeBridgeError(w, err)
		return
	}
	if epoch != currentEpoch {
		writeLegacyError(w, http.StatusConflict, "stale_bilibili_session")
		return
	}
	if mid != "0" && !matches {
		writeLegacyError(w, http.StatusConflict, "bilibili_account_mismatch")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

func sessionHeaders(r *http.Request) (string, int64, error) {
	mid := strings.TrimSpace(r.Header.Get("X-Bili-Account-MID"))
	epochText := strings.TrimSpace(r.Header.Get("X-Bili-Session-Epoch"))
	epoch, err := strconv.ParseInt(epochText, 10, 64)
	if mid == "" || epochText == "" || err != nil || epoch <= 0 || strconv.FormatInt(epoch, 10) != epochText {
		return "", 0, errors.New("invalid Bilibili session headers")
	}
	return mid, epoch, nil
}

func querySession(r *http.Request) (string, int64, error) {
	mid, epoch, present, err := queryOptionalSession(r)
	if err != nil || !present {
		return "", 0, errors.New("invalid Bilibili stream session")
	}
	return mid, epoch, nil
}

func queryOptionalSession(r *http.Request) (string, int64, bool, error) {
	query := r.URL.Query()
	mids, hasMID := query["mid"]
	epochs, hasEpoch := query["epoch"]
	if !hasMID && !hasEpoch {
		return "", 0, false, nil
	}
	if !hasMID || !hasEpoch || len(mids) != 1 || len(epochs) != 1 {
		return "", 0, false, errors.New("Bilibili stream identity requires both mid and epoch")
	}
	mid := strings.TrimSpace(mids[0])
	epochText := strings.TrimSpace(epochs[0])
	epoch, err := strconv.ParseInt(epochText, 10, 64)
	if mid == "" || epochText == "" || err != nil || epoch <= 0 || strconv.FormatInt(epoch, 10) != epochText {
		return "", 0, false, errors.New("invalid Bilibili stream session")
	}
	return mid, epoch, true, nil
}

func (b *bridge) scopeFor(ctx context.Context, session auth.ExtensionSession) (AccountScope, error) {
	principalID, sourceID, accountID := session.PrincipalID, session.SourceID, session.AccountID
	if sourceID != bilibili.SourceID || principalID == "" || accountID == "" {
		return AccountScope{}, sourceapi.Error(http.StatusForbidden, "account_scope_denied", "extension session is not bound to a Bilibili account")
	}
	if session.CookieImportOnly {
		alias, mid, err := bilibili.StableAccountAlias(strings.TrimPrefix(accountID, "bilibili-"))
		if err != nil || alias != accountID || b.options.CookieHandoff == nil {
			return AccountScope{}, sourceapi.Error(http.StatusForbidden, "account_scope_denied", "invalid browser login account binding")
		}
		scope := AccountScope{PrincipalID: principalID, SourceID: sourceID, AccountID: accountID, PlatformAccountID: mid}
		if b.options.CookieHandoff.BilibiliCookieWindow(ctx, scope) == "" {
			return AccountScope{}, sourceapi.Error(http.StatusForbidden, "credential_handoff_not_requested", "browser login was not requested")
		}
		return scope, nil
	}
	account, err := b.options.Repository.GetAccount(ctx, principalID, sourceID, accountID)
	if err != nil {
		return AccountScope{}, err
	}
	alias, mid, err := bilibili.StableAccountAlias(account.PlatformAccountID)
	if err != nil || alias != accountID || mid != account.PlatformAccountID || account.SourceID != sourceID || account.AccountID != accountID {
		return AccountScope{}, sourceapi.Error(http.StatusConflict, "account_mapping_conflict", "Bilibili account mapping is missing its platform identity")
	}
	return AccountScope{PrincipalID: principalID, SourceID: sourceID, AccountID: accountID, PlatformAccountID: account.PlatformAccountID}, nil
}

func (b *bridge) observeBrowserSession(ctx context.Context, session auth.ExtensionSession, scope AccountScope, mid string, epoch int64) (bool, int64, error) {
	if !session.CookieImportOnly {
		return b.options.Repository.ObserveBilibiliSession(ctx, scope.PrincipalID, scope.SourceID, scope.AccountID, mid, epoch, b.nowMs())
	}
	window := b.options.CookieHandoff.BilibiliCookieWindow(ctx, scope)
	if window == "" {
		return false, 0, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.importSession.window != window || epoch > b.importSession.epoch {
		b.importSession.window = window
		b.importSession.epoch = epoch
		b.importSession.mid = mid
	}
	return b.importSession.mid == mid && mid == scope.PlatformAccountID, b.importSession.epoch, nil
}

func (b *bridge) nextTask(w http.ResponseWriter, r *http.Request, scope AccountScope) {
	leaseMs := b.options.LeaseDuration.Milliseconds()
	_, sessionEpoch, err := sessionHeaders(r)
	if err != nil {
		writeLegacyError(w, http.StatusBadRequest, "invalid_bilibili_session")
		return
	}
	lease, err := b.options.Repository.ClaimExtensionTaskForSession(r.Context(), scope.PrincipalID, scope.SourceID, scope.AccountID, bilibili.SearchTaskType, leaseMs, sessionEpoch, b.nowMs())
	if err != nil {
		writeBridgeError(w, err)
		return
	}
	if lease == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(lease.Task.Payload, &payload); err != nil {
		writeLegacyError(w, http.StatusInternalServerError, "invalid_task_payload")
		return
	}
	query := firstTaskString(payload, "query", "keyword")
	if query == "" {
		writeLegacyError(w, http.StatusInternalServerError, "invalid_task_payload")
		return
	}
	if !stableAttemptID.MatchString(lease.AttemptID) {
		writeLegacyError(w, http.StatusInternalServerError, "invalid_task_attempt")
		return
	}
	result := map[string]any{"id": lease.AttemptID, "type": bilibili.SearchTaskType, "query": query}
	for _, key := range []string{"limit", "page", "page_size", "pubtime_begin", "pubtime_end"} {
		if value, ok := taskPositiveInteger(payload, key); ok {
			result[key] = value
		}
	}
	if value := firstTaskString(payload, "order"); value == "totalrank" || value == "pubdate" {
		result["order"] = value
	}
	if firstTaskString(payload, "discovery_lane") == "recent" {
		result["discovery_lane"] = "recent"
	}
	if id, ok := taskPositiveInteger(payload, "source_keyword_id"); ok {
		result["source_keyword_id"] = id
	}
	b.mu.Lock()
	for id, active := range b.active {
		if active.expiresAtMs <= b.nowMs() {
			delete(b.active, id)
		}
	}
	b.active[lease.AttemptID] = claimedAttempt{
		scope: scope, taskID: lease.Task.TaskID, query: query,
		lane: firstTaskString(payload, "discovery_lane"), expiresAtMs: lease.LeaseExpiresAtMs,
		sessionEpoch: sessionEpoch,
	}
	b.mu.Unlock()
	writeLegacyJSON(w, http.StatusOK, result)
}

type legacyTaskResult struct {
	TaskID string            `json:"task_id"`
	Status string            `json:"status"`
	Videos []json.RawMessage `json:"videos"`
	Error  string            `json:"error"`
}

func (b *bridge) taskResult(w http.ResponseWriter, r *http.Request, scope AccountScope) {
	var input legacyTaskResult
	if err := decodeBody(w, r, &input); err != nil {
		writeLegacyDecodeError(w, err, "invalid_result")
		return
	}
	if len(input.Videos) > legacyEventLimit {
		writeLegacyError(w, http.StatusRequestEntityTooLarge, "payload_too_large")
		return
	}
	if !stableAttemptID.MatchString(input.TaskID) {
		writeLegacyError(w, http.StatusBadRequest, "invalid_task_id")
		return
	}
	if input.Status != "ok" && input.Status != "empty" && input.Status != "partial" && input.Status != "failed" {
		writeLegacyError(w, http.StatusBadRequest, "invalid_task_status")
		return
	}
	items := make([]sourceapi.CandidateInput, 0, len(input.Videos))
	if input.Status != "failed" {
		for _, video := range input.Videos {
			candidate, err := bilibili.NormalizeCandidate(video)
			if err != nil {
				continue
			}
			items = append(items, candidate)
		}
	}
	if input.Status == "ok" && len(items) == 0 {
		writeLegacyError(w, http.StatusUnprocessableEntity, "invalid_candidates")
		return
	}
	_, sessionEpoch, err := sessionHeaders(r)
	if err != nil {
		writeLegacyError(w, http.StatusBadRequest, "invalid_bilibili_session")
		return
	}
	nowMs := b.nowMs()
	enqueued := 0
	if input.Status == "partial" {
		b.mu.Lock()
		active, found := b.active[input.TaskID]
		b.mu.Unlock()
		if !found || active.scope != scope || active.sessionEpoch != sessionEpoch {
			writeLegacyError(w, http.StatusConflict, "stale_lease")
			return
		}
		batch := sourceapi.CandidateBatch{IdempotencyKey: bilibili.CandidateBatchIdempotencyKey(input.TaskID, items), Items: items}
		receipt, err := b.options.Repository.IngestExtensionPartialCandidates(r.Context(), scope.PrincipalID, scope.SourceID, scope.AccountID, input.TaskID, sessionEpoch, batch, nowMs)
		if err != nil {
			writeBridgeError(w, err)
			return
		}
		enqueued = receipt.AcceptedCount
	} else {
		// The repository validates the attempt and commits its terminal receipt
		// and candidate upserts in one transaction.
		outcome := sourceapi.TaskOutcome{ResultID: "legacy-terminal", Status: sourceapi.TaskSucceeded}
		if input.Status == "failed" {
			outcome.Status = sourceapi.TaskFailed
			outcome.Error = &sourceapi.TaskError{Code: "extension_search_failed", Message: "Bilibili extension search failed", Retryable: true}
		}
		outcome.Payload, _ = json.Marshal(map[string]any{
			"legacyStatus": input.Status, "candidateCount": len(items),
			"candidateBatchId": bilibili.CandidateBatchIdempotencyKey(input.TaskID, items),
		})
		batch := sourceapi.CandidateBatch{IdempotencyKey: bilibili.CandidateBatchIdempotencyKey(input.TaskID, items), Items: items}
		receipt, err := b.options.Repository.RecordExtensionTaskResultForSession(r.Context(), scope.PrincipalID, scope.SourceID, scope.AccountID, input.TaskID, sessionEpoch, outcome, batch, nowMs)
		if err != nil {
			writeBridgeError(w, err)
			return
		}
		enqueued = receipt.CandidateAcceptedCount
		b.mu.Lock()
		delete(b.active, input.TaskID)
		b.mu.Unlock()
	}
	writeLegacyJSON(w, http.StatusOK, map[string]any{"ok": true, "enqueued": enqueued})
}

type legacyEventsRequest struct {
	Events []json.RawMessage `json:"events"`
}

func (b *bridge) events(w http.ResponseWriter, r *http.Request, scope AccountScope) {
	var input legacyEventsRequest
	if err := decodeBody(w, r, &input); err != nil {
		writeLegacyDecodeError(w, err, "invalid_events")
		return
	}
	if len(input.Events) > legacyEventLimit {
		writeLegacyError(w, http.StatusRequestEntityTooLarge, "payload_too_large")
		return
	}
	accepted := make([]sourceapi.EventInput, 0, len(input.Events))
	rejected := make([]map[string]any, 0)
	_, sessionEpoch, err := sessionHeaders(r)
	if err != nil {
		writeLegacyError(w, http.StatusBadRequest, "invalid_bilibili_session")
		return
	}
	for index, raw := range input.Events {
		event, err := bilibili.NormalizeEvent(raw)
		if err != nil {
			rejected = append(rejected, map[string]any{"index": index, "type": legacyEventType(raw), "reason": eventRejectionReason(err)})
			continue
		}
		b.addBackendTaskAttribution(&event, raw, scope, sessionEpoch)
		accepted = append(accepted, event)
	}
	if len(accepted) == 0 {
		writeLegacyJSON(w, http.StatusOK, map[string]any{"accepted": 0, "rejected": rejected})
		return
	}
	batch := sourceapi.EventBatch{IdempotencyKey: bilibili.EventBatchIdempotencyKey(accepted), Items: accepted}
	receipt, err := b.options.Repository.IngestExtensionEventsForSession(r.Context(), scope.PrincipalID, scope.SourceID, scope.AccountID, sessionEpoch, batch, b.nowMs())
	if err != nil {
		writeBridgeError(w, err)
		return
	}
	writeLegacyJSON(w, http.StatusOK, map[string]any{"accepted": receipt.AcceptedCount, "rejected": rejected})
}

func (b *bridge) cookie(w http.ResponseWriter, r *http.Request, scope AccountScope) {
	approval := b.cookieWindow(w, r, scope, true)
	if approval == nil {
		return
	}
	var input struct {
		Cookie string `json:"cookie"`
	}
	if err := decodeBody(w, r, &input); err != nil || len(input.Cookie) == 0 || len(input.Cookie) > 16*1024 {
		writeLegacyError(w, http.StatusBadRequest, "invalid_cookie")
		return
	}
	cookie := []byte(input.Cookie)
	input.Cookie = ""
	defer clear(cookie)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stop := context.AfterFunc(approval.stream, cancel)
	defer stop()
	if err := b.options.CookieHandoff.AcceptBilibiliCookie(ctx, scope, approval.window, cookie); err != nil {
		writeLegacyJSON(w, http.StatusOK, map[string]any{
			"ok": false, "authenticated": false, "error_code": "cookie_invalid",
		})
		return
	}
	writeLegacyJSON(w, http.StatusOK, map[string]any{"ok": true, "authenticated": true})
}

func (b *bridge) cookieAvailability(w http.ResponseWriter, r *http.Request, scope AccountScope) {
	if b.cookieWindow(w, r, scope, false) != nil {
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNoContent)
	}
}

func (b *bridge) cookieWindow(w http.ResponseWriter, r *http.Request, scope AccountScope, consume bool) *cookieApproval {
	remote, _, err := net.SplitHostPort(r.RemoteAddr)
	ip := net.ParseIP(remote)
	if err != nil || ip == nil || !ip.IsLoopback() {
		writeLegacyError(w, http.StatusForbidden, "local_handoff_required")
		return nil
	}
	if b.options.CookieHandoff == nil {
		writeLegacyError(w, http.StatusServiceUnavailable, "credential_handoff_unavailable")
		return nil
	}
	mid, epoch, err := sessionHeaders(r)
	if err != nil {
		writeLegacyError(w, http.StatusBadRequest, "invalid_bilibili_session")
		return nil
	}
	requestID := strings.TrimSpace(r.Header.Get("X-Bili-Cookie-Request-ID"))
	window := b.options.CookieHandoff.BilibiliCookieWindow(r.Context(), scope)
	if window != "" && requestID != "" {
		if approval := b.cookieApprovalForRequest(r, requestID, scope, window, mid, epoch, consume); approval != nil {
			return approval
		}
	}
	writeLegacyError(w, http.StatusConflict, "credential_handoff_not_requested")
	return nil
}

func (b *bridge) cookieApprovalForRequest(r *http.Request, requestID string, scope AccountScope, window, mid string, epoch int64, consume bool) *cookieApproval {
	b.mu.Lock()
	defer b.mu.Unlock()
	approval, ok := b.cookieApprovals[requestID]
	if !ok {
		return nil
	}
	if !b.options.Now().Before(approval.expiresAt) || approval.stream.Err() != nil || approval.scope != scope || approval.window != window || approval.mid != mid || approval.epoch != epoch ||
		approval.host != r.Host || approval.scheme != requestScheme(r) || approval.sessionKey != extensionSessionKey(r) {
		delete(b.cookieApprovals, requestID)
		return nil
	}
	if consume {
		delete(b.cookieApprovals, requestID)
	}
	return &approval
}

func extensionSessionKey(r *http.Request) string {
	token := ""
	if scheme, value, ok := strings.Cut(r.Header.Get("Authorization"), " "); ok && strings.EqualFold(scheme, "Bearer") {
		token = strings.TrimSpace(value)
	}
	if token == "" {
		token = r.URL.Query().Get("token")
	}
	digest := sha256.Sum256([]byte(token))
	return fmt.Sprintf("%x", digest[:])
}

func requestScheme(r *http.Request) string {
	if r.TLS != nil || strings.EqualFold(r.URL.Scheme, "https") {
		return "https"
	}
	return "http"
}

func newCookieRequestID() (string, error) {
	value := make([]byte, 24)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", value), nil
}

func (b *bridge) addBackendTaskAttribution(event *sourceapi.EventInput, raw json.RawMessage, scope AccountScope, sessionEpoch int64) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return
	}
	metadata := taskObjectField(fields, "metadata")
	attemptID := firstTaskString(fields, "task_id", "taskId", "attempt_id", "attemptId")
	if attemptID == "" {
		attemptID = firstTaskString(metadata, "task_id", "taskId", "attempt_id", "attemptId")
	}
	if !stableAttemptID.MatchString(attemptID) {
		return
	}
	b.mu.Lock()
	active, found := b.active[attemptID]
	b.mu.Unlock()
	if !found || active.scope != scope || active.sessionEpoch != sessionEpoch || !b.options.Now().Before(time.UnixMilli(active.expiresAtMs)) {
		return
	}
	var normalized map[string]any
	if json.Unmarshal(event.Metadata, &normalized) != nil {
		return
	}
	normalized["searchQuery"] = active.query
	if active.lane != "" {
		normalized["discoveryLane"] = active.lane
	}
	encoded, err := json.Marshal(normalized)
	if err == nil {
		event.Metadata = encoded
	}
}

func (b *bridge) runtimeStream(w http.ResponseWriter, r *http.Request) {
	if !b.originAllowed(w, r) {
		return
	}
	session, err := b.options.Pairing.AuthorizeWebSocket(r)
	if err != nil {
		writeLegacyError(w, http.StatusUnauthorized, "extension_unauthenticated")
		return
	}
	scope, err := b.scopeFor(r.Context(), session)
	if err != nil {
		writeBridgeError(w, err)
		return
	}
	query := r.URL.Query()
	midValues, hasMID := query["mid"]
	epochValues, hasEpoch := query["epoch"]
	if hasMID != hasEpoch || (hasMID && (len(midValues) != 1 || len(epochValues) != 1)) {
		writeLegacyError(w, http.StatusBadRequest, "invalid_bilibili_session")
		return
	}
	hasBilibiliSession := hasMID
	var mid string
	var sessionEpoch int64
	var matches bool
	if hasBilibiliSession {
		mid, sessionEpoch, err = querySession(r)
		if err != nil {
			writeLegacyError(w, http.StatusBadRequest, "invalid_bilibili_session")
			return
		}
		if mid == "0" {
			_, currentEpoch, observeErr := b.observeBrowserSession(r.Context(), session, scope, mid, sessionEpoch)
			if observeErr != nil {
				writeBridgeError(w, observeErr)
				return
			}
			if currentEpoch != sessionEpoch {
				writeLegacyError(w, http.StatusConflict, "stale_bilibili_session")
				return
			}
		} else if mid == scope.PlatformAccountID {
			var currentEpoch int64
			matches, currentEpoch, err = b.observeBrowserSession(r.Context(), session, scope, mid, sessionEpoch)
			if err != nil {
				writeBridgeError(w, err)
				return
			}
			if currentEpoch != sessionEpoch {
				writeLegacyError(w, http.StatusConflict, "stale_bilibili_session")
				return
			}
		} else {
			_, canonicalMID, midErr := bilibili.StableAccountAlias(mid)
			if midErr != nil || canonicalMID != mid {
				writeLegacyError(w, http.StatusBadRequest, "invalid_bilibili_mid")
				return
			}
		}
	}
	activeBilibiliSession := hasBilibiliSession && matches && mid == scope.PlatformAccountID
	if r.Header.Get("Upgrade") == "" || !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") || !headerHasToken(r.Header, "Connection", "upgrade") || r.Header.Get("Sec-WebSocket-Version") != "13" {
		writeLegacyError(w, http.StatusBadRequest, "websocket_upgrade_required")
		return
	}
	key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	decoded, err := base64.StdEncoding.DecodeString(key)
	if err != nil || len(decoded) != 16 {
		writeLegacyError(w, http.StatusBadRequest, "invalid_websocket_key")
		return
	}
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		writeLegacyError(w, http.StatusInternalServerError, "websocket_unavailable")
		return
	}
	connection, buffer, err := hijacker.Hijack()
	if err != nil {
		return
	}
	defer connection.Close()
	var issuedCookieApprovalID string
	defer func() {
		b.mu.Lock()
		delete(b.cookieApprovals, issuedCookieApprovalID)
		b.mu.Unlock()
	}()
	streamContext, cancelStream := context.WithCancel(b.options.Context)
	defer cancelStream()
	stopClosing := context.AfterFunc(streamContext, func() { _ = connection.Close() })
	defer stopClosing()
	_ = connection.SetDeadline(time.Time{})
	_ = connection.SetWriteDeadline(time.Now().Add(5 * time.Second))
	accept := websocketAccept(key)
	if _, err := fmt.Fprintf(buffer, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", accept); err != nil {
		return
	}
	if err := buffer.Flush(); err != nil {
		return
	}
	clientFrames := make(chan struct {
		opcode  byte
		payload []byte
	})
	go func() {
		defer close(clientFrames)
		for {
			opcode, payload, err := readClientFrame(buffer.Reader)
			if err != nil {
				return
			}
			if opcode != 8 && opcode != 9 {
				continue
			}
			select {
			case clientFrames <- struct {
				opcode  byte
				payload []byte
			}{opcode, payload}:
			case <-streamContext.Done():
				return
			}
			if opcode == 8 {
				return
			}
		}
	}()
	ticker := time.NewTicker(b.options.PollInterval)
	defer ticker.Stop()
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	var cookieRequests <-chan struct{}
	var importWindow string
	if activeBilibiliSession && b.options.CookieHandoff != nil && b.options.CookieRequests != nil {
		importWindow = b.options.CookieHandoff.BilibiliCookieWindow(streamContext, scope)
		cookieRequests = b.options.CookieRequests(streamContext, scope)
	}
	lastEventID := int64(0)
	var pendingTaskWakeAtMs []int64
	for {
		current, err := b.options.Pairing.AuthorizeWebSocket(r)
		if err != nil || current.CookieImportOnly != session.CookieImportOnly || !b.options.Now().Before(session.ExpiresAt) {
			_ = connection.SetWriteDeadline(time.Now().Add(time.Second))
			_ = writeWebSocketClose(buffer.Writer, 4401)
			return
		}
		select {
		case <-streamContext.Done():
			return
		case _, open := <-cookieRequests:
			if !open {
				cookieRequests = nil
				continue
			}
			if _, err := b.options.Pairing.AuthorizeWebSocket(r); err != nil {
				return
			}
			window := b.options.CookieHandoff.BilibiliCookieWindow(streamContext, scope)
			if window == "" || (session.CookieImportOnly && window != importWindow) {
				continue
			}
			matches, currentEpoch, err := b.observeBrowserSession(streamContext, session, scope, mid, sessionEpoch)
			if !activeBilibiliSession || err != nil || !matches || currentEpoch != sessionEpoch {
				continue
			}
			requestID, err := newCookieRequestID()
			if err != nil {
				return
			}
			b.mu.Lock()
			b.cookieApprovals[requestID] = cookieApproval{
				sessionKey: extensionSessionKey(r), host: r.Host, scheme: requestScheme(r),
				scope: scope, window: window, mid: mid, epoch: sessionEpoch, expiresAt: b.options.Now().Add(2 * time.Minute), stream: streamContext,
			}
			delete(b.cookieApprovals, issuedCookieApprovalID)
			issuedCookieApprovalID = requestID
			b.mu.Unlock()
			_ = connection.SetWriteDeadline(time.Now().Add(time.Second))
			if err := writeWebSocketJSON(buffer.Writer, map[string]any{"type": "bilibili_cookie_sync_requested", "request_id": requestID, "expires_at_ms": b.options.Now().Add(2 * time.Minute).UnixMilli()}); err != nil {
				return
			}
		case frame, ok := <-clientFrames:
			if !ok {
				return
			}
			_ = connection.SetWriteDeadline(time.Now().Add(time.Second))
			if frame.opcode == 8 {
				_ = writeWebSocketFrame(buffer.Writer, 8, frame.payload)
				return
			}
			if err := writeWebSocketFrame(buffer.Writer, 10, frame.payload); err != nil {
				return
			}
		case <-heartbeat.C:
			if _, err := b.options.Pairing.AuthorizeWebSocket(r); err != nil {
				continue
			}
			_ = connection.SetWriteDeadline(time.Now().Add(time.Second))
			if err := writeWebSocketJSON(buffer.Writer, map[string]any{"type": "runtime.heartbeat", "sent_at": b.options.Now().UTC().Format(time.RFC3339Nano)}); err != nil {
				return
			}
		case <-ticker.C:
			if !activeBilibiliSession || session.CookieImportOnly {
				continue
			}
			dueTaskWakes := 0
			remainingTaskWakes := pendingTaskWakeAtMs[:0]
			for _, retryAtMs := range pendingTaskWakeAtMs {
				if retryAtMs <= b.nowMs() {
					dueTaskWakes++
				} else {
					remainingTaskWakes = append(remainingTaskWakes, retryAtMs)
				}
			}
			pendingTaskWakeAtMs = remainingTaskWakes
			if dueTaskWakes > 0 {
				current, matches := b.streamSessionStateCurrent(streamContext, scope, mid, sessionEpoch)
				if !current {
					_ = connection.SetWriteDeadline(time.Now().Add(time.Second))
					_ = writeWebSocketClose(buffer.Writer, 4409)
					return
				}
				for range dueTaskWakes {
					if !matches {
						break
					}
					if _, err := b.options.Pairing.AuthorizeWebSocket(r); err != nil {
						return
					}
					if err := writeWebSocketJSON(buffer.Writer, map[string]any{"type": "bili_task_available", "source": "source_api"}); err != nil {
						return
					}
				}
			}
			after, pendingWakeAtMs, err := b.publishTaskSignals(streamContext, connection, buffer.Writer, scope, lastEventID, r)
			if err != nil {
				return
			}
			lastEventID = after
			pendingTaskWakeAtMs = append(pendingTaskWakeAtMs, pendingWakeAtMs...)
		}
	}
}

func (b *bridge) publishTaskSignals(ctx context.Context, connection net.Conn, writer *bufio.Writer, scope AccountScope, lastEventID int64, request *http.Request) (int64, []int64, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_ = connection.SetWriteDeadline(time.Now().Add(5 * time.Second))
	events, err := b.options.Repository.ListStreamEvents(ctx, scope.PrincipalID, scope.SourceID, scope.AccountID, lastEventID, 100)
	if err != nil {
		_ = writeWebSocketClose(writer, 1011)
		return lastEventID, nil, err
	}
	wake := false
	var pendingWakeAtMs []int64
	mid, epoch, err := querySession(request)
	if err != nil {
		_ = writeWebSocketClose(writer, 4409)
		return lastEventID, nil, err
	}
	matches, currentEpoch, err := b.options.Repository.ObserveBilibiliSession(ctx, scope.PrincipalID, scope.SourceID, scope.AccountID, mid, epoch, b.nowMs())
	if err != nil || epoch != currentEpoch {
		_ = writeWebSocketClose(writer, 4409)
		if err == nil {
			err = errors.New("Bilibili browser session changed")
		}
		return lastEventID, nil, err
	}
	if !matches {
		for _, event := range events {
			if event.ID > lastEventID {
				lastEventID = event.ID
			}
		}
		return lastEventID, nil, nil
	}
	for _, event := range events {
		if event.ID > lastEventID {
			lastEventID = event.ID
		}
		if event.SourceID != scope.SourceID || event.AccountID != scope.AccountID ||
			(event.EventType != "source.task.created" && event.EventType != "source.task.retry_scheduled") {
			continue
		}
		var task struct {
			TaskType      string `json:"taskType"`
			NextRetryAtMs int64  `json:"nextRetryAtMs"`
		}
		_ = json.Unmarshal(event.Data, &task)
		if task.TaskType != "" && task.TaskType != bilibili.SearchTaskType {
			continue
		}
		if task.NextRetryAtMs > b.nowMs() {
			pendingWakeAtMs = append(pendingWakeAtMs, task.NextRetryAtMs)
			continue
		}
		wake = true
	}
	if wake {
		if _, err := b.options.Pairing.AuthorizeWebSocket(request); err != nil {
			_ = writeWebSocketClose(writer, 4401)
			return lastEventID, pendingWakeAtMs, err
		}
		return lastEventID, pendingWakeAtMs, writeWebSocketJSON(writer, map[string]any{"type": "bili_task_available", "source": "source_api"})
	}
	return lastEventID, pendingWakeAtMs, nil
}

func (b *bridge) streamSessionStateCurrent(ctx context.Context, scope AccountScope, mid string, epoch int64) (bool, bool) {
	matches, currentEpoch, err := b.options.Repository.ObserveBilibiliSession(ctx, scope.PrincipalID, scope.SourceID, scope.AccountID, mid, epoch, b.nowMs())
	return err == nil && currentEpoch == epoch, matches
}

func (b *bridge) nowMs() int64 { return b.options.Now().UnixMilli() }

func decodeBody(w http.ResponseWriter, r *http.Request, target any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maximumLegacyBody)
	decoder := json.NewDecoder(r.Body)
	decoder.UseNumber()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("multiple JSON values")
	}
	return nil
}

func writeLegacyDecodeError(w http.ResponseWriter, err error, invalidCode string) {
	var maxBytes *http.MaxBytesError
	if errors.As(err, &maxBytes) {
		writeLegacyError(w, http.StatusRequestEntityTooLarge, "payload_too_large")
		return
	}
	writeLegacyError(w, http.StatusBadRequest, invalidCode)
}

func firstTaskString(payload map[string]json.RawMessage, keys ...string) string {
	for _, key := range keys {
		var value string
		if json.Unmarshal(payload[key], &value) == nil && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func taskObjectField(fields map[string]json.RawMessage, key string) map[string]json.RawMessage {
	if len(fields) == 0 || len(fields[key]) == 0 {
		return nil
	}
	var value map[string]json.RawMessage
	if json.Unmarshal(fields[key], &value) != nil {
		return nil
	}
	return value
}

func taskPositiveInteger(payload map[string]json.RawMessage, key string) (int64, bool) {
	var number json.Number
	decoder := json.NewDecoder(strings.NewReader(string(payload[key])))
	decoder.UseNumber()
	if err := decoder.Decode(&number); err != nil {
		return 0, false
	}
	value, err := strconv.ParseInt(number.String(), 10, 64)
	return value, err == nil && value > 0
}

func legacyEventType(raw json.RawMessage) string {
	var value map[string]json.RawMessage
	_ = json.Unmarshal(raw, &value)
	var action string
	_ = json.Unmarshal(value["type"], &action)
	return action
}

func eventRejectionReason(err error) string {
	if errors.Is(err, bilibili.ErrUnsupportedPlatform) {
		return "source_mismatch"
	}
	return "invalid_event"
}

func writeLegacyJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeLegacyError(w http.ResponseWriter, status int, code string) {
	writeLegacyJSON(w, status, map[string]string{"error": code})
}

func writeBridgeError(w http.ResponseWriter, err error) {
	apiErr, ok := sourceapi.AsAPIError(err)
	if !ok {
		writeLegacyError(w, http.StatusInternalServerError, "source_api_unavailable")
		return
	}
	writeLegacyError(w, apiErr.Status, apiErr.Code)
}

func headerHasToken(header http.Header, name, token string) bool {
	for _, value := range header.Values(name) {
		for _, part := range strings.Split(value, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}

func websocketAccept(key string) string {
	value := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	return base64.StdEncoding.EncodeToString(value[:])
}

func readClientFrame(reader *bufio.Reader) (byte, []byte, error) {
	first, err := reader.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	second, err := reader.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	if first&0x70 != 0 || second&0x80 == 0 {
		return 0, nil, errors.New("invalid client WebSocket frame")
	}
	opcode := first & 0x0f
	length := int64(second & 0x7f)
	if length == 126 {
		var extended [2]byte
		if _, err := io.ReadFull(reader, extended[:]); err != nil {
			return 0, nil, err
		}
		length = int64(extended[0])<<8 | int64(extended[1])
	} else if length == 127 {
		var extended [8]byte
		if _, err := io.ReadFull(reader, extended[:]); err != nil {
			return 0, nil, err
		}
		length = 0
		for _, value := range extended {
			length = length<<8 | int64(value)
		}
	}
	if length < 0 || length > 64<<10 || opcode >= 8 && (length > 125 || first&0x80 == 0) {
		return 0, nil, errors.New("invalid WebSocket frame size")
	}
	var mask [4]byte
	if _, err := io.ReadFull(reader, mask[:]); err != nil {
		return 0, nil, err
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(reader, payload); err != nil {
		return 0, nil, err
	}
	for i := range payload {
		payload[i] ^= mask[i&3]
	}
	switch opcode {
	case 0, 1, 2, 8, 9, 10:
		return opcode, payload, nil
	default:
		return 0, nil, errors.New("unsupported WebSocket frame")
	}
}

func writeWebSocketJSON(writer *bufio.Writer, value any) error {
	payload, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return writeWebSocketFrame(writer, 1, payload)
}

func writeWebSocketClose(writer *bufio.Writer, status int) error {
	return writeWebSocketFrame(writer, 8, []byte{byte(status >> 8), byte(status)})
}

func writeWebSocketFrame(writer *bufio.Writer, opcode byte, payload []byte) error {
	if len(payload) > 64<<10 {
		return errors.New("WebSocket message exceeds limit")
	}
	if err := writer.WriteByte(0x80 | opcode); err != nil {
		return err
	}
	switch {
	case len(payload) < 126:
		if err := writer.WriteByte(byte(len(payload))); err != nil {
			return err
		}
	case len(payload) <= 65535:
		if err := writer.WriteByte(126); err != nil {
			return err
		}
		if err := writer.WriteByte(byte(len(payload) >> 8)); err != nil {
			return err
		}
		if err := writer.WriteByte(byte(len(payload))); err != nil {
			return err
		}
	default:
		return errors.New("WebSocket message exceeds 16-bit frame limit")
	}
	if _, err := writer.Write(payload); err != nil {
		return err
	}
	return writer.Flush()
}
