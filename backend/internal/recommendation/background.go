package recommendation

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

const PoolTarget = 300
const poolLowWatermark = PoolTarget * 9 / 10
const poolRefreshInterval = time.Minute
const feedbackScanInterval = 5 * time.Second

type PipelineStatus struct {
	State         string `json:"state"`
	Available     int    `json:"available"`
	Target        int    `json:"target"`
	Queued        int    `json:"queued"`
	LastRefreshMs int64  `json:"lastRefreshAtMs,omitempty"`
	LastError     string `json:"lastErrorCode,omitempty"`
	LearningError string `json:"learningErrorCode,omitempty"`
}

type BackgroundRepository interface {
	ActivatePipeline(context.Context, profile.Scope, int64) error
	PipelineScopes(context.Context, string) ([]profile.Scope, error)
	PipelineStatus(context.Context, profile.Scope) (PipelineStatus, error)
	SavePipelineStatus(context.Context, profile.Scope, PipelineStatus) error
	DiscoveryTasks(context.Context, profile.Scope, int64) ([]sourceapi.Task, error)
	CancelTask(context.Context, string, string, string, string, int64) (sourceapi.Task, error)
}

func (s *Service) activatePipeline(ctx context.Context, scope profile.Scope) error {
	if s.background == nil {
		return nil
	}
	return s.background.ActivatePipeline(ctx, scope, s.now().UnixMilli())
}

func (s *Service) Pipeline(ctx context.Context, p sourceapi.Principal, scope profile.Scope) (PipelineStatus, error) {
	if err := s.authorize(ctx, p, scope); err != nil {
		return PipelineStatus{}, err
	}
	if s.background == nil {
		return PipelineStatus{}, unavailable("background pipeline")
	}
	return s.background.PipelineStatus(ctx, scope)
}

// Refresh performs one recoverable pool pass. Platform reads are leased source
// tasks, so this owner never needs platform cookies or a browser process.
func (s *Service) Refresh(ctx context.Context, p sourceapi.Principal, scope profile.Scope) (PipelineStatus, error) {
	if err := s.prepare(ctx, p, scope); err != nil {
		return PipelineStatus{}, err
	}
	if s.background == nil {
		return PipelineStatus{}, unavailable("background pipeline")
	}
	if err := s.activatePipeline(ctx, scope); err != nil {
		return PipelineStatus{}, err
	}
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()
	if err := ctx.Err(); err != nil {
		return PipelineStatus{}, err
	}
	status, err := s.background.PipelineStatus(ctx, scope)
	if err != nil {
		return status, err
	}
	status.Target, status.LastError = PoolTarget, ""
	status.LastRefreshMs = s.now().UnixMilli()
	status.Available, err = s.PreparePool(ctx, p, scope)
	if err == nil {
		err = s.replenish(ctx, p, scope, &status)
	}
	if err != nil {
		status.State, status.LastError = "error", pipelineError(err)
	}
	if saveErr := s.background.SavePipelineStatus(ctx, scope, status); saveErr != nil {
		return status, saveErr
	}
	return status, err
}

func pipelineError(err error) string {
	if api, ok := sourceapi.AsAPIError(err); ok {
		return api.Code
	}
	if errors.Is(err, context.Canceled) {
		return "request_cancelled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "deadline_exceeded"
	}
	return "pipeline_failed"
}

