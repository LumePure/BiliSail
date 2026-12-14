package recommendation_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	rec "github.com/CKopoer/BiliSail/backend/internal/recommendation"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

type feedbackLearningFunc func(context.Context, rec.FeedbackLearningRequest) (rec.Inference, error)

func (f feedbackLearningFunc) LearnFeedback(ctx context.Context, request rec.FeedbackLearningRequest) (rec.Inference, error) {
	return f(ctx, request)
}

func feedbackRun(t *testing.T, f *fixture, count int) rec.Run {
	t.Helper()
	for _, id := range []string{"one", "two", "three", "four"}[:count] {
		f.item(a, id, "technical", time.Hour, "")
	}
	run, err := f.svc.Start(f.ctx, principal, a, rec.StartInput{})
	must(t, err)
	return run
}

func learnedInterest(input rec.FeedbackLearningRequest) rec.Inference {
	ids := make([]string, len(input.Evidence))
	for i, e := range input.Evidence {
		ids[i] = e.ID
	}
	return rec.Inference{Interests: []profile.InferredInterest{{Name: "本地 ai 部署", Polarity: "prefer", EvidenceIDs: ids}}}
}

func TestFeedbackLearningThresholdDebounceRestartAndNoReplay(t *testing.T) {
	f := newFixture(t)
	run := feedbackRun(t, f, 3)
	calls := 0
	model := feedbackLearningFunc(func(_ context.Context, request rec.FeedbackLearningRequest) (rec.Inference, error) {
		calls++
		if request.Scope != a || len(request.Evidence) != 3 {
			t.Fatalf("incremental request: %+v", request)
		}
		return learnedInterest(request), nil
	})
	f.svc.ConfigureAI(rec.Features{}, rec.Providers{Learning: model})
	for rank := 1; rank <= 2; rank++ {
		must(t, f.svc.Feedback(f.ctx, principal, a, run.ID, rank, "like"))
	}
	f.now = f.now.Add(6 * time.Second)
	status, err := f.svc.LearnFeedback(f.ctx, principal, a, false)
	must(t, err)
	if calls != 0 || status.Pending != 2 || status.Cursor != 0 {
		t.Fatalf("threshold: calls=%d status=%+v", calls, status)
	}
	must(t, f.svc.Feedback(f.ctx, principal, a, run.ID, 3, "like"))
	status, err = f.svc.LearnFeedback(f.ctx, principal, a, false)
	must(t, err)
	if calls != 0 || status.Pending != 3 {
		t.Fatalf("debounce: calls=%d status=%+v", calls, status)
	}
	must(t, f.db.Close())
	f.open()
	f.svc.ConfigureAI(rec.Features{}, rec.Providers{Learning: model})
	f.now = f.now.Add(6 * time.Second)
	status, err = f.svc.LearnFeedback(f.ctx, principal, a, false)
	must(t, err)
	if calls != 1 || !status.Updated || status.Cursor == 0 || status.Pending != 0 {
		t.Fatalf("restart recovery: calls=%d status=%+v", calls, status)
	}
	view, err := f.svc.Profile(f.ctx, principal, a)
	must(t, err)
	if !slices.ContainsFunc(view.Interests, func(topic profile.Topic) bool { return topic.Name == "本地 ai 部署" && topic.Polarity == "prefer" }) {
		t.Fatalf("learned topic absent from next profile: %+v", view.Interests)
	}
	must(t, f.svc.Feedback(f.ctx, principal, a, run.ID, 3, "like"))
	_, err = f.svc.LearnFeedback(f.ctx, principal, a, true)
	must(t, err)
	if calls != 1 {
		t.Fatalf("committed feedback replayed %d times", calls)
	}
}

