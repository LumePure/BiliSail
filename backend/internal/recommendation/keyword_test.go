package recommendation_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	rec "github.com/CKopoer/BiliSail/backend/internal/recommendation"
)

type keywordFixturePlanner struct {
	requests []rec.KeywordRequest
	plan     rec.KeywordPlan
	err      error
	private  bool
}

func (p *keywordFixturePlanner) CacheKey(profile.View) string { return "keyword-fixture-v1" }
func (p *keywordFixturePlanner) IncludesPrivate() bool        { return p.private }
func (p *keywordFixturePlanner) Plan(_ context.Context, request rec.KeywordRequest) (rec.KeywordPlan, error) {
	p.requests = append(p.requests, request)
	return p.plan, p.err
}

func TestKeywordDiscoveryPlansExecutableQueriesAndPersists(t *testing.T) {
	f := newFixture(t)
	_, err := f.svc.Correct(f.ctx, principal, a, profile.Correction{Topic: "摄影", Polarity: "prefer"})
	must(t, err)
	planner := &keywordFixturePlanner{plan: rec.KeywordPlan{Present: true, Keywords: []string{"夜景摄影 实测", "人像布光 教程"}}}
	f.svc.ConfigureAI(rec.Features{}, rec.Providers{Keywords: planner})
	hints, err := f.svc.Discovery(f.ctx, principal, a)
	must(t, err)
	if !slices.Equal(hints.Keywords, planner.plan.Keywords) || len(planner.requests) != 1 {
		t.Fatalf("plan=%+v calls=%d", hints, len(planner.requests))
	}
	if planner.requests[0].Need != 30 || planner.requests[0].Pool.Target != 300 {
		t.Fatalf("request=%+v", planner.requests[0])
	}
	must(t, f.db.Close())
	f.open()
	f.svc.ConfigureAI(rec.Features{}, rec.Providers{Keywords: planner})
	hints, err = f.svc.Discovery(f.ctx, principal, a)
	must(t, err)
	if !slices.Equal(hints.Keywords, planner.plan.Keywords) || len(planner.requests) != 1 {
		t.Fatalf("restarted plan=%+v calls=%d", hints, len(planner.requests))
	}
}

func TestKeywordExplicitEmptyDeclinesWithoutInterestFallback(t *testing.T) {
	f := newFixture(t)
	_, err := f.svc.Correct(f.ctx, principal, a, profile.Correction{Topic: "摄影", Polarity: "prefer"})
	must(t, err)
	planner := &keywordFixturePlanner{plan: rec.KeywordPlan{Present: true, Keywords: []string{}}}
	f.svc.ConfigureAI(rec.Features{}, rec.Providers{Keywords: planner})
	hints, err := f.svc.Discovery(f.ctx, principal, a)
	must(t, err)
	if len(hints.Keywords) != 0 {
		t.Fatalf("explicit decline backfilled interests: %+v", hints)
	}
}

func TestKeywordFailureAndOmissionRecordFallbackState(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		err         error
	}{
		{"failed", "fallback_failed", errors.New("private upstream error")},
		{"omitted", "fallback_omitted", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			_, err := f.svc.Correct(f.ctx, principal, a, profile.Correction{Topic: "摄影", Polarity: "prefer"})
			must(t, err)
			planner := &keywordFixturePlanner{err: tc.err}
			f.svc.ConfigureAI(rec.Features{}, rec.Providers{Keywords: planner})
			hints, err := f.svc.Discovery(f.ctx, principal, a)
			must(t, err)
			if hints.KeywordState != tc.state || !slices.Equal(hints.Keywords, []string{"摄影"}) {
				t.Fatalf("fallback=%+v", hints)
			}
		})
	}
}

func TestKeywordTTLAndMaterialProfileChangeInvalidatePending(t *testing.T) {
	f := newFixture(t)
	planner := &keywordFixturePlanner{plan: rec.KeywordPlan{Present: true, Keywords: []string{"摄影 实测"}}}
	f.svc.ConfigureAI(rec.Features{}, rec.Providers{Keywords: planner})
	_, err := f.svc.Discovery(f.ctx, principal, a)
	must(t, err)
	f.now = f.now.Add(12*time.Hour + time.Millisecond)
	planner.plan.Keywords = []string{"摄影 布光 教程"}
	hints, err := f.svc.Discovery(f.ctx, principal, a)
	must(t, err)
	if len(planner.requests) != 2 || !slices.Equal(hints.Keywords, planner.plan.Keywords) {
		t.Fatalf("expired=%+v", hints)
	}
	_, err = f.svc.Correct(f.ctx, principal, a, profile.Correction{Topic: "摄影", Polarity: "avoid"})
	must(t, err)
	planner.plan.Keywords = []string{"木工 接榫 教程"}
	hints, err = f.svc.Discovery(f.ctx, principal, a)
	must(t, err)
	if len(planner.requests) != 3 || !slices.Equal(hints.Keywords, planner.plan.Keywords) {
		t.Fatalf("changed profile=%+v", hints)
	}
}