func (s *Service) replenish(ctx context.Context, p sourceapi.Principal, scope profile.Scope, status *PipelineStatus) error {
	work, err := s.background.DiscoveryTasks(ctx, scope, s.now().UnixMilli())
	if err != nil {
		return err
	}
	status.Queued = len(work)
	if status.Available >= poolLowWatermark {
		status.State = "ready"
		return nil
	}
	if _, err := s.Discovery(ctx, p, scope); err != nil {
		return err
	}
	var profileKey string
	if err := s.store.LearningTx(ctx, func(tx Tx) error {
		plan, _, err := tx.LoadKeywordPlan(ctx, scope)
		profileKey = plan.ProfileKey
		return err
	}); err != nil {
		return err
	}
	current := work[:0]
	for _, task := range work {
		var payload struct {
			ProfileKey string `json:"profileKey"`
		}
		if err := json.Unmarshal(task.Payload, &payload); err != nil {
			return err
		}
		if payload.ProfileKey != profileKey {
			if _, err := s.background.CancelTask(ctx, scope.Principal, scope.Source, scope.Account, task.TaskID, s.now().UnixMilli()); err != nil {
				return err
			}
			continue
		}
		current = append(current, task)
	}
	work = current
	status.Queued = len(work)
	status.State = "waiting_source"
	if len(work) >= 5 {
		return nil
	}
	pending := make(map[string]bool, len(work))
	for _, task := range work {
		var payload struct {
			Query string `json:"query"`
		}
		if err := json.Unmarshal(task.Payload, &payload); err != nil {
			return err
		}
		pending[payload.Query] = true
	}
	added := 0
	err = s.store.LearningTx(ctx, func(tx Tx) error {
		cache, _, err := tx.LoadKeywordPlan(ctx, scope)
		if err != nil {
			return err
		}
		if cache.ProfileKey != profileKey {
			return conflict("profile_changed", "keyword plan changed before source tasks were queued")
		}
		regular, explore := claimKeywordWords(&cache, 5-len(work), s.now().UnixMilli())
		enqueue := func(query, strategy string) error {
			if pending[query] {
				return nil
			}
			id, err := randomID()
			if err != nil {
				return err
			}
			payload, err := json.Marshal(map[string]any{
				"query": query, "limit": 20, "page": 1, "page_size": 20,
				"order": "totalrank", "discoveryStrategy": strategy, "pipeline": true, "profileKey": profileKey,
			})
			if err != nil {
				return err
			}
			err = tx.EnqueueDiscoveryTask(ctx, scope,
				sourceapi.TaskInput{IdempotencyKey: "pool-" + id, TaskType: "search", Payload: payload},
				s.now().UnixMilli())
			if err == nil {
				added++
				pending[query] = true
			}
			return err
		}
		for _, word := range regular {
			if err := enqueue(word, "search"); err != nil {
				return err
			}
		}
		for _, word := range explore {
			if err := enqueue(word, "explore"); err != nil {
				return err
			}
		}
		return tx.SaveKeywordPlan(ctx, scope, cache)
	})
	if err != nil {
		return err
	}
	status.Queued += added
	if status.Queued == 0 {
		status.State = "waiting_profile"
		if status.Available > 0 {
			status.State = "ready"
		}
	}
	return nil
}

// RunBackground owns all pipeline passes until the server context ends.
// SQLite holds active accounts, source leases, assessment and learning cursors.
func (s *Service) RunBackground(ctx context.Context, p sourceapi.Principal) {
	if s.background == nil || !p.RecommendationProfile {
		return
	}
	ticker := time.NewTicker(feedbackScanInterval)
	defer ticker.Stop()
	for {
		s.backgroundPass(ctx, p)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Service) backgroundPass(ctx context.Context, p sourceapi.Principal) {
	if !s.Features().ChatConfigured {
		return
	}
	scopes, err := s.background.PipelineScopes(ctx, p.ID)
	if err != nil {
		return
	}
	for _, scope := range scopes {
		if ctx.Err() != nil {
			return
		}
		if !p.AllowsSource(scope.Source) {
			continue
		}
		status, err := s.background.PipelineStatus(ctx, scope)
		if err != nil {
			continue
		}
		learned, learnErr := s.LearnFeedback(ctx, p, scope, false)
		status.LearningError = ""
		if learnErr != nil {
			status.LearningError = pipelineError(learnErr)
		}
		_ = s.background.SavePipelineStatus(ctx, scope, status)
		if learned.Updated || s.now().UnixMilli()-status.LastRefreshMs >= poolRefreshInterval.Milliseconds() {
			_, _ = s.Refresh(ctx, p, scope)
		}
	}
}