func TestFeedbackLearningFailureRetractionAndManualPriority(t *testing.T) {
	f := newFixture(t)
	run := feedbackRun(t, f, 4)
	for rank := 1; rank <= 3; rank++ {
		must(t, f.svc.Feedback(f.ctx, principal, a, run.ID, rank, "like"))
	}
	calls := 0
	model := feedbackLearningFunc(func(_ context.Context, input rec.FeedbackLearningRequest) (rec.Inference, error) {
		calls++
		if calls == 1 {
			return rec.Inference{}, errors.New("offline")
		}
		return learnedInterest(input), nil
	})
	f.svc.ConfigureAI(rec.Features{}, rec.Providers{Learning: model})
	status, err := f.svc.LearnFeedback(f.ctx, principal, a, true)
	code(t, err, "provider_failed")
	if status.Cursor != 0 {
		t.Fatalf("failed model advanced cursor: %+v", status)
	}
	must(t, f.svc.Feedback(f.ctx, principal, a, run.ID, 1, ""))
	must(t, f.db.Close())
	f.open()
	f.svc.ConfigureAI(rec.Features{}, rec.Providers{Learning: model})
	status, err = f.svc.LearnFeedback(f.ctx, principal, a, false)
	must(t, err)
	if calls != 1 || status.Pending != 2 || status.Cursor != 0 {
		t.Fatalf("undo counted toward threshold after restart: calls=%d %+v", calls, status)
	}
	must(t, f.svc.Feedback(f.ctx, principal, a, run.ID, 4, "like"))
	status, err = f.svc.LearnFeedback(f.ctx, principal, a, true)
	must(t, err)
	if !status.Updated || calls != 2 {
		t.Fatalf("retry did not recover: %+v", status)
	}
	must(t, f.svc.Feedback(f.ctx, principal, a, run.ID, 2, ""))
	view, err := f.svc.Profile(f.ctx, principal, a)
	must(t, err)
	if !slices.ContainsFunc(view.Interests, func(topic profile.Topic) bool { return topic.Name == "本地 ai 部署" && topic.Count == 2 }) {
		t.Fatalf("undo removed independent feedback references: %+v", view.Interests)
	}
	_, err = f.svc.Correct(f.ctx, principal, a, profile.Correction{Topic: "本地 ai 部署", Polarity: "avoid"})
	must(t, err)
	view, err = f.svc.Profile(f.ctx, principal, a)
	must(t, err)
	if !slices.ContainsFunc(view.Interests, func(topic profile.Topic) bool {
		return topic.Name == "本地 ai 部署" && topic.Manual && topic.Polarity == "avoid"
	}) {
		t.Fatalf("manual correction lost: %+v", view.Interests)
	}
}

func TestFeedbackLearningRejectsInvalidReferencesWithoutCursorCommit(t *testing.T) {
	f := newFixture(t)
	run := feedbackRun(t, f, 1)
	must(t, f.svc.Feedback(f.ctx, principal, a, run.ID, 1, "like"))
	f.svc.ConfigureAI(rec.Features{}, rec.Providers{Learning: feedbackLearningFunc(func(_ context.Context, input rec.FeedbackLearningRequest) (rec.Inference, error) {
		result := learnedInterest(input)
		result.Interests[0].EvidenceIDs = []string{"invented"}
		return result, nil
	})})
	status, err := f.svc.LearnFeedback(f.ctx, principal, a, true)
	code(t, err, "invalid_provider_result")
	if status.Cursor != 0 {
		t.Fatalf("invalid reference advanced cursor: %+v", status)
	}
}

func TestFeedbackLearningLateResponsePreservesFactsAndManualEdits(t *testing.T) {
	for _, change := range []string{"new fact", "undo", "manual correction"} {
		t.Run(change, func(t *testing.T) {
			f := newFixture(t)
			run := feedbackRun(t, f, 3)
			must(t, f.svc.Feedback(f.ctx, principal, a, run.ID, 1, "like"))
			f.svc.ConfigureAI(rec.Features{}, rec.Providers{Learning: feedbackLearningFunc(func(_ context.Context, input rec.FeedbackLearningRequest) (rec.Inference, error) {
				switch change {
				case "new fact":
					must(t, f.svc.Feedback(f.ctx, principal, a, run.ID, 2, "like"))
				case "undo":
					must(t, f.svc.Feedback(f.ctx, principal, a, run.ID, 1, ""))
				case "manual correction":
					_, err := f.svc.Correct(f.ctx, principal, a, profile.Correction{Topic: "本地 ai 部署", Polarity: "avoid"})
					must(t, err)
				}
				return learnedInterest(input), nil
			})})
			status, err := f.svc.LearnFeedback(f.ctx, principal, a, true)
			if change != "manual correction" {
				code(t, err, "profile_changed")
				if status.Cursor != 0 || status.Updated {
					t.Fatalf("stale response committed: %+v", status)
				}
				return
			}
			must(t, err)
			view, err := f.svc.Profile(f.ctx, principal, a)
			must(t, err)
			if !slices.ContainsFunc(view.Interests, func(topic profile.Topic) bool {
				return topic.Name == "本地 ai 部署" && topic.Polarity == "avoid" && topic.Manual
			}) {
				t.Fatalf("late response overrode explicit correction: %+v", view)
			}
		})
	}
}

