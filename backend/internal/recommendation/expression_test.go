package recommendation_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	rec "github.com/CKopoer/BiliSail/backend/internal/recommendation"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

type copyAdmission struct{ calls atomic.Int32 }

func (m *copyAdmission) CacheKey(profile.View) string { return "admission" }
func (m *copyAdmission) IncludesPrivate() bool        { return true }
func (m *copyAdmission) Evaluate(_ context.Context, request rec.DiscoveryRequest) (map[string]rec.DiscoveryAssessment, error) {
	m.calls.Add(1)
	result := make(map[string]rec.DiscoveryAssessment, len(request.Candidates))
	for _, item := range request.Candidates {
		result[item.Candidate.CandidateID] = rec.DiscoveryAssessment{DiscoveryMatch: rec.DiscoveryMatch{Score: .8}, Reason: "internal diagnostic"}
	}
	return result, nil
}

type copyWriter struct {
	mu      sync.Mutex
	batches [][]string
	fail    bool
	partial bool
	blank   bool
}

func (m *copyWriter) CacheKey(profile.View) string { return "copy" }
func (m *copyWriter) IncludesPrivate() bool        { return true }
func (m *copyWriter) Write(_ context.Context, request rec.ExpressionRequest) (map[string]rec.ExpressionCopy, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ids := make([]string, len(request.Candidates))
	result := make(map[string]rec.ExpressionCopy)
	for i, item := range request.Candidates {
		ids[i] = item.Candidate.CandidateID
		if m.fail || (m.partial && i > 0) {
			continue
		}
		copy := rec.ExpressionCopy{Expression: item.Candidate.Title + " 的接头结构，可以接着你的木工兴趣看。", TopicLabel: "木工结构"}
		if m.blank {
			copy.TopicLabel = "  "
		}
		result[ids[i]] = copy
	}
	m.batches = append(m.batches, ids)
	if m.fail || m.partial {
		return result, errors.New("copy interrupted")
	}
	return result, nil
}

func TestPreparePoolPersistsAdmissionAndResumesOnlyMissingCopyAfterRestart(t *testing.T) {
	f := newFixture(t)
	f.item(a, "first", "wood", 0, `,"discoveryStrategy":"search"`)
	f.item(a, "second", "wood", 0, `,"discoveryStrategy":"search"`)
	admission := &copyAdmission{}
	writer := &copyWriter{partial: true}
	providers := rec.Providers{Discovery: admission, Expressions: writer}
	features := rec.Features{DirectorMode: "off", DirectorStrategy: "agent_jev"}
	f.svc.ConfigureAI(features, providers)
	ready, err := f.svc.PreparePool(f.ctx, principal, a)
	if ready != 1 || err == nil {
		t.Fatalf("partial preparation = %d, %v", ready, err)
	}
	must(t, f.db.LearningTx(f.ctx, func(tx rec.Tx) error {
		cached, err := tx.DiscoveryAssessments(f.ctx, a, "admission")
		if len(cached) != 2 {
			t.Errorf("admissions persisted = %d", len(cached))
		}
		runs, runErr := tx.RecommendationRuns(f.ctx, a, "", 10)
		if runErr != nil || len(runs) != 0 {
			t.Errorf("preparation created runs: %+v, %v", runs, runErr)
		}
		return err
	}))
	must(t, f.db.Close())
	f.open()
	writer.partial = false
	f.svc.ConfigureAI(features, providers)
	ready, err = f.svc.PreparePool(f.ctx, principal, a)
	must(t, err)
	if ready != 2 || admission.calls.Load() != 1 || len(writer.batches) != 2 || len(writer.batches[1]) != 1 {
		t.Fatalf("resume = %d, evaluation calls = %d, copy batches = %+v", ready, admission.calls.Load(), writer.batches)
	}
	ready, err = f.svc.PreparePool(f.ctx, principal, a)
	must(t, err)
	if ready != 2 || len(writer.batches) != 2 {
		t.Fatalf("cached preparation = %d, batches = %+v", ready, writer.batches)
	}
	run, err := f.svc.Start(f.ctx, principal, a, rec.StartInput{Discovery: true})
	must(t, err)
	page, err := f.svc.Page(f.ctx, principal, a, run.ID, "", 10)
	must(t, err)
	if len(page.Items) != 2 || page.Items[0].Expression == "" || page.Items[0].TopicLabel != "木工结构" {
		t.Fatalf("ready page = %+v", page)
	}
	if len(writer.batches) != 2 || admission.calls.Load() != 1 {
		t.Fatal("cached serving regenerated models")
	}
	must(t, f.svc.Impress(f.ctx, principal, a, run.ID, []int{page.Items[0].Rank}))
	ready, err = f.svc.PreparePool(f.ctx, principal, a)
	must(t, err)
	if ready != 1 || len(writer.batches) != 2 {
		t.Fatalf("inventory after exposure = %d, copy batches = %+v", ready, writer.batches)
	}
}

