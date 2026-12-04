package recommendation_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	rec "github.com/CKopoer/BiliSail/backend/internal/recommendation"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

func TestCompletedWatchChangesNextRunAndRetractionRemovesIt(t *testing.T) {
	f := newFixture(t)
	f.item(a, "fresh", "games", 0, "")
	f.item(a, "target", "woodwork", 2*24*time.Hour, "")
	f.item(a, "example", "woodwork", 7*24*time.Hour, `,"validUntilMs":1`)
	first := func() string {
		run, err := f.svc.Start(f.ctx, principal, a, rec.StartInput{})
		must(t, err)
		page, err := f.svc.Page(f.ctx, principal, a, run.ID, "", 1)
		must(t, err)
		if len(page.Items) != 1 {
			t.Fatalf("recommendation missing: %+v", page)
		}
		return page.Items[0].Candidate.CandidateID
	}
	if got := first(); got != "demo:fresh" {
		t.Fatalf("before learning: %s", got)
	}
	f.event(a, "completed", "demo:example", "watch.completed")
	if got := first(); got != "demo:target" {
		t.Fatalf("after learning: %s", got)
	}
	facts, err := f.svc.Evidence(f.ctx, principal, a, 0, 10)
	must(t, err)
	must(t, f.svc.RetractEvent(f.ctx, principal, a, facts[0].Sequence))
	if got := first(); got != "demo:fresh" {
		t.Fatalf("after retraction: %s", got)
	}
}

func TestGenerateProbesFromObservedTopicsAndCandidateAdjacency(t *testing.T) {
	f := newFixture(t)
	f.item(a, "anchor", "woodwork", 0, "")
	f.event(a, "watch", "demo:anchor", "watch.completed")
	f.item(a, "candidate", "woodwork", 0, `,"tags":["toolmaking"]`)
	for _, id := range []string{"bad-one", "bad-two"} {
		f.item(a, id, "spoilers", 0, "")
		f.event(a, id, "demo:"+id, "dislike")
	}
	v, err := f.svc.GenerateProbes(f.ctx, principal, a)
	must(t, err)
	if len(v.Probes) != 2 || v.Probes[0].Topic != "toolmaking" || v.Probes[0].Kind != "interest" ||
		len(v.Probes[0].EvidenceIDs) != 1 || v.Probes[1].Topic != "spoilers" || v.Probes[1].Kind != "avoidance" ||
		len(v.Probes[1].EvidenceIDs) != 2 {
		t.Fatalf("generated probes: %+v", v.Probes)
	}
	v, err = f.svc.GenerateProbes(f.ctx, principal, a)
	must(t, err)
	if len(v.Probes) != 2 {
		t.Fatalf("duplicate probes: %+v", v.Probes)
	}
	for _, topic := range v.Interests {
		if topic.Manual {
			t.Fatalf("proposal applied a manual verdict: %+v", topic)
		}
	}
}

type brokenSource struct {
	rec.Sources
	blocked string
}

func (s brokenSource) SourceCandidate(ctx context.Context, scope profile.Scope, id string) (sourceapi.Candidate, error) {
	if id == s.blocked {
		return sourceapi.Candidate{}, sourceapi.Error(503, "fixture_read_failed", "fixture temporarily unavailable")
	}
	return s.Sources.SourceCandidate(ctx, scope, id)
}
func TestSourcePageFailureLeavesCursorAndFactsRecoverable(t *testing.T) {
	f := newFixture(t)
	f.item(a, "one", "craft", 0, "")
	f.item(a, "two", "craft", 0, "")
	f.event(a, "event1", "demo:one", "watch.completed")
	f.event(a, "event2", "demo:two", "watch.completed")
	bad := rec.New(brokenSource{f.db, "demo:two"}, f.db, rec.Options{Now: func() time.Time { return f.now }})
	_, err := bad.Profile(f.ctx, principal, a)
	code(t, err, "fixture_read_failed")
	must(t, f.db.LearningTx(f.ctx, func(tx rec.Tx) error {
		_, cursor, err := tx.LoadProfile(f.ctx, a)
		must(t, err)
		evidence, err := tx.Evidence(f.ctx, a, 0, 10)
		must(t, err)
		if cursor != 0 || len(evidence) != 0 {
			t.Fatalf("partial source page committed: cursor=%d evidence=%+v", cursor, evidence)
		}
		return nil
	}))
	v, err := f.svc.Profile(f.ctx, principal, a)
	must(t, err)
	if v.SourceCursor <= 0 || v.Interests[0].Count != 2 {
		t.Fatalf("recovery: %+v", v)
	}
}