func TestFeedbackLearningLowVolumeFlushAndNeutralSkip(t *testing.T) {
	f := newFixture(t)
	run := feedbackRun(t, f, 2)
	must(t, f.svc.Feedback(f.ctx, principal, a, run.ID, 1, "skip"))
	must(t, f.svc.Feedback(f.ctx, principal, a, run.ID, 2, "like"))
	calls := 0
	f.svc.ConfigureAI(rec.Features{}, rec.Providers{Learning: feedbackLearningFunc(func(_ context.Context, input rec.FeedbackLearningRequest) (rec.Inference, error) {
		calls++
		if len(input.Evidence) != 1 || input.Evidence[0].Kind != "like" {
			t.Fatalf("neutral skip entered inference: %+v", input.Evidence)
		}
		return learnedInterest(input), nil
	})})
	f.now = f.now.Add(9 * time.Minute)
	_, err := f.svc.LearnFeedback(f.ctx, principal, a, false)
	must(t, err)
	if calls != 0 {
		t.Fatal("low-volume feedback flushed early")
	}
	f.now = f.now.Add(time.Minute)
	status, err := f.svc.LearnFeedback(f.ctx, principal, a, false)
	must(t, err)
	if calls != 1 || !status.Updated {
		t.Fatalf("low-volume feedback was stranded: %+v", status)
	}
}

func TestFeedbackLearningExcludesOtherOwnersAndImportedSnapshots(t *testing.T) {
	f := newFixture(t)
	_, err := f.db.UpsertCapabilities(f.ctx, a.Principal, a.Source, sourceapi.Capabilities{
		SourceVersion: "feedback-test", CandidateTypes: []string{"video"}, EventTypes: []string{"feedback"},
	}, f.now.UnixMilli())
	must(t, err)
	for i, metadata := range []string{
		`{"feedback_type":"like","event_namespace":"hypothesis"}`,
		`{"feedback_type":"like","profile_update_owner":"guided_init"}`,
		`{"feedback_type":"dislike","import_source":"collection"}`,
		`{"feedback_type":"like","profile_update_owner":"content_feedback"}`,
		`{"feedback_type":"like","profile_update_owner":"content_feedback"}`,
	} {
		id := string(rune('a' + i))
		_, err = f.db.IngestEvents(f.ctx, a.Principal, a.Source, a.Account, sourceapi.EventBatch{
			IdempotencyKey: id, Items: []sourceapi.EventInput{{PlatformEventID: id, EventType: "feedback", OccurredAtMs: f.now.UnixMilli(), Metadata: json.RawMessage(metadata)}},
		}, f.now.UnixMilli())
		must(t, err)
	}
	calls := 0
	f.svc.ConfigureAI(rec.Features{}, rec.Providers{Learning: feedbackLearningFunc(func(_ context.Context, input rec.FeedbackLearningRequest) (rec.Inference, error) {
		calls++
		if len(input.Evidence) != 2 || input.Evidence[0].ID != "demo:d" || input.Evidence[1].ID != "demo:e" {
			t.Fatalf("feedback attributed to the wrong consumer: %+v", input.Evidence)
		}
		return learnedInterest(input), nil
	})})
	f.now = f.now.Add(6 * time.Second)
	status, err := f.svc.LearnFeedback(f.ctx, principal, a, false)
	must(t, err)
	if calls != 0 || status.Pending != 2 {
		t.Fatalf("other owners counted toward threshold: %+v", status)
	}
	_, err = f.svc.LearnFeedback(f.ctx, principal, a, true)
	must(t, err)
	if calls != 1 {
		t.Fatalf("forced feedback pass calls=%d", calls)
	}
}

