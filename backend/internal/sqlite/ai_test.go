package sqlite

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

func aiStoreFixture(t *testing.T) (*Store, context.Context, profile.Scope) {
	t.Helper()
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "runtime.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	_, err = store.UpsertCapabilities(ctx, "owner", "demo", sourceapi.Capabilities{
		SourceVersion: "v1", CandidateTypes: []string{"video"}, EventTypes: []string{"watch.completed"},
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.UpsertAccount(ctx, "owner", "demo", "reader", "42", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.IngestCandidates(ctx, "owner", "demo", "reader", sourceapi.CandidateBatch{
		IdempotencyKey: "candidate-batch-1",
		Items:          []sourceapi.CandidateInput{{PlatformItemID: "video-1", Kind: "video", URL: "https://www.bilibili.com/video/BV1AbCdEfGhJ", Title: "Semantic video"}},
	}, 2)
	if err != nil {
		t.Fatal(err)
	}
	return store, ctx, profile.Scope{Principal: "owner", Source: "demo", Account: "reader"}
}

func TestCandidateEmbeddingIsVersionedAndScopedByAccount(t *testing.T) {
	store, ctx, scope := aiStoreFixture(t)
	record := CandidateEmbedding{
		CandidateID: "demo:video-1", ModelFingerprint: "model-a", ContentFingerprint: "text-a",
		Dimensions: 2, Vector: []float32{1, 0}, UpdatedAtMs: 3,
	}
	if err := store.SaveCandidateEmbedding(ctx, scope, record); err != nil {
		t.Fatal(err)
	}
	items, err := store.CandidateEmbeddings(ctx, scope, "model-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].ModelFingerprint != record.ModelFingerprint || items[0].ContentFingerprint != record.ContentFingerprint || items[0].Dimensions != 2 || items[0].Vector[0] != 1 {
		t.Fatalf("stored embeddings = %+v", items)
	}
	otherScope := scope
	otherScope.Account = "another-reader"
	other, err := store.CandidateEmbeddings(ctx, otherScope, "model-a")
	if err != nil || len(other) != 0 {
		t.Fatalf("other account embeddings = %#v, error=%v", other, err)
	}
	updated := record
	updated.ModelFingerprint = "model-b"
	updated.ContentFingerprint = "text-b"
	updated.Dimensions = 3
	updated.Vector = []float32{0, 1, 0}
	updated.UpdatedAtMs = 4
	if err := store.SaveCandidateEmbedding(ctx, scope, updated); err != nil {
		t.Fatal(err)
	}
	items, err = store.CandidateEmbeddings(ctx, scope, "model-a")
	if err != nil || len(items) != 1 || items[0].Dimensions != 2 || items[0].ContentFingerprint != "text-a" {
		t.Fatalf("prior model vector was not retained: %+v, error=%v", items, err)
	}
	items, err = store.CandidateEmbeddings(ctx, scope, "model-b")
	if err != nil || len(items) != 1 || items[0].Dimensions != 3 || items[0].ContentFingerprint != "text-b" || len(items[0].Vector) != 3 {
		t.Fatalf("updated model vector = %+v, error=%v", items, err)
	}
}

func TestEmbeddingJobsPersistProgressPerAccountAndModel(t *testing.T) {
	store, ctx, scope := aiStoreFixture(t)
	job := EmbeddingJob{JobID: "job-1", State: "running", Total: 10, Processed: 4, StartedAtMs: 1, UpdatedAtMs: 2, Model: "model-a"}
	if err := store.SaveEmbeddingJob(ctx, scope, "fingerprint-a", job); err != nil {
		t.Fatal(err)
	}
	got, found, err := store.EmbeddingJob(ctx, scope, "fingerprint-a")
	if err != nil || !found || got != job {
		t.Fatalf("job = %+v, found=%v, error=%v", got, found, err)
	}
	if _, found, err := store.EmbeddingJob(ctx, scope, "fingerprint-b"); err != nil || found {
		t.Fatalf("different model job found=%v, error=%v", found, err)
	}
}

func TestChatCommitIsAtomicScopedAndIdempotent(t *testing.T) {
	store, ctx, scope := aiStoreFixture(t)
	related := json.RawMessage(`[ {"candidateId":"demo:video-1","title":"Semantic video"} ]`)
	result, replayed, err := store.CommitAIChatTurn(
		ctx, scope, "request-1", "fingerprint", "conversation-1", "user-1", "assistant-1", "Question",
		true, "What should I watch?", "A semantic match.", related, 10, false,
	)
	if err != nil || replayed || result.Message.ID != "assistant-1" || result.Message.Content != "A semantic match." {
		t.Fatalf("chat result=%+v replayed=%v error=%v", result, replayed, err)
	}
	fingerprint, replay, found, err := store.AIChatRequest(ctx, scope, "request-1")
	if err != nil || !found || fingerprint != "fingerprint" || replay.Message.ID != "assistant-1" {
		t.Fatalf("stored request=%+v fingerprint=%q found=%v error=%v", replay, fingerprint, found, err)
	}
	if _, _, err := store.CommitAIChatTurn(ctx, scope, "request-1", "other", "conversation-1", "u2", "a2", "",
		false, "different question", "different answer", related, 11, true); err == nil {
		t.Fatal("request ID reused for different content")
	}
	messages, _, err := store.AIChatMessages(ctx, scope, "conversation-1", 0, 10)
	if err != nil || len(messages) != 2 || messages[0].Role != "user" || messages[1].Role != "assistant" {
		t.Fatalf("messages=%+v error=%v", messages, err)
	}
	otherScope := scope
	otherScope.Account = "another-reader"
	_, _, found, err = store.AIChatRequest(ctx, otherScope, "request-1")
	if err != nil || found {
		t.Fatalf("other account read request found=%v error=%v", found, err)
	}
	if err := store.DeleteAIChatConversation(ctx, scope, "conversation-1"); err != nil {
		t.Fatal(err)
	}
	_, _, found, err = store.AIChatRequest(ctx, scope, "request-1")
	if err != nil || found {
		t.Fatalf("cleared chat request found=%v error=%v", found, err)
	}
}

func TestFailedChatTurnNeverLeavesPartialConversation(t *testing.T) {
	store, ctx, scope := aiStoreFixture(t)
	conversations, _, err := store.AIChatConversations(ctx, scope, "", 20)
	if err != nil || len(conversations) != 0 {
		t.Fatalf("conversations after incomplete output = %+v, error=%v", conversations, err)
	}
}
