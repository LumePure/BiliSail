package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/CKopoer/BiliSail/backend/platform/bilibili"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

func TestOpenPreservesAnUnrelatedSQLiteDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "existing.sqlite")
	db, err := sql.Open("sqlite", sqliteDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE TABLE legacy_data (value TEXT); INSERT INTO legacy_data VALUES ('keep')"); err != nil {
		t.Fatal(err)
	}
	store, err := Open(path)
	if err == nil {
		store.Close()
		t.Fatal("service adopted a database with an unrelated schema")
	}
	var value string
	if err := db.QueryRow("SELECT value FROM legacy_data").Scan(&value); err != nil || value != "keep" {
		t.Fatalf("existing row changed: %q, %v", value, err)
	}
	var applicationID, migrations int
	if err := db.QueryRow("PRAGMA application_id").Scan(&applicationID); err != nil || applicationID != 0 {
		t.Fatalf("existing database was stamped: %d, %v", applicationID, err)
	}
	if err := db.QueryRow("SELECT count(*) FROM sqlite_schema WHERE name = 'schema_migrations'").Scan(&migrations); err != nil || migrations != 0 {
		t.Fatalf("service migration ran against unrelated database: %d, %v", migrations, err)
	}
}

func TestExtensionTerminalCandidatesAndReceiptCommitAtomically(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "atomic.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	now := int64(1_730_000_000_000)
	if _, err := bilibili.RegisterAccount(ctx, store, "principal-1", "12345", "", now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.EnqueueTask(ctx, "principal-1", "bilibili", "bilibili-12345", sourceapi.TaskInput{
		IdempotencyKey: "query-1", TaskType: "search", Payload: json.RawMessage(`{"query":"cats"}`),
	}, now); err != nil {
		t.Fatal(err)
	}
	if matches, _, err := store.ObserveBilibiliSession(ctx, "principal-1", "bilibili", "bilibili-12345", "12345", 1, now); err != nil || !matches {
		t.Fatalf("observe browser session = %t, %v", matches, err)
	}
	lease, err := store.ClaimExtensionTaskForSession(ctx, "principal-1", "bilibili", "bilibili-12345", "search", 30_000, 1, now)
	if err != nil || lease == nil {
		t.Fatalf("claim extension lease = %#v, %v", lease, err)
	}
	outcome := sourceapi.TaskOutcome{ResultID: "terminal-result", Status: sourceapi.TaskSucceeded, Payload: json.RawMessage(`{"candidateBatchId":"attempt-candidates"}`)}
	invalidBatch := sourceapi.CandidateBatch{IdempotencyKey: "attempt-candidates", Items: []sourceapi.CandidateInput{{PlatformItemID: "BV1AbCdEfGhJ", Kind: "video", Visibility: "public", URL: "https://www.bilibili.com/video/BV1AbCdEfGhJ", Title: "Candidate", Metadata: json.RawMessage(`not-json`)}}}
	if _, err := store.RecordExtensionTaskResultForSession(ctx, "principal-1", "bilibili", "bilibili-12345", lease.AttemptID, 1, outcome, invalidBatch, now+1); err == nil {
		t.Fatal("terminal result accepted an invalid candidate batch")
	}
	task, err := store.GetTask(ctx, "principal-1", "bilibili", "bilibili-12345", lease.Task.TaskID, now+1)
	if err != nil || task.Status != sourceapi.TaskLeased {
		t.Fatalf("failed terminal batch changed task state: %#v, %v", task, err)
	}
	page, err := store.ListCandidates(ctx, "principal-1", "bilibili", "bilibili-12345", "", 10)
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("failed terminal batch published candidates: %#v, %v", page.Items, err)
	}
	validBatch := sourceapi.CandidateBatch{IdempotencyKey: "attempt-candidates", Items: []sourceapi.CandidateInput{{PlatformItemID: "BV1AbCdEfGhJ", Kind: "video", Visibility: "public", URL: "https://www.bilibili.com/video/BV1AbCdEfGhJ", Title: "Candidate", Metadata: json.RawMessage(`{}`)}}}
	if _, err := store.RecordExtensionTaskResultForSession(ctx, "principal-1", "bilibili", "bilibili-12345", lease.AttemptID, 1, outcome, validBatch, now+2); err != nil {
		t.Fatal(err)
	}
	task, err = store.GetTask(ctx, "principal-1", "bilibili", "bilibili-12345", lease.Task.TaskID, now+2)
	page, pageErr := store.ListCandidates(ctx, "principal-1", "bilibili", "bilibili-12345", "", 10)
	if err != nil || pageErr != nil || task.Status != sourceapi.TaskSucceeded || len(page.Items) != 1 {
		t.Fatalf("successful terminal commit task=%#v candidates=%#v err=%v/%v", task, page.Items, err, pageErr)
	}
	replayed, err := store.RecordExtensionTaskResultForSession(ctx, "principal-1", "bilibili", "bilibili-12345", lease.AttemptID, 1, outcome, validBatch, now+3)
	if err != nil || !replayed.Replayed || replayed.CandidateAcceptedCount != 1 {
		t.Fatalf("identical terminal retry = %#v, %v", replayed, err)
	}
	changedBatch := validBatch
	changedBatch.Items = append([]sourceapi.CandidateInput(nil), validBatch.Items...)
	changedBatch.Items[0].Title = "Different candidate"
	if _, err := store.RecordExtensionTaskResultForSession(ctx, "principal-1", "bilibili", "bilibili-12345", lease.AttemptID, 1, outcome, changedBatch, now+4); err == nil {
		t.Fatal("terminal result ID accepted changed candidate content")
	}
}