func TestKeywordClaimUsesFIFOAndSharesBatchWithExplore(t *testing.T) {
	f := newFixture(t)
	planner := &keywordFixturePlanner{plan: rec.KeywordPlan{Present: true, Explore: []string{"声音 采样 纪录片", "显微摄影 科普"}}}
	for i := 0; i < 12; i++ {
		planner.plan.Keywords = append(planner.plan.Keywords, fmt.Sprintf("subject%d", i))
	}
	f.svc.ConfigureAI(rec.Features{}, rec.Providers{Keywords: planner})
	first, err := f.svc.ClaimKeywords(f.ctx, principal, a, 5)
	must(t, err)
	if !slices.Equal(first.Keywords, planner.plan.Keywords[:4]) || !slices.Equal(first.Explore, planner.plan.Explore[:1]) {
		t.Fatalf("first claim=%+v", first)
	}
	second, err := f.svc.ClaimKeywords(f.ctx, principal, a, 5)
	must(t, err)
	if !slices.Equal(second.Keywords, planner.plan.Keywords[4:8]) || !slices.Equal(second.Explore, planner.plan.Explore[1:]) {
		t.Fatalf("second claim=%+v", second)
	}
	if len(planner.requests) != 2 || !slices.Contains(planner.requests[1].RecentKeywords, "subject0") {
		t.Fatalf("recent consumed terms missing from refill=%+v", planner.requests)
	}
}

func TestKeywordCooldownRejectsFormattingAndSuffixVariants(t *testing.T) {
	f := newFixture(t)
	planner := &keywordFixturePlanner{plan: rec.KeywordPlan{Present: true, Keywords: []string{"AI Agent 教程", "无职转生B站下架 争议"}}}
	f.svc.ConfigureAI(rec.Features{}, rec.Providers{Keywords: planner})
	_, err := f.svc.ClaimKeywords(f.ctx, principal, a, 2)
	must(t, err)
	planner.plan.Keywords = []string{"ai-agent教程", "无职转生B站下架 争议 复盘", "AI Agent 工程实战"}
	hints, err := f.svc.Discovery(f.ctx, principal, a)
	must(t, err)
	if !slices.Equal(hints.Keywords, []string{"AI Agent 工程实战"}) {
		t.Fatalf("cooldown=%+v", hints)
	}
}

type gatedKeywordPlanner struct {
	entered, release chan struct{}
	calls            int
}

func (p *gatedKeywordPlanner) CacheKey(profile.View) string { return "gate" }
func (p *gatedKeywordPlanner) Plan(ctx context.Context, _ rec.KeywordRequest) (rec.KeywordPlan, error) {
	p.calls++
	close(p.entered)
	select {
	case <-p.release:
		return rec.KeywordPlan{Present: true, Keywords: []string{"过时画像 查询"}}, nil
	case <-ctx.Done():
		return rec.KeywordPlan{}, ctx.Err()
	}
}

func TestKeywordSingleFlightAndConcurrentProfileChange(t *testing.T) {
	f := newFixture(t)
	planner := &gatedKeywordPlanner{entered: make(chan struct{}), release: make(chan struct{})}
	f.svc.ConfigureAI(rec.Features{}, rec.Providers{Keywords: planner})
	done := make(chan error, 1)
	go func() { _, err := f.svc.Discovery(f.ctx, principal, a); done <- err }()
	<-planner.entered
	hints, err := f.svc.Discovery(f.ctx, principal, a)
	must(t, err)
	if hints.KeywordState != "planning" {
		t.Fatalf("overlap=%+v", hints)
	}
	_, err = f.svc.Correct(f.ctx, principal, a, profile.Correction{Topic: "过时画像", Polarity: "avoid"})
	must(t, err)
	close(planner.release)
	must(t, <-done)
	err = f.db.LearningTx(f.ctx, func(tx rec.Tx) error {
		cache, _, err := tx.LoadKeywordPlan(f.ctx, a)
		if len(cache.Pending) > 0 || cache.Status != "profile_changed" {
			t.Fatalf("stale generation committed=%+v", cache)
		}
		return err
	})
	must(t, err)
	if planner.calls != 1 {
		t.Fatalf("concurrent calls=%d", planner.calls)
	}
}

