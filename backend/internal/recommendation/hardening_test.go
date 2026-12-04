package recommendation_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	rec "github.com/CKopoer/BiliSail/backend/internal/recommendation"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

func TestOptOutFiltersExistingSurprisePageWithoutRewritingHistory(t *testing.T) {
	f := newFixture(t)
	f.item(a, "one", "craft", 0, "")
	f.item(a, "two", "science", time.Hour, "")
	run, err := f.svc.Start(f.ctx, principal, a, rec.StartInput{Mode: "surprise"})
	must(t, err)
	first, err := f.svc.Page(f.ctx, principal, a, run.ID, "", 1)
	must(t, err)
	if len(first.Items) != 1 || first.NextCursor == "" {
		t.Fatalf("expected a two-page surprise run: %+v", first)
	}
	_, err = f.svc.Edit(f.ctx, principal, a, profile.Edit{Preferences: &profile.Preferences{Exploration: 0}})
	must(t, err)
	tail, err := f.svc.Page(f.ctx, principal, a, run.ID, first.NextCursor, 1)
	must(t, err)
	if len(tail.Items) != 0 || tail.NextCursor != "" {
		t.Fatalf("surprise continued after opt-out: %+v", tail)
	}
	history, err := f.svc.History(f.ctx, principal, a, run.ID, 0, 10)
	must(t, err)
	if len(history) != 2 || history[0].Rank != 1 || history[1].Rank != 2 {
		t.Fatalf("opt-out rewrote history: %+v", history)
	}
}

func TestOptOutSkipsExplorationSlotsInRankedRun(t *testing.T) {
	f := newFixture(t)
	for _, id := range []string{"one", "two", "three", "four", "five", "six"} {
		f.item(a, id, id, 0, "")
	}
	run, err := f.svc.Start(f.ctx, principal, a, rec.StartInput{})
	must(t, err)
	first, err := f.svc.Page(f.ctx, principal, a, run.ID, "", 4)
	must(t, err)
	history, err := f.svc.History(f.ctx, principal, a, run.ID, 4, 2)
	must(t, err)
	if len(first.Items) != 4 || first.NextCursor == "" || len(history) != 2 ||
		!slices.ContainsFunc(history[0].Reasons, func(r rec.Reason) bool { return r.Code == "exploration" }) {
		t.Fatalf("expected rank 5 to be exploratory: first=%+v tail=%+v", first, history)
	}
	_, err = f.svc.Edit(f.ctx, principal, a, profile.Edit{Preferences: &profile.Preferences{Exploration: 0}})
	must(t, err)
	tail, err := f.svc.Page(f.ctx, principal, a, run.ID, first.NextCursor, 2)
	must(t, err)
	if len(tail.Items) != 1 || tail.Items[0].Rank != 6 {
		t.Fatalf("expected only original rank 6 after opt-out: %+v", tail)
	}
}

type signalFunc func(context.Context, profile.Scope, []rec.Entry) (map[string]float64, error)

func (f signalFunc) Score(ctx context.Context, scope profile.Scope, entries []rec.Entry) (map[string]float64, error) {
	return f(ctx, scope, entries)
}