func TestPreparePoolNeverCountsFailedOrBlankCopyAsReady(t *testing.T) {
	for _, mode := range []string{"failed", "blank", "missing-provider"} {
		t.Run(mode, func(t *testing.T) {
			f := newFixture(t)
			f.item(a, "candidate", "wood", 0, `,"discoveryStrategy":"feed"`)
			admission := &copyAdmission{}
			providers := rec.Providers{Discovery: admission}
			if mode != "missing-provider" {
				providers.Expressions = &copyWriter{fail: mode == "failed", blank: mode == "blank"}
			}
			f.svc.ConfigureAI(rec.Features{DirectorMode: "off", DirectorStrategy: "agent_jev"}, providers)
			ready, err := f.svc.PreparePool(f.ctx, principal, a)
			if ready != 0 || err == nil {
				t.Fatalf("invalid copy counted as ready: %d, %v", ready, err)
			}
			_, err = f.svc.Start(f.ctx, principal, a, rec.StartInput{Discovery: true})
			if err == nil || admission.calls.Load() != 1 {
				t.Fatalf("serving invalid copy = %v, evaluations = %d", err, admission.calls.Load())
			}
		})
	}
}

func TestReadyPoolRemainsServeableWhileNewCopyIsPending(t *testing.T) {
	f := newFixture(t)
	f.item(a, "ready", "wood", 0, `,"discoveryStrategy":"search"`)
	admission := &copyAdmission{}
	writer := &copyWriter{}
	f.svc.ConfigureAI(rec.Features{DirectorMode: "off", DirectorStrategy: "agent_jev"},
		rec.Providers{Discovery: admission, Expressions: writer})
	_, err := f.svc.PreparePool(f.ctx, principal, a)
	must(t, err)
	f.item(a, "pending", "wood", 0, `,"discoveryStrategy":"search"`)
	writer.fail = true
	run, err := f.svc.Start(f.ctx, principal, a, rec.StartInput{Discovery: true})
	must(t, err)
	if run.Count != 1 || admission.calls.Load() != 1 || len(writer.batches) != 1 {
		t.Fatalf("serving waited for unfinished content: run=%+v evaluation=%d copy=%d", run, admission.calls.Load(), len(writer.batches))
	}
}

type concurrentCopyWriter struct {
	started chan int
	release chan struct{}
	active  atomic.Int32
	maximum atomic.Int32
}

func (m *concurrentCopyWriter) CacheKey(profile.View) string { return "concurrent-copy" }
func (m *concurrentCopyWriter) IncludesPrivate() bool        { return true }
func (m *concurrentCopyWriter) Write(ctx context.Context, request rec.ExpressionRequest) (map[string]rec.ExpressionCopy, error) {
	active := m.active.Add(1)
	defer m.active.Add(-1)
	for prior := m.maximum.Load(); active > prior; prior = m.maximum.Load() {
		if m.maximum.CompareAndSwap(prior, active) {
			break
		}
	}
	m.started <- len(request.Candidates)
	select {
	case <-m.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	result := make(map[string]rec.ExpressionCopy, len(request.Candidates))
	for _, item := range request.Candidates {
		result[item.Candidate.CandidateID] = rec.ExpressionCopy{Expression: item.Candidate.Title + " 的接头结构。", TopicLabel: "木工结构"}
	}
	return result, nil
}

func TestPreparePoolWritesThirtyItemsPerBatchWithTwoWorkers(t *testing.T) {
	f := newFixture(t)
	batch := sourceapi.CandidateBatch{IdempotencyKey: "ninety-candidates"}
	for i := range 90 {
		id := fmt.Sprintf("wood-%03d", i)
		batch.Items = append(batch.Items, sourceapi.CandidateInput{
			PlatformItemID: id, Kind: "video", Visibility: "public", Title: id, URL: "https://example.test/" + id,
			Metadata: []byte(`{"discoveryStrategy":"search","topics":["wood"]}`),
		})
	}
	_, err := f.db.IngestCandidates(f.ctx, a.Principal, a.Source, a.Account, batch, f.now.UnixMilli())
	must(t, err)
	writer := &concurrentCopyWriter{started: make(chan int, 3), release: make(chan struct{})}
	f.svc.ConfigureAI(rec.Features{DirectorMode: "off", DirectorStrategy: "agent_jev"}, rec.Providers{Discovery: &copyAdmission{}, Expressions: writer})
	type outcome struct {
		ready int
		err   error
	}
	finished := make(chan outcome, 1)
	go func() {
		ready, err := f.svc.PreparePool(t.Context(), principal, a)
		finished <- outcome{ready: ready, err: err}
	}()
	for range 2 {
		select {
		case size := <-writer.started:
			if size != 30 {
				t.Errorf("copy batch size = %d", size)
			}
		case <-time.After(5 * time.Second):
			close(writer.release)
			t.Fatal("copy workers did not start concurrently")
		}
	}
	close(writer.release)
	result := <-finished
	must(t, result.err)
	if result.ready != 90 || writer.maximum.Load() != 2 || len(writer.started) != 1 {
		t.Fatalf("ready = %d, workers = %d, remaining batch count = %d", result.ready, writer.maximum.Load(), len(writer.started))
	}
	if size := <-writer.started; size != 30 {
		t.Fatalf("final copy batch size = %d", size)
	}
}
