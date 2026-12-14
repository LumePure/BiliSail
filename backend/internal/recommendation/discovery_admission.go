package recommendation

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

const (
	discoveryBatchSize  = 30
	discoveryParallel   = 3
	discoveryBudget     = 65 * time.Second
	discoveryMinScore   = 0.60
	explorationMinScore = 0.58
)

type DiscoveryCandidate struct {
	Candidate sourceapi.Candidate
	Strategy  string
}

type DiscoveryMatch struct {
	Score        float64 `json:"score"`
	TopicGroup   string  `json:"topicGroup,omitempty"`
	StyleKey     string  `json:"styleKey,omitempty"`
	FranchiseKey string  `json:"franchiseKey,omitempty"`
	ValidUntilMs int64   `json:"validUntilMs,omitempty"`
	ReviewAtMs   int64   `json:"reviewAtMs,omitempty"`
}

type DiscoveryAssessment struct {
	DiscoveryMatch
	Reason        string `json:"reason,omitempty"`
	TemporalClass string `json:"temporalClass,omitempty"`
	Expired       bool   `json:"expired,omitempty"`
	EvaluatedAtMs int64  `json:"evaluatedAtMs,omitempty"`
	Expression    string `json:"expression,omitempty"`
	TopicLabel    string `json:"topicLabel,omitempty"`
	ExpressionKey string `json:"expressionKey,omitempty"`
}

type CachedDiscoveryAssessment struct {
	ContentKey string
	Assessment DiscoveryAssessment
}

type DiscoveryModel interface {
	CacheKey(profile.View) string
	IncludesPrivate() bool
	Evaluate(context.Context, DiscoveryRequest) (map[string]DiscoveryAssessment, error)
}

type DiscoveryRequest struct {
	Scope      profile.Scope
	Profile    profile.View
	At         time.Time
	Candidates []DiscoveryCandidate
}

func strategyFor(candidate sourceapi.Candidate) string {
	strategy := strings.ToLower(strings.TrimSpace(metadata(candidate.Metadata).DiscoveryStrategy))
	switch strategy {
	case "feed", "trending", "hot", "search", "related_chain", "explore", "channel", "creator":
		return strategy
	}
	return ""
}

func discoveryContentKey(candidate DiscoveryCandidate) string {
	candidate.Candidate.ReceivedAtMs = 0
	// This cache key distinguishes changed input from the same platform item.
	// A refresh that only advances receivedAtMs can reuse its assessment.
	encoded, _ := json.Marshal(candidate)
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])
}

func (a DiscoveryAssessment) admits(strategy string, now int64) bool {
	floor := discoveryMinScore
	if strategy == "explore" {
		floor = explorationMinScore
	}
	return a.Score >= floor && !a.Expired && (a.ValidUntilMs == 0 || a.ValidUntilMs > now) &&
		(a.ReviewAtMs == 0 || a.ReviewAtMs > now)
}

type pendingAssessment struct {
	candidate DiscoveryCandidate
	key       string
}

func newestDiscovery(a, b pendingAssessment) int {
	if order := cmp.Compare(b.candidate.Candidate.ReceivedAtMs, a.candidate.Candidate.ReceivedAtMs); order != 0 {
		return order
	}
	return cmp.Compare(a.candidate.Candidate.CandidateID, b.candidate.Candidate.CandidateID)
}

