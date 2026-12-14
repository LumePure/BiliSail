package recommendation

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

const expressionBatchSize = 30
const expressionParallel = 2

type ExpressionModel interface {
	CacheKey(profile.View) string
	IncludesPrivate() bool
	Write(context.Context, ExpressionRequest) (map[string]ExpressionCopy, error)
}

type ExpressionRequest struct {
	Scope      profile.Scope
	Profile    profile.View
	At         time.Time
	Candidates []ExpressionCandidate
}

type ExpressionCandidate struct {
	Candidate  sourceapi.Candidate
	Assessment DiscoveryAssessment
}

type ExpressionCopy struct {
	Expression string `json:"expression"`
	TopicLabel string `json:"topic_label"`
}

func discoveryCopyReady(assessment DiscoveryAssessment, key string) bool {
	return assessment.ExpressionKey == key && strings.TrimSpace(assessment.Expression) != "" && strings.TrimSpace(assessment.TopicLabel) != ""
}

// readyDiscoveryPool reads current consumable inventory without evaluating or writing copy.
func (s *Service) readyDiscoveryPool(ctx context.Context, scope profile.Scope, snapshot accountSnapshot, now int64) ([]ExpressionCandidate, error) {
	config := s.config.Load()
	model, expressions := config.providers.Discovery, config.providers.Expressions
	var cached map[string]CachedDiscoveryAssessment
	var expressionKey string
	if model != nil && expressions == nil {
		return nil, nil
	}
	if expressions != nil {
		expressionKey = expressions.CacheKey(snapshot.view)
	}
	snapshot.seen = maps.Clone(snapshot.seen)
	err := s.store.LearningTx(ctx, func(tx Tx) error {
		if model != nil {
			var err error
			cached, err = tx.DiscoveryAssessments(ctx, scope, model.CacheKey(snapshot.view))
			if err != nil {
				return err
			}
		}
		recent, err := tx.RecentImpressions(ctx, scope, "", now-7*profile.DayMs)
		if err != nil {
			return err
		}
		for id := range recent {
			snapshot.seen[id] = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	account := Account{Source: scope.Source, Account: scope.Account}
	ready := make([]ExpressionCandidate, 0)
	_, err = s.walkCandidatePages(ctx, scope, 0, func(candidate sourceapi.Candidate) error {
		strategy := strategyFor(candidate)
		if strategy == "" {
			return nil
		}
		if _, ok := score(candidate, account, snapshot, now); !ok {
			return nil
		}
		assessment := DiscoveryAssessment{}
		if model != nil {
			if candidate.Visibility != "public" && (!model.IncludesPrivate() || !expressions.IncludesPrivate()) {
				return nil
			}
			prior, found := cached[candidate.CandidateID]
			if !found || prior.ContentKey != discoveryContentKey(DiscoveryCandidate{Candidate: candidate, Strategy: strategy}) ||
				!prior.Assessment.admits(strategy, now) || !discoveryCopyReady(prior.Assessment, expressionKey) {
				return nil
			}
			assessment = prior.Assessment
		}
		ready = append(ready, ExpressionCandidate{Candidate: candidate, Assessment: assessment})
		return nil
	})
	return ready, err
}

func (s *Service) saveDiscoveryAssessments(ctx context.Context, scope profile.Scope, key string, updates map[string]CachedDiscoveryAssessment) error {
	return s.store.LearningTx(ctx, func(tx Tx) error {
		return tx.SaveDiscoveryAssessments(ctx, scope, key, updates)
	})
}

func (s *Service) prepareExpressions(ctx context.Context, scope profile.Scope, view profile.View, now int64,
	assessmentKey string, model ExpressionModel, admitted []ExpressionCandidate,
	retain func(sourceapi.Candidate, *DiscoveryAssessment) error) error {
	if len(admitted) == 0 {
		return nil
	}
	if model == nil {
		return unavailable("recommendation copy writer")
	}
	key := model.CacheKey(view)
	pending := make([]ExpressionCandidate, 0, len(admitted))
	for _, item := range admitted {
		if item.Candidate.Visibility != "public" && !model.IncludesPrivate() {
			continue
		}
		assessment := item.Assessment
		if discoveryCopyReady(assessment, key) {
			if err := retain(item.Candidate, &assessment); err != nil {
				return err
			}
			continue
		}
		pending = append(pending, item)
	}
	slices.SortFunc(pending, func(a, b ExpressionCandidate) int {
		return newestDiscovery(pendingAssessment{candidate: DiscoveryCandidate{Candidate: a.Candidate}}, pendingAssessment{candidate: DiscoveryCandidate{Candidate: b.Candidate}})
	})
	if len(pending) > discoveryBatchSize*discoveryParallel {
		pending = pending[:discoveryBatchSize*discoveryParallel]
	}
	type batchResult struct {
		updates map[string]CachedDiscoveryAssessment
		err     error
	}
	batches := slices.Collect(slices.Chunk(pending, expressionBatchSize))
	results := make([]batchResult, len(batches))
	writeCtx, cancel := context.WithTimeout(ctx, discoveryBudget)
	defer cancel()
	var workers sync.WaitGroup
	for worker := 0; worker < min(expressionParallel, len(batches)); worker++ {
		workers.Go(func() {
			for i := worker; i < len(batches); i += expressionParallel {
				batch := batches[i]
				copies, err := model.Write(writeCtx, ExpressionRequest{Scope: scope, Profile: view, At: time.UnixMilli(now).UTC(), Candidates: batch})
				updates := make(map[string]CachedDiscoveryAssessment, len(copies))
				for _, item := range batch {
					copy, found := copies[item.Candidate.CandidateID]
					copy.Expression, copy.TopicLabel = strings.TrimSpace(copy.Expression), strings.TrimSpace(copy.TopicLabel)
					if !found || copy.Expression == "" || copy.TopicLabel == "" {
						continue
					}
					assessment := item.Assessment
					assessment.Expression, assessment.TopicLabel, assessment.ExpressionKey = copy.Expression, copy.TopicLabel, key
					contentKey := discoveryContentKey(DiscoveryCandidate{Candidate: item.Candidate, Strategy: strategyFor(item.Candidate)})
					updates[item.Candidate.CandidateID] = CachedDiscoveryAssessment{ContentKey: contentKey, Assessment: assessment}
				}
				if len(updates) > 0 {
					if saveErr := s.saveDiscoveryAssessments(ctx, scope, assessmentKey, updates); saveErr != nil {
						results[i].err = saveErr
						continue
					}
				}
				results[i] = batchResult{updates: updates, err: providerOutcome(writeCtx, "recommendation copy writer", err)}
				if len(updates) != len(batch) && results[i].err == nil {
					results[i].err = sourceapi.Error(502, "expression_response_missing", "recommendation copy writer omitted valid copy. Pending candidates can be retried")
				}
			}
		})
	}
	workers.Wait()
	var writeErr error
	for i, result := range results {
		if writeErr == nil {
			writeErr = result.err
		}
		for _, item := range batches[i] {
			if update, found := result.updates[item.Candidate.CandidateID]; found {
				if err := retain(item.Candidate, &update.Assessment); err != nil {
					return err
				}
			}
		}
	}
	return writeErr
}

// PreparePool persists admission and copy without creating a run or an impression.
func (s *Service) PreparePool(ctx context.Context, p sourceapi.Principal, scope profile.Scope) (int, error) {
	if err := s.prepare(ctx, p, scope); err != nil {
		return 0, err
	}
	config := s.config.Load()
	now := s.now().UnixMilli()
	var snapshots map[Account]accountSnapshot
	err := s.store.LearningTx(ctx, func(tx Tx) error {
		var err error
		snapshots, err = s.snapshots(ctx, tx, []profile.Scope{scope}, "", now)
		return err
	})
	if err != nil {
		return 0, err
	}
	account := Account{Source: scope.Source, Account: scope.Account}
	snapshot := snapshots[account]
	err = s.discoveryPool(ctx, scope, snapshot, now, config.providers.Discovery, config.providers.Expressions,
		func(sourceapi.Candidate, *DiscoveryAssessment) error { return nil })
	prepareErr := err
	var current accountSnapshot
	now = s.now().UnixMilli()
	err = s.store.LearningTx(ctx, func(tx Tx) error {
		var err error
		current, err = readSnapshot(ctx, tx, scope, now)
		return err
	})
	if err != nil {
		return 0, err
	}
	ready, err := s.readyDiscoveryPool(ctx, scope, current, now)
	if err != nil {
		return 0, err
	}
	return len(ready), prepareErr
}