func TestKeywordPoolAvailableRequiresCurrentReadyCopy(t *testing.T) {
	f := newFixture(t)
	f.item(a, "one", "wood", 0, `,"discoveryStrategy":"search"`)
	planner := &keywordFixturePlanner{plan: rec.KeywordPlan{Present: true, Keywords: []string{"木工 接榫 教程"}}}
	admission, writer := &copyAdmission{}, &copyWriter{}
	f.svc.ConfigureAI(rec.Features{}, rec.Providers{Keywords: planner, Discovery: admission, Expressions: writer})
	hints, err := f.svc.Discovery(f.ctx, principal, a)
	must(t, err)
	if hints.PoolAvailable != 0 || admission.calls.Load() != 0 || len(writer.batches) != 0 {
		t.Fatalf("raw candidate counted or planner evaluated content: %+v", hints)
	}
	ready, err := f.svc.PreparePool(f.ctx, principal, a)
	must(t, err)
	if ready != 1 {
		t.Fatalf("prepared=%d", ready)
	}
	hints, err = f.svc.Discovery(f.ctx, principal, a)
	must(t, err)
	if hints.PoolAvailable != 1 || admission.calls.Load() != 1 || len(writer.batches) != 1 {
		t.Fatalf("ready count=%+v", hints)
	}
}

func TestKeywordRemotePlanningExcludesLocallyGeneratedHistory(t *testing.T) {
	f := newFixture(t)
	local := &keywordFixturePlanner{private: true, plan: rec.KeywordPlan{Present: true, Keywords: []string{"private query"}}}
	f.svc.ConfigureAI(rec.Features{}, rec.Providers{Keywords: local})
	_, err := f.svc.ClaimKeywords(f.ctx, principal, a, 1)
	must(t, err)
	remote := &keywordFixturePlanner{plan: rec.KeywordPlan{Present: true, Keywords: []string{"public query"}}}
	f.svc.ConfigureAI(rec.Features{}, rec.Providers{Keywords: remote})
	_, err = f.svc.Discovery(f.ctx, principal, a)
	must(t, err)
	if len(remote.requests) != 1 || len(remote.requests[0].RecentKeywords) > 0 {
		t.Fatalf("private history reached remote planner: %+v", remote.requests)
	}
}

func TestKeywordShortfallRecyclesOldUsedWordsAfterCooldown(t *testing.T) {
	f := newFixture(t)
	planner := &keywordFixturePlanner{plan: rec.KeywordPlan{Present: true, Keywords: []string{"摄影"}}}
	f.svc.ConfigureAI(rec.Features{}, rec.Providers{Keywords: planner})
	first, err := f.svc.ClaimKeywords(f.ctx, principal, a, 5)
	must(t, err)
	if !slices.Equal(first.Keywords, []string{"摄影"}) {
		t.Fatalf("first=%+v", first)
	}
	planner.plan.Keywords = []string{"无人机 摄影 实测"}
	within, err := f.svc.Discovery(f.ctx, principal, a)
	must(t, err)
	if slices.Contains(within.Keywords, "摄影") {
		t.Fatalf("recent keyword recycled=%+v", within)
	}
	f.now = f.now.Add(49 * time.Hour)
	hints, err := f.svc.ClaimKeywords(f.ctx, principal, a, 5)
	must(t, err)
	if !slices.Equal(hints.Keywords, []string{"无人机 摄影 实测", "摄影"}) {
		t.Fatalf("single-interest refill failed after cooldown=%+v", hints)
	}
}

func TestKeywordExplicitDeclineNeverRecyclesOldUsedWords(t *testing.T) {
	f := newFixture(t)
	planner := &keywordFixturePlanner{plan: rec.KeywordPlan{Present: true, Keywords: []string{"摄影"}}}
	f.svc.ConfigureAI(rec.Features{}, rec.Providers{Keywords: planner})
	_, err := f.svc.ClaimKeywords(f.ctx, principal, a, 5)
	must(t, err)
	f.now = f.now.Add(49 * time.Hour)
	planner.plan.Keywords = []string{}
	hints, err := f.svc.ClaimKeywords(f.ctx, principal, a, 5)
	must(t, err)
	if len(hints.Keywords) > 0 || hints.KeywordState != "declined" {
		t.Fatalf("decline recycled old words=%+v", hints)
	}
}
