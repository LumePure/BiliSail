package recommendation_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	rec "github.com/CKopoer/BiliSail/backend/internal/recommendation"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

type interruptedQueue struct {
	rec.Store
}
type interruptedQueueTx struct{ rec.Tx }

func (t interruptedQueueTx) EnqueueDiscoveryTask(context.Context, profile.Scope, sourceapi.TaskInput, int64) error {
	return errors.New("interrupted task write")
}
func (s interruptedQueue) LearningTx(ctx context.Context, visit func(rec.Tx) error) error {
	return s.Store.LearningTx(ctx, func(tx rec.Tx) error { return visit(interruptedQueueTx{tx}) })
}

func TestBackgroundTaskFailureDoesNotConsumeKeyword(t *testing.T) {
	f := newFixture(t)
	_, err := f.db.UpsertCapabilities(f.ctx, "owner", a.Source, sourceapi.Capabilities{
		SourceVersion: "test", CandidateTypes: []string{"video"}, TaskTypes: []string{"search"},
	}, f.now.UnixMilli())
	must(t, err)
	f.svc = rec.New(f.db, interruptedQueue{f.db}, rec.Options{Now: func() time.Time { return f.now }, Background: f.db})
	_, err = f.svc.Correct(f.ctx, principal, a, profileCorrection("woodworking"))
	must(t, err)
	if _, err = f.svc.Refresh(f.ctx, principal, a); err == nil {
		t.Fatal("task write failure was hidden")
	}
	must(t, f.db.LearningTx(f.ctx, func(tx rec.Tx) error {
		cache, _, err := tx.LoadKeywordPlan(f.ctx, a)
		if len(cache.Pending) != 1 || len(cache.Used) != 0 {
			t.Fatalf("keyword consumed without a task: %+v", cache)
		}
		return err
	}))
}

func profileCorrection(topic string) profile.Correction {
	return profile.Correction{Topic: topic, Polarity: "prefer"}
}
func TestBackgroundRefillQueuesSearchAndResumesWithoutDuplicateWork(t *testing.T) {
	f := newFixture(t)
	_, err := f.db.UpsertCapabilities(f.ctx, "owner", a.Source, sourceapi.Capabilities{
		SourceVersion: "test", CandidateTypes: []string{"video"}, TaskTypes: []string{"search"},
	}, f.now.UnixMilli())
	must(t, err)
	f.svc = rec.New(f.db, f.db, rec.Options{Now: func() time.Time { return f.now }, Background: f.db})
	_, err = f.svc.Correct(f.ctx, principal, a, profileCorrection("woodworking"))
	must(t, err)
	first, err := f.svc.Refresh(f.ctx, principal, a)
	must(t, err)
	if first.Available != 0 || first.Queued == 0 || first.State != "waiting_source" {
		t.Fatalf("background status: %+v", first)
	}
	work, err := f.db.DiscoveryTasks(f.ctx, a, f.now.UnixMilli())
	must(t, err)
	if len(work) != 1 {
		t.Fatalf("queued tasks: %+v", work)
	}
	var payload map[string]any
	must(t, json.Unmarshal(work[0].Payload, &payload))
	if payload["query"] != "woodworking" || payload["discoveryStrategy"] != "search" {
		t.Fatalf("search payload: %s", work[0].Payload)
	}
	must(t, f.db.Close())
	f.open()
	f.svc = rec.New(f.db, f.db, rec.Options{Now: func() time.Time { return f.now }, Background: f.db})
	again, err := f.svc.Refresh(f.ctx, principal, a)
	must(t, err)
	if again.Queued != first.Queued {
		t.Fatalf("restart queued duplicate tasks: %+v -> %+v", first, again)
	}
}
