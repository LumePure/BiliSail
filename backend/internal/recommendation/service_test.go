package recommendation_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	rec "github.com/CKopoer/BiliSail/backend/internal/recommendation"
	"github.com/CKopoer/BiliSail/backend/internal/sqlite"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

type fixture struct {
	t    *testing.T
	ctx  context.Context
	path string
	db   *sqlite.Store
	svc  *rec.Service
	now  time.Time
}

var a = profile.Scope{Principal: "owner", Source: "demo", Account: "reader"}
var b = profile.Scope{Principal: "owner", Source: "other", Account: "reader"}
var c = profile.Scope{Principal: "second", Source: "demo", Account: "reader"}
var principal = sourceapi.Principal{ID: "owner", AllowedSources: []string{"demo", "other"}, RecommendationProfile: true}

func newFixture(t *testing.T) *fixture {
	f := &fixture{t: t, ctx: context.Background(), path: filepath.Join(t.TempDir(), "runtime.sqlite"), now: time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)}
	f.open()
	t.Cleanup(func() { f.db.Close() })
	for _, s := range []profile.Scope{a, b, c} {
		_, err := f.db.UpsertCapabilities(f.ctx, "owner", s.Source, sourceapi.Capabilities{SourceVersion: "test", CandidateTypes: []string{"video"}, EventTypes: []string{"watch.completed", "search", "like", "dislike", "unknown"}}, f.now.UnixMilli())
		must(t, err)
		_, err = f.db.UpsertAccount(f.ctx, s.Principal, s.Source, s.Account, "fixture-1", "", f.now.UnixMilli())
		must(t, err)
	}
	return f
}
func (f *fixture) open() {
	var err error
	f.db, err = sqlite.Open(f.path)
	must(f.t, err)
	f.svc = rec.New(f.db, f.db, rec.Options{Now: func() time.Time { return f.now }})
}
func (f *fixture) item(s profile.Scope, id, topic string, age time.Duration, extra string) {
	published := f.now.Add(-age).UnixMilli()
	_, err := f.db.IngestCandidates(f.ctx, s.Principal, s.Source, s.Account, sourceapi.CandidateBatch{IdempotencyKey: id, Items: []sourceapi.CandidateInput{{PlatformItemID: id, Kind: "video", URL: "https://example.test/watch/" + id, Title: id, PublishedAtMs: &published, Metadata: json.RawMessage(fmt.Sprintf(`{"topics":[%q]%s}`, topic, extra))}}}, f.now.UnixMilli())
	must(f.t, err)
}
func (f *fixture) event(s profile.Scope, id, candidate, kind string) {
	_, err := f.db.IngestEvents(f.ctx, s.Principal, s.Source, s.Account, sourceapi.EventBatch{IdempotencyKey: id, Items: []sourceapi.EventInput{{PlatformEventID: id, CandidateID: candidate, EventType: kind, OccurredAtMs: f.now.UnixMilli()}}}, f.now.UnixMilli())
	must(f.t, err)
}
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func code(t *testing.T, err error, want string) {
	t.Helper()
	var e *sourceapi.APIError
	if !errors.As(err, &e) || e.Code != want {
		t.Fatalf("error=%v want %s", err, want)
	}
}

