package recommendation_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	rec "github.com/CKopoer/BiliSail/backend/internal/recommendation"
)

func TestProbeBehavioralPromotionIsReversible(t *testing.T) {
	f := newFixture(t)
	p, err := f.svc.Propose(f.ctx, principal, a, "craft", "interest")
	must(t, err)
	f.now = f.now.Add(time.Hour)
	for _, id := range []string{"one", "two", "three"} {
		f.item(a, id, "craft", 0, "")
		f.event(a, "watch-"+id, "demo:"+id, "watch.completed")
	}
	v, err := f.svc.Profile(f.ctx, principal, a)
	must(t, err)
	if v.Probes[0].ID != p.ID || v.Probes[0].Status != "promoted" || len(v.Probes[0].EvidenceIDs) != 3 || v.Interests[0].Manual {
		t.Fatalf("promotion is not evidence-backed and soft: %+v", v)
	}
	evidence, err := f.svc.Evidence(f.ctx, principal, a, 0, 10)
	must(t, err)
	must(t, f.svc.RetractEvent(f.ctx, principal, a, evidence[0].Sequence))
	v, err = f.svc.Profile(f.ctx, principal, a)
	must(t, err)
	if v.Probes[0].Status != "active" || len(v.Probes[0].EvidenceIDs) != 2 {
		t.Fatalf("retracted evidence still promotes the probe: %+v", v.Probes)
	}
}

func TestSurpriseUsesNoveltyAndRespectsOptOut(t *testing.T) {
	f := newFixture(t)
	f.item(a, "familiar", "woodwork", 0, "")
	f.item(a, "novel", "origami", 0, "")
	f.item(a, "blocked", "spoilers", 0, "")
	for _, c := range []profile.Correction{{Topic: "woodwork", Polarity: "prefer"}, {Topic: "spoilers", Polarity: "avoid"}} {
		_, err := f.svc.Correct(f.ctx, principal, a, c)
		must(t, err)
	}
	start := func() []rec.Entry {
		run, err := f.svc.Start(f.ctx, principal, a, rec.StartInput{Mode: "surprise"})
		must(t, err)
		page, err := f.svc.Page(f.ctx, principal, a, run.ID, "", 10)
		must(t, err)
		return page.Items
	}
	items := start()
	if len(items) != 1 || items[0].Candidate.CandidateID != "demo:novel" ||
		!slices.ContainsFunc(items[0].Reasons, func(r rec.Reason) bool { return r.Code == "exploration" }) {
		t.Fatalf("surprise: %+v", items)
	}
	_, err := f.svc.Edit(f.ctx, principal, a, profile.Edit{Preferences: &profile.Preferences{Exploration: 0}})
	must(t, err)
	if items := start(); len(items) != 0 {
		t.Fatalf("opted-out surprise: %+v", items)
	}
}

type profileFunc func(context.Context, rec.InferenceRequest) (rec.Inference, error)

func (f profileFunc) Infer(ctx context.Context, input rec.InferenceRequest) (rec.Inference, error) {
	return f(ctx, input)
}

func TestModelLayersExposeEvidenceAndExpireWhenRetracted(t *testing.T) {
	f := newFixture(t)
	f.item(a, "watched", "craft", 0, "")
	f.event(a, "watch", "demo:watched", "watch.completed")
	model := profileFunc(func(_ context.Context, input rec.InferenceRequest) (rec.Inference, error) {
		if input.Scope != a || len(input.Evidence) != 1 || input.Evidence[0].ID != "demo:watch" {
			t.Fatalf("model input: %+v", input)
		}
		return rec.Inference{Layers: profile.Edit{Core: &profile.Core{Portrait: "Observed craft viewing"}, Values: &profile.Values{Principles: []string{"handmade work"}}},
			EvidenceIDs: map[string][]string{"core": {"demo:watch"}, "values": {"demo:watch"}}}, nil
	})
	f.svc = rec.New(f.db, f.db, rec.Options{Now: func() time.Time { return f.now }, Providers: rec.Providers{Profile: model}})
	_, err := f.svc.Edit(f.ctx, principal, a, profile.Edit{Core: &profile.Core{Portrait: "My words"}})
	must(t, err)
	v, err := f.svc.Rebuild(f.ctx, principal, a, true)
	must(t, err)
	if v.Core.Portrait != "My words" || len(v.LayerEvidence["core"]) != 0 || !slices.Equal(v.LayerEvidence["values"], []string{"demo:watch"}) {
		t.Fatalf("provenance: %+v", v)
	}
	facts, err := f.svc.Evidence(f.ctx, principal, a, 0, 10)
	must(t, err)
	must(t, f.svc.RetractEvent(f.ctx, principal, a, facts[0].Sequence))
	v, err = f.svc.Profile(f.ctx, principal, a)
	must(t, err)
	if v.Core.Portrait != "My words" || len(v.Values.Principles) != 0 || len(v.LayerEvidence) != 0 {
		t.Fatalf("retracted evidence still drives model claims: %+v", v)
	}
}