func TestWatchedIdentityRemainsSeenButOldEvergreenContentIsEligible(t *testing.T) {
	f := newFixture(t)
	f.item(a, "watched", "craft", 0, "")
	f.event(a, "watch", "demo:watched", "watch.completed")
	f.now = f.now.Add(180 * 24 * time.Hour)
	f.item(a, "evergreen", "woodwork", 180*24*time.Hour, `,"temporalClass":"evergreen"`)
	f.item(a, "outdated", "news", 5*24*time.Hour, `,"temporalClass":"breaking","temporalConfidence":0.9`)
	f.item(a, "uncertain", "news", 5*24*time.Hour, `,"temporalClass":"breaking","temporalConfidence":0.2`)
	f.item(a, "old-hook", "woodwork", 0, `,"temporalState":"expired","temporalScope":"hook","validUntilMs":1`)
	run, err := f.svc.Start(f.ctx, principal, a, rec.StartInput{})
	must(t, err)
	page, err := f.svc.Page(f.ctx, principal, a, run.ID, "", 10)
	must(t, err)
	got := map[string]bool{}
	for _, e := range page.Items {
		got[e.Candidate.CandidateID] = true
	}
	if len(got) != 3 || !got["demo:evergreen"] || !got["demo:uncertain"] || !got["demo:old-hook"] {
		t.Fatalf("temporal gates: %+v", got)
	}
}

func TestNormalizedInteractionLearnsAndRetractionCancelsPriorLike(t *testing.T) {
	f := newFixture(t)
	f.item(a, "item", "craft", 0, "")
	_, err := f.db.UpsertCapabilities(f.ctx, "owner", a.Source, sourceapi.Capabilities{SourceVersion: "test", CandidateTypes: []string{"video"}, EventTypes: []string{"interaction", "watch", "feedback"}}, f.now.UnixMilli())
	must(t, err)
	add := func(id, kind, metadata string) {
		_, err := f.db.IngestEvents(f.ctx, a.Principal, a.Source, a.Account, sourceapi.EventBatch{IdempotencyKey: id, Items: []sourceapi.EventInput{{
			PlatformEventID: id, EventType: kind, OccurredAtMs: f.now.UnixMilli(), Metadata: json.RawMessage(metadata),
		}}}, f.now.UnixMilli())
		must(t, err)
	}
	add("opened", "interaction", `{"action":"view","platformItemId":"item"}`)
	initial, err := f.svc.Start(f.ctx, principal, a, rec.StartInput{})
	must(t, err)
	if initial.Count != 1 {
		t.Fatal("opening a page must not mark it watched")
	}
	add("like", "interaction", `{"action":"like","platformItemId":"item"}`)
	v, err := f.svc.Profile(f.ctx, principal, a)
	must(t, err)
	if len(v.Interests) != 1 || v.Interests[0].Polarity != "prefer" || v.Interests[0].Count != 2 {
		t.Fatalf("normalized like: %+v", v)
	}
	f.now = f.now.Add(time.Second)
	add("unlike", "interaction", `{"action":"feedback","feedbackType":"retraction","retractedAction":"like","platformItemId":"item"}`)
	v, err = f.svc.Profile(f.ctx, principal, a)
	must(t, err)
	if len(v.Interests) != 1 || v.Interests[0].Count != 1 {
		t.Fatalf("unlike was ignored: %+v", v.Interests)
	}
	add("watch", "interaction", `{"action":"click","platformItemId":"item","watchSeconds":90,"videoDurationSeconds":100}`)
	v, err = f.svc.Profile(f.ctx, principal, a)
	must(t, err)
	run, err := f.svc.Start(f.ctx, principal, a, rec.StartInput{})
	must(t, err)
	if len(v.Interests) != 1 || v.Interests[0].Count != 2 || run.Count != 0 {
		t.Fatalf("watch did not learn and exclude: %+v %+v", v, run)
	}
}