func TestRankedPagesSurviveRestartAndApplyCurrentExclusions(t *testing.T) {
	f := newFixture(t)
	f.item(a, "wood", "woodwork", time.Hour, "")
	f.item(a, "wood2", "woodwork", 2*time.Hour, "")
	f.item(a, "old", "woodwork", time.Hour, `,"validUntilMs":1`)
	f.item(a, "seen", "woodwork", 0, "")
	f.item(a, "ban", "spoilers", 0, "")
	f.item(b, "paper", "origami", time.Hour, "")
	f.item(c, "private", "woodwork", 0, "")
	f.event(a, "watch", "demo:seen", "watch.completed")
	_, err := f.svc.Correct(f.ctx, principal, a, profile.Correction{Topic: "spoilers", Polarity: "avoid"})
	must(t, err)
	_, err = f.svc.Correct(f.ctx, principal, a, profile.Correction{Topic: "woodwork", Polarity: "prefer"})
	must(t, err)
	run, err := f.svc.Start(f.ctx, principal, a, rec.StartInput{Accounts: []rec.Account{{Source: b.Source, Account: b.Account}}})
	must(t, err)
	first, err := f.svc.Page(f.ctx, principal, a, run.ID, "", 1)
	must(t, err)
	if len(first.Items) != 1 || first.Items[0].Candidate.CandidateID != "demo:wood" || first.NextCursor == "" || len(first.Items[0].Reasons) == 0 {
		t.Fatalf("first: %+v", first)
	}
	second, err := f.svc.Page(f.ctx, principal, a, run.ID, first.NextCursor, 1)
	must(t, err)
	if len(second.Items) != 1 || second.Items[0].Candidate.CandidateID != "other:paper" {
		t.Fatalf("diversity: %+v", second)
	}
	must(t, f.db.Close())
	f.open()
	again, err := f.svc.Page(f.ctx, principal, a, run.ID, first.NextCursor, 1)
	must(t, err)
	if len(again.Items) != 1 || again.Items[0].Rank != second.Items[0].Rank || again.NextCursor != second.NextCursor {
		t.Fatalf("cursor changed: %+v", again)
	}
	_, err = f.svc.Correct(f.ctx, principal, b, profile.Correction{Topic: "origami", Polarity: "avoid"})
	must(t, err)
	last, err := f.svc.Page(f.ctx, principal, a, run.ID, first.NextCursor, 10)
	must(t, err)
	if len(last.Items) != 1 || last.Items[0].Candidate.CandidateID != "demo:wood2" || last.NextCursor != "" {
		t.Fatalf("tail: %+v", last)
	}
	_, err = f.svc.Page(f.ctx, sourceapi.Principal{ID: "second", AllowedSources: []string{"demo", "other"}, RecommendationProfile: true}, c, run.ID, "", 10)
	code(t, err, "run_not_found")
	_, err = f.svc.Page(f.ctx, sourceapi.Principal{ID: "owner", AllowedSources: []string{"demo"}, RecommendationProfile: true}, a, run.ID, "", 10)
	code(t, err, "source_scope_denied")
	otherRun, err := f.svc.Start(f.ctx, sourceapi.Principal{ID: "second", AllowedSources: []string{"demo"}, RecommendationProfile: true}, c, rec.StartInput{})
	must(t, err)
	otherPage, err := f.svc.Page(f.ctx, sourceapi.Principal{ID: "second", AllowedSources: []string{"demo"}, RecommendationProfile: true}, c, otherRun.ID, "", 10)
	must(t, err)
	if len(otherPage.Items) != 1 || otherPage.Items[0].Candidate.CandidateID != "demo:private" {
		t.Fatalf("crossed principal: %+v", otherPage)
	}
}

func TestConfirmedImpressionAndReversibleFeedback(t *testing.T) {
	f := newFixture(t)
	f.item(a, "item", "wood", 0, "")
	run, err := f.svc.Start(f.ctx, principal, a, rec.StartInput{})
	must(t, err)
	history, err := f.svc.History(f.ctx, principal, a, run.ID, 0, 10)
	must(t, err)
	if len(history) != 1 || history[0].ImpressedAtMs != 0 {
		t.Fatalf("selection counted as exposure: %+v", history)
	}
	must(t, f.svc.Impress(f.ctx, principal, a, run.ID, []int{1, 1}))
	must(t, f.svc.Feedback(f.ctx, principal, a, run.ID, 1, "dislike"))
	must(t, f.svc.Feedback(f.ctx, principal, a, run.ID, 1, "dislike"))
	notShown, err := f.svc.Page(f.ctx, principal, a, run.ID, "", 10)
	must(t, err)
	if len(notShown.Items) != 0 {
		t.Fatal("disliked item survived cursor")
	}
	view, err := f.svc.Profile(f.ctx, principal, a)
	must(t, err)
	if len(view.Interests) != 1 || view.Interests[0].Polarity != "avoid" || view.Interests[0].Count != 1 {
		t.Fatalf("evidence: %+v", view)
	}
	must(t, f.db.Close())
	f.open()
	must(t, f.svc.Feedback(f.ctx, principal, a, run.ID, 1, ""))
	shown, err := f.svc.Page(f.ctx, principal, a, run.ID, "", 10)
	must(t, err)
	if len(shown.Items) != 1 {
		t.Fatal("feedback retraction did not restore current run")
	}
	history, err = f.svc.History(f.ctx, principal, a, run.ID, 0, 10)
	must(t, err)
	if history[0].ImpressedAtMs != f.now.UnixMilli() || history[0].Feedback != "" {
		t.Fatalf("history: %+v", history)
	}
	otherRun, err := f.svc.Start(f.ctx, principal, a, rec.StartInput{})
	must(t, err)
	next, err := f.svc.Page(f.ctx, principal, a, otherRun.ID, "", 10)
	must(t, err)
	if len(next.Items) != 0 {
		t.Fatal("recent impression appeared in new run")
	}
}