func TestObservationalProviderFailuresPersistBaseline(t *testing.T) {
	f := newFixture(t)
	f.item(a, "one", "craft", 0, "")
	f.item(a, "two", "other", time.Hour, "")
	base, err := f.svc.Start(f.ctx, principal, a, rec.StartInput{})
	must(t, err)
	want, err := f.svc.History(f.ctx, principal, a, base.ID, 0, 10)
	must(t, err)
	failing := directorFunc(func(context.Context, rec.DirectorRequest) ([]string, error) {
		return nil, errors.New("private provider details")
	})
	invalid := directorFunc(func(context.Context, rec.DirectorRequest) ([]string, error) {
		return []string{"demo:two", "demo:two"}, nil
	})
	boost := signalFunc(func(context.Context, profile.Scope, []rec.Entry) (map[string]float64, error) {
		return map[string]float64{"demo:two": 1}, nil
	})
	invalidSignal := signalFunc(func(context.Context, profile.Scope, []rec.Entry) (map[string]float64, error) {
		return map[string]float64{"demo:unknown": 1}, nil
	})
	for _, tc := range []struct {
		name, want string
		features   rec.Features
		providers  rec.Providers
	}{
		{"shadow-error-after-signals", "provider_failed", rec.Features{DirectorMode: "shadow", DirectorStrategy: "agent_only", Cover: true}, rec.Providers{Agent: failing, Cover: boost}},
		{"shadow-invalid-order", "invalid_provider_result", rec.Features{DirectorMode: "shadow", DirectorStrategy: "agent_only"}, rec.Providers{Agent: invalid}},
		{"control-invalid-order", "invalid_provider_result", rec.Features{DirectorMode: "off", Jev: true}, rec.Providers{Jev: invalid}},
		{"control-invalid-signal", "invalid_provider_result", rec.Features{DirectorMode: "off", Cover: true, Keyframes: true}, rec.Providers{Cover: boost, Keyframes: invalidSignal}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := rec.New(f.db, f.db, rec.Options{Now: func() time.Time { return f.now }, Features: tc.features, Providers: tc.providers})
			run, err := svc.Start(f.ctx, principal, a, rec.StartInput{IdempotencyKey: tc.name})
			must(t, err)
			got, err := svc.History(f.ctx, principal, a, run.ID, 0, 10)
			must(t, err)
			if !reflect.DeepEqual(want, got) {
				t.Fatalf("a failed provider changed the baseline: want %+v got %+v", want, got)
			}
			replay, err := svc.Start(f.ctx, principal, a, rec.StartInput{IdempotencyKey: tc.name})
			must(t, err)
			if !replay.Replayed || replay.ID != run.ID || len(replay.ShadowOrder) != 0 ||
				len(replay.DecisionOrder) != 0 || replay.ShadowError != tc.want {
				t.Fatalf("degradation not recorded without partial orders: %+v", replay)
			}
		})
	}
}

func TestProviderCancellationDoesNotCommitRun(t *testing.T) {
	for _, name := range []string{"request", "provider"} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.item(a, "one", "craft", 0, "")
			ctx, cancel := context.WithCancel(f.ctx)
			defer cancel()
			agent := directorFunc(func(context.Context, rec.DirectorRequest) ([]string, error) {
				if name == "provider" {
					return nil, context.Canceled
				}
				cancel()
				return []string{"demo:one"}, nil
			})
			f.svc = rec.New(f.db, f.db, rec.Options{Features: rec.Features{DirectorMode: "shadow", DirectorStrategy: "agent_only"}, Providers: rec.Providers{Agent: agent}})
			_, err := f.svc.Start(ctx, principal, a, rec.StartInput{IdempotencyKey: "cancelled"})
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("cancellation was reported as %v", err)
			}
			runs, err := f.svc.Runs(f.ctx, principal, a, "", 10)
			must(t, err)
			if len(runs) != 0 {
				t.Fatalf("cancelled request committed %+v", runs)
			}
		})
	}
}

func TestEnforceRejectsInvalidOrderWithoutCommitting(t *testing.T) {
	f := newFixture(t)
	f.item(a, "one", "craft", 0, "")
	agent := directorFunc(func(context.Context, rec.DirectorRequest) ([]string, error) {
		return []string{"demo:unselected"}, nil
	})
	f.svc = rec.New(f.db, f.db, rec.Options{Features: rec.Features{DirectorMode: "enforce", DirectorStrategy: "agent_only"}, Providers: rec.Providers{Agent: agent}})
	_, err := f.svc.Start(f.ctx, principal, a, rec.StartInput{})
	code(t, err, "invalid_provider_result")
	runs, err := f.svc.Runs(f.ctx, principal, a, "", 10)
	must(t, err)
	if len(runs) != 0 {
		t.Fatalf("enforce committed an invalid order: %+v", runs)
	}
}

func TestSourcePermissionAloneCannotReadOrWriteProfile(t *testing.T) {
	f := newFixture(t)
	sourceOnly := sourceapi.Principal{ID: a.Principal, AllowedSources: []string{a.Source}}
	_, err := f.svc.Profile(f.ctx, sourceOnly, a)
	code(t, err, "recommendation_profile_denied")
	_, err = f.svc.Edit(f.ctx, sourceOnly, a, profile.Edit{Core: &profile.Core{Portrait: "unauthorized"}})
	code(t, err, "recommendation_profile_denied")
	_, err = f.svc.Start(f.ctx, sourceOnly, a, rec.StartInput{})
	code(t, err, "recommendation_profile_denied")
}