type feedbackCommitFailure struct{ rec.Store }
type feedbackCommitFailureTx struct{ rec.Tx }

func (s feedbackCommitFailure) LearningTx(ctx context.Context, fn func(rec.Tx) error) error {
	return s.Store.LearningTx(ctx, func(tx rec.Tx) error { return fn(feedbackCommitFailureTx{tx}) })
}

func (feedbackCommitFailureTx) SaveFeedbackLearning(context.Context, profile.Scope, rec.FeedbackLearningState) error {
	return errors.New("checkpoint write failed")
}

func TestFeedbackLearningProfileAndCursorCommitAtomically(t *testing.T) {
	f := newFixture(t)
	run := feedbackRun(t, f, 1)
	must(t, f.svc.Feedback(f.ctx, principal, a, run.ID, 1, "like"))
	f.svc = rec.New(f.db, feedbackCommitFailure{f.db}, rec.Options{Now: func() time.Time { return f.now }, Providers: rec.Providers{
		Learning: feedbackLearningFunc(func(_ context.Context, input rec.FeedbackLearningRequest) (rec.Inference, error) {
			return learnedInterest(input), nil
		}),
	}})
	status, err := f.svc.LearnFeedback(f.ctx, principal, a, true)
	if err == nil || status.Cursor != 0 || status.Updated {
		t.Fatalf("checkpoint failure accepted: %+v %v", status, err)
	}
	view, err := f.svc.Profile(f.ctx, principal, a)
	must(t, err)
	if slices.ContainsFunc(view.Interests, func(topic profile.Topic) bool { return topic.Name == "本地 ai 部署" }) {
		t.Fatalf("profile escaped rolled-back transaction: %+v", view)
	}
}

func TestFeedbackLearningMergesOldModelReferencesWithNewEvidence(t *testing.T) {
	f := newFixture(t)
	run := feedbackRun(t, f, 1)
	f.event(a, "old-interest", "demo:one", "like")
	f.svc.ConfigureAI(rec.Features{}, rec.Providers{
		Profile: profileFunc(func(_ context.Context, input rec.InferenceRequest) (rec.Inference, error) {
			return rec.Inference{Interests: []profile.InferredInterest{{Name: "本地 ai 部署", Polarity: "prefer", EvidenceIDs: []string{input.Evidence[0].ID}}}}, nil
		}),
		Learning: feedbackLearningFunc(func(_ context.Context, input rec.FeedbackLearningRequest) (rec.Inference, error) {
			if len(input.Evidence) != 1 || input.Evidence[0].ID == "demo:old-interest" ||
				!slices.ContainsFunc(input.Profile.Interests, func(topic profile.Topic) bool { return topic.Name == "本地 ai 部署" }) {
				t.Fatalf("existing profile or incremental boundary lost: %+v", input)
			}
			return learnedInterest(input), nil
		}),
	})
	_, err := f.svc.Rebuild(f.ctx, principal, a, true)
	must(t, err)
	must(t, f.svc.Feedback(f.ctx, principal, a, run.ID, 1, "like"))
	_, err = f.svc.LearnFeedback(f.ctx, principal, a, true)
	must(t, err)
	view, err := f.svc.Profile(f.ctx, principal, a)
	must(t, err)
	if !slices.ContainsFunc(view.Interests, func(topic profile.Topic) bool { return topic.Name == "本地 ai 部署" && topic.Count == 2 }) ||
		!slices.ContainsFunc(view.Awareness, func(item profile.Awareness) bool {
			return item.Topic == "本地 ai 部署" && slices.Contains(item.EvidenceIDs, "demo:old-interest") && len(item.EvidenceIDs) == 2
		}) {
		t.Fatalf("old model reference was replaced or double-counted: %+v", view)
	}
}