func TestProfileSourceReplayDecayRestoreAndCorrection(t *testing.T) {
	f := newFixture(t)
	f.item(a, "seen", "craft", 0, "")
	for i := range 5 {
		f.event(a, fmt.Sprint(i), "demo:seen", "watch.completed")
	}
	view, err := f.svc.Profile(f.ctx, principal, a)
	must(t, err)
	if len(view.Interests) != 1 || view.Interests[0].State != "active" || view.Interests[0].Count != 5 || len(view.Awareness) == 0 || len(view.Insights) == 0 {
		t.Fatalf("active: %+v", view)
	}
	f.now = f.now.Add(35 * 24 * time.Hour)
	view, err = f.svc.Profile(f.ctx, principal, a)
	must(t, err)
	if view.Interests[0].State != "decaying" {
		t.Fatalf("decay: %+v", view.Interests)
	}
	f.now = f.now.Add(35 * 24 * time.Hour)
	view, err = f.svc.Profile(f.ctx, principal, a)
	must(t, err)
	if view.Interests[0].State != "archived" {
		t.Fatalf("archive: %+v", view.Interests)
	}
	f.event(a, "new", "demo:seen", "like")
	view, err = f.svc.Profile(f.ctx, principal, a)
	must(t, err)
	if view.Interests[0].State != "active" {
		t.Fatalf("restored: %+v", view.Interests)
	}
	_, err = f.svc.Correct(f.ctx, principal, a, profile.Correction{Topic: "craft", Polarity: "avoid"})
	must(t, err)
	core := profile.Core{Traits: []string{"creator"}}
	values := profile.Values{Principles: []string{"craftsmanship"}}
	roles := profile.Roles{CurrentPhase: "learning"}
	surface := profile.Surface{CognitiveStyle: []string{"visual"}}
	prefs := profile.Preferences{Exploration: 0.8, PreferredDuration: "short"}
	_, err = f.svc.Edit(f.ctx, principal, a, profile.Edit{Core: &core, Values: &values, Roles: &roles, Surface: &surface, Preferences: &prefs})
	must(t, err)
	must(t, f.db.Close())
	f.open()
	view, err = f.svc.Rebuild(f.ctx, principal, a, false)
	must(t, err)
	if view.Interests[0].Polarity != "avoid" || !view.Interests[0].Manual || view.Interests[0].Count != 6 || view.Core.Traits[0] != "creator" || view.Values.Principles[0] != "craftsmanship" || view.Roles.CurrentPhase != "learning" || view.Surface.CognitiveStyle[0] != "visual" || view.Preferences.Exploration != 0.8 {
		t.Fatalf("rebuild: %+v", view)
	}
	evidence, err := f.svc.Evidence(f.ctx, principal, a, 0, 20)
	must(t, err)
	if len(evidence) != 6 {
		t.Fatalf("ledger: %+v", evidence)
	}
	must(t, f.svc.RetractEvent(f.ctx, principal, a, evidence[0].Sequence))
	view, err = f.svc.Rebuild(f.ctx, principal, a, false)
	must(t, err)
	if view.Interests[0].Count != 5 || view.Interests[0].Polarity != "avoid" {
		t.Fatalf("retraction: %+v", view)
	}
}

func TestProbeDeferConfirmRejectAndRestore(t *testing.T) {
	f := newFixture(t)
	p, err := f.svc.Propose(f.ctx, principal, a, "woodwork", "interest")
	must(t, err)
	view, err := f.svc.ProbeAction(f.ctx, principal, a, p.ID, "defer")
	must(t, err)
	if view.Probes[0].Status != "deferred" || len(view.Interests) != 0 {
		t.Fatalf("deferred: %+v", view)
	}
	f.now = f.now.Add(7 * 24 * time.Hour)
	view, err = f.svc.Profile(f.ctx, principal, a)
	must(t, err)
	if view.Probes[0].Status != "active" {
		t.Fatalf("reactivation: %+v", view.Probes)
	}
	view, err = f.svc.ProbeAction(f.ctx, principal, a, p.ID, "confirm")
	must(t, err)
	if view.Probes[0].Status != "confirmed" || view.Interests[0].Polarity != "prefer" || !view.Interests[0].Manual {
		t.Fatalf("confirmed: %+v", view)
	}
	p, err = f.svc.Propose(f.ctx, principal, a, "spoilers", "avoidance")
	must(t, err)
	_, err = f.svc.ProbeAction(f.ctx, principal, a, p.ID, "reject")
	must(t, err)
	_, err = f.svc.Propose(f.ctx, principal, a, "spoilers", "avoidance")
	code(t, err, "probe_exists")
	view, err = f.svc.ProbeAction(f.ctx, principal, a, p.ID, "restore")
	must(t, err)
	if view.Probes[1].Status != "active" {
		t.Fatalf("restored: %+v", view.Probes)
	}
	view, err = f.svc.ProbeAction(f.ctx, principal, a, p.ID, "confirm")
	must(t, err)
	for _, topic := range view.Interests {
		if topic.Name == "spoilers" && topic.Polarity == "avoid" && topic.Manual {
			return
		}
	}
	t.Fatalf("confirmed avoidance missing: %+v", view.Interests)
}

func TestProviderUnavailableDoesNotCreateRun(t *testing.T) {
	f := newFixture(t)
	f.svc = rec.New(f.db, f.db, rec.Options{Features: rec.Features{DirectorMode: "shadow", DirectorStrategy: "agent_only"}})
	_, err := f.svc.Start(f.ctx, principal, a, rec.StartInput{})
	code(t, err, "provider_unavailable")
	runs, err := f.svc.Runs(f.ctx, principal, a, "", 10)
	must(t, err)
	if len(runs) != 0 {
		t.Fatalf("published a run without provider: %v", runs)
	}
	_, err = f.svc.Rebuild(f.ctx, principal, a, true)
	code(t, err, "provider_unavailable")
}
