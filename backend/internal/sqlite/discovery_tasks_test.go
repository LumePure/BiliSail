package sqlite

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	"github.com/CKopoer/BiliSail/backend/platform/bilibili"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

func TestPipelineSearchAttributionSurvivesRestartAndPartialResults(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "tasks.sqlite")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { store.Close() }()
	scope := profile.Scope{Principal: "owner", Source: "bilibili", Account: "bilibili-42"}
	if _, err := store.UpsertCapabilities(ctx, "owner", "bilibili", bilibili.Capabilities(), 1000); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertAccount(ctx, "owner", "bilibili", "bilibili-42", "42", "", 1000); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.ObserveBilibiliSession(ctx, "owner", "bilibili", "bilibili-42", "42", 1, 1000); err != nil {
		t.Fatal(err)
	}
	task, _, err := store.EnqueueTask(ctx, "owner", "bilibili", "bilibili-42", sourceapi.TaskInput{
		IdempotencyKey: "discovery", TaskType: "search", Payload: json.RawMessage(`{"query":"garden robots","pipeline":true,"discoveryStrategy":"explore"}`),
	}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := store.ClaimExtensionTaskForSession(ctx, "owner", "bilibili", "bilibili-42", "search", 300000, 1, 1000)
	if err != nil || lease == nil {
		t.Fatalf("lease=%+v err=%v", lease, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	batch := sourceapi.CandidateBatch{IdempotencyKey: "part", Items: []sourceapi.CandidateInput{
		{PlatformItemID: "BV1xx411c7mD", Kind: "video", Visibility: "public", URL: "https://www.bilibili.com/video/BV1xx411c7mD", Title: "Garden robots"},
	}}
	if _, err := store.IngestExtensionPartialCandidates(ctx, "owner", "bilibili", "bilibili-42", lease.AttemptID, 1, batch, 1001); err != nil {
		t.Fatal(err)
	}
	check := func() {
		item, err := store.SourceCandidate(ctx, scope, "bilibili:BV1xx411c7mD")
		if err != nil {
			t.Fatal(err)
		}
		var meta map[string]any
		if err := json.Unmarshal(item.Metadata, &meta); err != nil {
			t.Fatal(err)
		}
		if meta["discoveryStrategy"] != "explore" || meta["sourceQuery"] != "garden robots" || meta["sourceTaskId"] != task.TaskID {
			t.Fatalf("search attribution lost: %s", item.Metadata)
		}
	}
	check()
	if _, err := store.RecordExtensionTaskResultForSession(ctx, "owner", "bilibili", "bilibili-42", lease.AttemptID, 1, sourceapi.TaskOutcome{
		ResultID: "terminal", Status: sourceapi.TaskSucceeded, Payload: json.RawMessage(`{}`),
	}, batch, 1002); err != nil {
		t.Fatal(err)
	}
	check()
}

func TestDiscoveryWorkerLeavesOtherSourceTasksQueued(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "filtered-tasks.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := t.Context()
	if _, err := store.UpsertCapabilities(ctx, "owner", "bilibili", bilibili.Capabilities(), 1000); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertAccount(ctx, "owner", "bilibili", "bilibili-42", "42", "", 1000); err != nil {
		t.Fatal(err)
	}
	for _, entry := range []struct{ key, payload string }{
		{"manual", `{"query":"manual query"}`},
		{"background", `{"query":"background query","pipeline":true}`},
	} {
		if _, _, err := store.EnqueueTask(ctx, "owner", "bilibili", "bilibili-42", sourceapi.TaskInput{
			IdempotencyKey: entry.key, TaskType: "search", Payload: json.RawMessage(entry.payload),
		}, 1000); err != nil {
			t.Fatal(err)
		}
	}
	lease, err := store.ClaimDiscoveryTask(ctx, "owner", "bilibili", "bilibili-42", 120000, 1000)
	if err != nil || lease == nil || !strings.Contains(string(lease.Task.Payload), "background query") {
		t.Fatalf("discovery claim: %+v %v", lease, err)
	}
	manual, err := store.ClaimTask(ctx, "owner", "bilibili", "bilibili-42", 120000, 1000)
	if err != nil || manual == nil || !strings.Contains(string(manual.Task.Payload), "manual query") {
		t.Fatalf("manual work changed: %+v %v", manual, err)
	}
}