func (s *Service) discoveryPool(ctx context.Context, scope profile.Scope, snapshot accountSnapshot, now int64,
	model DiscoveryModel, expressions ExpressionModel, retain func(sourceapi.Candidate, *DiscoveryAssessment) error) error {
	if !s.poolMu.TryLock() {
		ticker := time.NewTicker(25 * time.Millisecond)
		defer ticker.Stop()
		for !s.poolMu.TryLock() {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
			}
		}
	}
	defer s.poolMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	var cached map[string]CachedDiscoveryAssessment
	var cacheKey string
	var includesPrivate bool
	if model != nil {
		cacheKey = model.CacheKey(snapshot.view)
		includesPrivate = model.IncludesPrivate()
		if err := s.store.LearningTx(ctx, func(tx Tx) error {
			var err error
			cached, err = tx.DiscoveryAssessments(ctx, scope, cacheKey)
			return err
		}); err != nil {
			return err
		}
	}

	const pendingLimit = discoveryBatchSize * discoveryParallel
	pending := make([]pendingAssessment, 0, pendingLimit)
	admitted := make([]ExpressionCandidate, 0)
	_, err := s.walkCandidatePages(ctx, scope, 0, func(c sourceapi.Candidate) error {
		strategy := strategyFor(c)
		if strategy == "" || blocked(c, metadata(c.Metadata), snapshot, now) {
			return nil
		}
		if model == nil {
			return retain(c, nil)
		}
		if c.Visibility != "public" && !includesPrivate {
			return nil
		}
		item := DiscoveryCandidate{Candidate: c, Strategy: strategy}
		key := discoveryContentKey(item)
		if prior, found := cached[c.CandidateID]; found && prior.ContentKey == key &&
			(prior.Assessment.ReviewAtMs == 0 || prior.Assessment.ReviewAtMs > now) {
			if prior.Assessment.admits(strategy, now) {
				admitted = append(admitted, ExpressionCandidate{Candidate: c, Assessment: prior.Assessment})
			}
			return nil
		}
		entry := pendingAssessment{candidate: item, key: key}
		at, _ := slices.BinarySearchFunc(pending, entry, newestDiscovery)
		if at < pendingLimit {
			if len(pending) == pendingLimit {
				pending = pending[:pendingLimit-1]
			}
			pending = slices.Insert(pending, at, entry)
		}
		return nil
	})
	if err != nil || model == nil {
		return err
	}

	evaluateCtx, cancel := context.WithTimeout(ctx, discoveryBudget)
	defer cancel()
	type batchResult struct {
		updates map[string]CachedDiscoveryAssessment
		err     error
	}
	batches := slices.Collect(slices.Chunk(pending, discoveryBatchSize))
	results := make([]batchResult, len(batches))
	var workers sync.WaitGroup
	for i, batch := range batches {
		workers.Go(func() {
			items := make([]DiscoveryCandidate, len(batch))
			for j, item := range batch {
				items[j] = item.candidate
			}
			values, evaluationErr := model.Evaluate(evaluateCtx, DiscoveryRequest{
				Scope: scope, Profile: snapshot.view, At: time.UnixMilli(now).UTC(), Candidates: items,
			})
			updates := make(map[string]CachedDiscoveryAssessment, len(values))
			for _, item := range batch {
				id := item.candidate.Candidate.CandidateID
				value, found := values[id]
				if !found || math.IsNaN(value.Score) || math.IsInf(value.Score, 0) || value.Score < 0 || value.Score > 1 {
					continue
				}
				value.EvaluatedAtMs = now
				value.Expression, value.TopicLabel, value.ExpressionKey = "", "", ""
				updates[id] = CachedDiscoveryAssessment{ContentKey: item.key, Assessment: value}
			}
			results[i] = batchResult{updates: updates, err: evaluationErr}
			if len(updates) > 0 {
				if err := s.saveDiscoveryAssessments(ctx, scope, cacheKey, updates); err != nil {
					results[i].err = err
					results[i].updates = nil
				}
			}
		})
	}
	workers.Wait()

	var evaluationErr error
	for i, batch := range batches {
		if results[i].err != nil && evaluationErr == nil {
			evaluationErr = providerOutcome(evaluateCtx, "candidate evaluator", results[i].err)
		}
		for _, item := range batch {
			id := item.candidate.Candidate.CandidateID
			result, found := results[i].updates[id]
			if !found {
				if evaluationErr == nil {
					evaluationErr = sourceapi.Error(502, "evaluation_response_missing", "candidate evaluator omitted results. Unevaluated candidates can be retried")
				}
				continue
			}
			if result.Assessment.admits(item.candidate.Strategy, now) {
				admitted = append(admitted, ExpressionCandidate{Candidate: item.candidate.Candidate, Assessment: result.Assessment})
			}
		}
	}
	expressionErr := s.prepareExpressions(ctx, scope, snapshot.view, now, cacheKey, expressions, admitted, retain)
	if evaluationErr != nil {
		return evaluationErr
	}
	return expressionErr
}