func TestExtensionPartialCandidatesRejectOldBrowserEpoch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "epoch.sqlite")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	ctx := context.Background()
	now := int64(1_730_000_000_000)
	if _, err := bilibili.RegisterAccount(ctx, store, "principal-1", "12345", "", now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.EnqueueTask(ctx, "principal-1", "bilibili", "bilibili-12345", sourceapi.TaskInput{
		IdempotencyKey: "query-1", TaskType: "search", Payload: json.RawMessage(`{"query":"cats"}`),
	}, now); err != nil {
		t.Fatal(err)
	}
	if matches, _, err := store.ObserveBilibiliSession(ctx, "principal-1", "bilibili", "bilibili-12345", "12345", 1, now); err != nil || !matches {
		t.Fatalf("observe browser session = %t, %v", matches, err)
	}
	lease, err := store.ClaimExtensionTaskForSession(ctx, "principal-1", "bilibili", "bilibili-12345", "search", 30_000, 1, now)
	if err != nil || lease == nil {
		t.Fatalf("claim extension lease = %#v, %v", lease, err)
	}
	if _, _, err := store.ObserveBilibiliSession(ctx, "principal-1", "bilibili", "bilibili-12345", "0", 2, now+1); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	batch := sourceapi.CandidateBatch{IdempotencyKey: "partial-candidates", Items: []sourceapi.CandidateInput{{PlatformItemID: "BV1AbCdEfGhJ", Kind: "video", Visibility: "public", URL: "https://www.bilibili.com/video/BV1AbCdEfGhJ", Title: "Stale", Metadata: json.RawMessage(`{}`)}}}
	if _, err := store.IngestExtensionPartialCandidates(ctx, "principal-1", "bilibili", "bilibili-12345", lease.AttemptID, 1, batch, now+2); err == nil {
		t.Fatal("partial result from the previous browser session was accepted")
	}
	page, err := store.ListCandidates(ctx, "principal-1", "bilibili", "bilibili-12345", "", 10)
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("stale partial candidates persisted: %#v, %v", page.Items, err)
	}
}

func TestMismatchedBrowserMIDDoesNotAdvanceStoredSessionEpoch(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "mid-mismatch.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	now := int64(1_730_000_000_000)
	if _, err := bilibili.RegisterAccount(ctx, store, "principal-1", "12345", "", now); err != nil {
		t.Fatal(err)
	}

	if matches, epoch, err := store.ObserveBilibiliSession(ctx, "principal-1", "bilibili", "bilibili-12345", "12345", 1, now); err != nil || !matches || epoch != 1 {
		t.Fatalf("initial browser session = matches %t epoch %d err %v", matches, epoch, err)
	}
	if matches, epoch, err := store.ObserveBilibiliSession(ctx, "principal-1", "bilibili", "bilibili-12345", "54321", 99, now+1); err != nil || matches || epoch != 1 {
		t.Fatalf("mismatched browser MID changed session: matches %t epoch %d err %v", matches, epoch, err)
	}
	if matches, epoch, err := store.ObserveBilibiliSession(ctx, "principal-1", "bilibili", "bilibili-12345", "12345", 1, now+2); err != nil || !matches || epoch != 1 {
		t.Fatalf("original browser session was poisoned: matches %t epoch %d err %v", matches, epoch, err)
	}
}

func TestExtensionEventsRejectStaleBrowserEpochBeforeWritingReceiptOrEvents(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "event-epoch.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	now := int64(1_730_000_000_000)
	if _, err := bilibili.RegisterAccount(ctx, store, "principal-1", "12345", "", now); err != nil {
		t.Fatal(err)
	}
	if matches, _, err := store.ObserveBilibiliSession(ctx, "principal-1", "bilibili", "bilibili-12345", "12345", 1, now); err != nil || !matches {
		t.Fatalf("observe active browser session = %t, %v", matches, err)
	}
	batch := sourceapi.EventBatch{IdempotencyKey: "old-session-event-batch", Items: []sourceapi.EventInput{{
		PlatformEventID: "old-session-event", EventType: "interaction", OccurredAtMs: now,
		Metadata: json.RawMessage(`{"action":"click"}`),
	}}}
	if _, _, err := store.ObserveBilibiliSession(ctx, "principal-1", "bilibili", "bilibili-12345", "0", 2, now+1); err != nil {
		t.Fatal(err)
	}
	if _, err := store.IngestExtensionEventsForSession(ctx, "principal-1", "bilibili", "bilibili-12345", 1, batch, now+2); err == nil {
		t.Fatal("extension event batch from the previous browser session was accepted")
	}
	page, err := store.ListEvents(ctx, "principal-1", "bilibili", "bilibili-12345", 0, 10)
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("stale browser events were persisted: %#v, %v", page.Items, err)
	}
	if matches, _, err := store.ObserveBilibiliSession(ctx, "principal-1", "bilibili", "bilibili-12345", "12345", 3, now+3); err != nil || !matches {
		t.Fatalf("observe next browser session = %t, %v", matches, err)
	}
	receipt, err := store.IngestExtensionEventsForSession(ctx, "principal-1", "bilibili", "bilibili-12345", 3, batch, now+4)
	if err != nil || receipt.AcceptedCount != 1 {
		t.Fatalf("fresh event batch after stale rejection = %#v, %v", receipt, err)
	}
}