type directorFunc func(context.Context, rec.DirectorRequest) ([]string, error)

func (f directorFunc) Order(ctx context.Context, input rec.DirectorRequest) ([]string, error) {
	return f(ctx, input)
}

func TestDirectorRolloutAndIndependentJev(t *testing.T) {
	f := newFixture(t)
	f.item(a, "one", "craft", 0, "")
	f.item(a, "two", "craft", time.Hour, "")
	agent := directorFunc(func(_ context.Context, r rec.DirectorRequest) ([]string, error) {
		if r.Scope != a || r.Stage != "agent_only" {
			t.Fatalf("agent input: %+v", r)
		}
		return []string{"demo:two", "demo:one"}, nil
	})
	jev := directorFunc(func(_ context.Context, r rec.DirectorRequest) ([]string, error) {
		if r.Stage != "decision" {
			t.Fatalf("Jev input: %+v", r)
		}
		return []string{"demo:two", "demo:one"}, nil
	})
	for _, tc := range []struct {
		mode     string
		jev      bool
		first    string
		shadow   bool
		decision bool
	}{
		{"shadow", false, "demo:one", true, false}, {"enforce", false, "demo:two", false, false}, {"off", true, "demo:one", false, true},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			f.svc = rec.New(f.db, f.db, rec.Options{Features: rec.Features{DirectorMode: tc.mode, DirectorStrategy: "agent_only", Jev: tc.jev},
				Providers: rec.Providers{Agent: agent, Jev: jev}, Now: func() time.Time { return f.now }})
			run, err := f.svc.Start(f.ctx, principal, a, rec.StartInput{})
			must(t, err)
			page, err := f.svc.Page(f.ctx, principal, a, run.ID, "", 10)
			must(t, err)
			if len(page.Items) != 2 || page.Items[0].Candidate.CandidateID != tc.first ||
				(len(run.ShadowOrder) > 0) != tc.shadow || (len(run.DecisionOrder) > 0) != tc.decision {
				t.Fatalf("run=%+v page=%+v", run, page)
			}
		})
	}
}
func TestConcurrentProfileConsumptionAppliesEventsOnce(t *testing.T) {
	f := newFixture(t)
	f.item(a, "seen", "craft", 0, "")
	f.event(a, "event", "demo:seen", "watch.completed")
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			v, err := f.svc.Profile(f.ctx, principal, a)
			if err != nil || len(v.Interests) != 1 || v.Interests[0].Count != 1 {
				t.Errorf("projection=%+v err=%v", v, err)
			}
		})
	}
	wg.Wait()
	facts, err := f.svc.Evidence(f.ctx, principal, a, 0, 10)
	must(t, err)
	if len(facts) != 1 {
		t.Fatalf("duplicate facts: %+v", facts)
	}
}

func TestRecurrentJevConsumesOnlyLegalPairsAndCarriesPrefix(t *testing.T) {
	f := newFixture(t)
	for _, id := range []string{"a", "b", "c", "d", "e"} {
		f.item(a, id, "craft", 0, "")
	}
	var prefixes [][]string
	jev := directorFunc(func(_ context.Context, r rec.DirectorRequest) ([]string, error) {
		if r.Stage != "jev_recurrent" {
			t.Fatalf("unexpected stage %s", r.Stage)
		}
		prefixes = append(prefixes, slices.Clone(r.Prefix))
		result := make([]string, 0, r.Take)
		for i := 0; i < r.Take; i++ {
			result = append(result, r.Items[len(r.Items)-1-i].Candidate.CandidateID)
		}
		return result, nil
	})
	f.svc = rec.New(f.db, f.db, rec.Options{Now: func() time.Time { return f.now },
		Features: rec.Features{DirectorMode: "enforce", DirectorStrategy: "jev_recurrent", Jev: true}, Providers: rec.Providers{Jev: jev}})
	run, err := f.svc.Start(f.ctx, principal, a, rec.StartInput{})
	must(t, err)
	page, err := f.svc.Page(f.ctx, principal, a, run.ID, "", 10)
	must(t, err)
	if len(prefixes) != 3 || len(prefixes[0]) != 0 || !slices.Equal(prefixes[1], []string{"demo:e", "demo:d"}) ||
		len(page.Items) != 5 || page.Items[0].Candidate.CandidateID != "demo:e" {
		t.Fatalf("recurrent prefixes %v, page %+v", prefixes, page)
	}
}