func TestContentFeedbackEventUsesUpstreamFeedbackMetadata(t *testing.T) {
	f := newFixture(t)
	f.item(a, "item", "craft", 0, "")
	_, err := f.db.UpsertCapabilities(f.ctx, "owner", a.Source, sourceapi.Capabilities{
		SourceVersion: "test", CandidateTypes: []string{"video"}, EventTypes: []string{"feedback"},
	}, f.now.UnixMilli())
	must(t, err)
	add := func(id, metadata string) {
		t.Helper()
		_, err := f.db.IngestEvents(f.ctx, a.Principal, a.Source, a.Account, sourceapi.EventBatch{
			IdempotencyKey: id,
			Items: []sourceapi.EventInput{{
				PlatformEventID: id, CandidateID: "demo:item", EventType: "feedback",
				OccurredAtMs: f.now.UnixMilli(), Metadata: json.RawMessage(metadata),
			}},
		}, f.now.UnixMilli())
		must(t, err)
	}

	add("legacy-like", `{"feedback_type":"like"}`)
	view, err := f.svc.Profile(f.ctx, principal, a)
	must(t, err)
	if len(view.Interests) != 1 || view.Interests[0].Polarity != "prefer" || view.Interests[0].Count != 1 {
		t.Fatalf("upstream like feedback was not projected: %+v", view.Interests)
	}

	add("legacy-dismiss", `{"feedback_type":"dismiss"}`)
	view, err = f.svc.Profile(f.ctx, principal, a)
	must(t, err)
	if len(view.Interests) != 1 || view.Interests[0].Count != 1 {
		t.Fatalf("soft dismissal changed the long-term profile: %+v", view.Interests)
	}

	add("legacy-retraction", `{"feedback_type":"retraction","retracted_action":"like"}`)
	view, err = f.svc.Profile(f.ctx, principal, a)
	must(t, err)
	if len(view.Interests) != 0 {
		t.Fatalf("upstream feedback retraction kept its old profile influence: %+v", view.Interests)
	}
}

func TestDiscoveryHintsRespectCorrectionAndExplorationOptOut(t *testing.T) {
	f := newFixture(t)
	f.item(a, "seen", "woodwork", 0, "")
	f.event(a, "watched", "demo:seen", "watch.completed")
	_, err := f.svc.Correct(f.ctx, principal, a, profile.Correction{Topic: "spoilers", Polarity: "avoid"})
	must(t, err)
	_, err = f.svc.Propose(f.ctx, principal, a, "origami", "interest")
	must(t, err)
	hints, err := f.svc.Discovery(f.ctx, principal, a)
	must(t, err)
	if !slices.Equal(hints.Keywords, []string{"woodwork"}) || !slices.Equal(hints.Related, []string{"demo:seen"}) ||
		!slices.Equal(hints.Explore, []string{"origami"}) || !slices.Equal(hints.Avoid, []string{"spoilers"}) {
		t.Fatalf("hints: %+v", hints)
	}
	_, err = f.svc.Edit(f.ctx, principal, a, profile.Edit{Preferences: &profile.Preferences{Exploration: 0}})
	must(t, err)
	hints, err = f.svc.Discovery(f.ctx, principal, a)
	must(t, err)
	if len(hints.Explore) > 0 {
		t.Fatalf("exploration opted out: %+v", hints)
	}
}

func TestRunRequestKeyRecoversTheSameSnapshot(t *testing.T) {
	f := newFixture(t)
	f.item(a, "first", "craft", 0, "")
	input := rec.StartInput{IdempotencyKey: "feed-page-1"}
	run, err := f.svc.Start(f.ctx, principal, a, input)
	must(t, err)
	must(t, f.db.Close())
	f.open()
	f.item(a, "second", "games", 0, "")
	replayed, err := f.svc.Start(f.ctx, principal, a, input)
	must(t, err)
	if replayed.ID != run.ID || replayed.Count != 1 || !replayed.Replayed {
		t.Fatalf("replay=%+v original=%+v", replayed, run)
	}
	input.Mode = "surprise"
	_, err = f.svc.Start(f.ctx, principal, a, input)
	code(t, err, "idempotency_conflict")
	runs, err := f.svc.Runs(f.ctx, principal, a, "", 10)
	must(t, err)
	if len(runs) != 1 {
		t.Fatalf("retry wrote a second run: %+v", runs)
	}
}
