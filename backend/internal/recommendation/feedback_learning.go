package recommendation

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

const feedbackDebounce = 5 * time.Second
const feedbackLearningInterval = 10 * time.Minute

type FeedbackLearningState struct {
	Cursor          int64 `json:"cursor"`
	LastLearnedAtMs int64 `json:"lastLearnedAtMs"`
}

type LearningStatus struct {
	Cursor          int64 `json:"cursor"`
	Pending         int   `json:"pending"`
	Triggered       bool  `json:"triggered"`
	Updated         bool  `json:"updated"`
	LastLearnedAtMs int64 `json:"lastLearnedAtMs"`
}

type FeedbackLearningRequest struct {
	Scope    profile.Scope
	Profile  profile.View
	Evidence []profile.Evidence
}

type FeedbackModel interface {
	LearnFeedback(context.Context, FeedbackLearningRequest) (Inference, error)
}

type feedbackOwner struct {
	service *Service
	scope   profile.Scope
}

type feedbackLock struct {
	mu    sync.Mutex
	users int
}

var feedbackOwners = struct {
	sync.Mutex
	locks map[feedbackOwner]*feedbackLock
}{locks: make(map[feedbackOwner]*feedbackLock)}

func (s *Service) lockFeedback(scope profile.Scope) func() {
	key := feedbackOwner{s, scope}
	feedbackOwners.Lock()
	lock := feedbackOwners.locks[key]
	if lock == nil {
		lock = &feedbackLock{}
		feedbackOwners.locks[key] = lock
	}
	lock.users++
	feedbackOwners.Unlock()
	lock.mu.Lock()
	return func() {
		lock.mu.Unlock()
		feedbackOwners.Lock()
		lock.users--
		if lock.users == 0 {
			delete(feedbackOwners.locks, key)
		}
		feedbackOwners.Unlock()
	}
}

func contentFeedback(e profile.Evidence) bool {
	return e.RetractedAtMs == 0 && profile.Weight(e.Kind) != 0 &&
		(strings.HasPrefix(e.ID, "rec/feedback/") || e.SourceActionDomain == profile.LegacyFeedback || e.SourceActionDomain == profile.RecommendationFeedback)
}

func (s *Service) feedbackOwned(ctx context.Context, scope profile.Scope, e profile.Evidence) (bool, error) {
	if e.Sequence == 0 {
		return true, nil
	}
	page, err := s.sources.ListEvents(ctx, scope.Principal, scope.Source, scope.Account, e.Sequence-1, 1)
	if err != nil {
		return false, err
	}
	if len(page.Items) != 1 || page.Items[0].Sequence != e.Sequence || page.Items[0].EventID != e.ID {
		return false, conflict("feedback_source_changed", "feedback source evidence is unavailable")
	}
	var metadata struct {
		Owner        string `json:"profile_update_owner"`
		Namespace    string `json:"event_namespace"`
		ImportSource string `json:"import_source"`
	}
	_ = json.Unmarshal(page.Items[0].Metadata, &metadata)
	if owner := strings.ToLower(strings.TrimSpace(metadata.Owner)); owner != "" {
		return owner == "content_feedback", nil
	}
	switch strings.ToLower(strings.TrimSpace(metadata.Namespace)) {
	case "hypothesis", "probe", "import", "retraction":
		return false, nil
	}
	return strings.TrimSpace(metadata.ImportSource) == "", nil
}

// LearnFeedback consumes only new explicit content reactions. Facts and undo
// state remain authoritative while the model runs outside the write transaction.
func (s *Service) LearnFeedback(ctx context.Context, p sourceapi.Principal, scope profile.Scope, force bool) (LearningStatus, error) {
	var status LearningStatus
	if err := s.prepare(ctx, p, scope); err != nil {
		return status, err
	}
	unlock := s.lockFeedback(scope)
	defer unlock()
	now := s.now().UnixMilli()
	var before accountSnapshot
	var checkpoint FeedbackLearningState
	err := s.store.LearningTx(ctx, func(tx Tx) error {
		var err error
		before, err = readSnapshot(ctx, tx, scope, now)
		if err != nil {
			return err
		}
		checkpoint, err = tx.FeedbackLearning(ctx, scope)
		return err
	})
	if err != nil {
		return status, err
	}
	status.Cursor, status.LastLearnedAtMs = checkpoint.Cursor, checkpoint.LastLearnedAtMs
	pending := make([]profile.Evidence, 0)
	var first, last int64
	for _, e := range before.evidence {
		if e.LedgerID <= checkpoint.Cursor || !contentFeedback(e) {
			continue
		}
		owned, err := s.feedbackOwned(ctx, scope, e)
		if err != nil {
			return status, err
		}
		if !owned {
			continue
		}
		pending = append(pending, e)
		if first == 0 || e.AtMs < first {
			first = e.AtMs
		}
		last = max(last, e.AtMs)
	}
	status.Pending = len(pending)
	if len(pending) == 0 {
		through := latestEvidence(before.evidence)
		if through > checkpoint.Cursor {
			err = s.store.LearningTx(ctx, func(tx Tx) error {
				current, err := tx.FeedbackLearning(ctx, scope)
				if err != nil || current != checkpoint {
					return err
				}
				current.Cursor = through
				return tx.SaveFeedbackLearning(ctx, scope, current)
			})
			if err == nil {
				status.Cursor = through
			}
		}
		return status, err
	}
	intervalStart := max(first, checkpoint.LastLearnedAtMs)
	if !force && (now-last < feedbackDebounce.Milliseconds() || len(pending) < 3 && now-intervalStart < feedbackLearningInterval.Milliseconds()) {
		return status, nil
	}
	config := s.config.Load()
	if config.providers.Learning == nil {
		return status, unavailable("feedback model")
	}
	status.Triggered = true
	call, cancel := context.WithTimeout(ctx, ModelInferenceBudget)
	defer cancel()
	result, err := config.providers.Learning.LearnFeedback(call, FeedbackLearningRequest{Scope: scope, Profile: before.view, Evidence: pending})
	if err := providerOutcome(call, "feedback model", err); err != nil {
		return status, err
	}
	if err := validateInference(result, pending); err != nil {
		return status, err
	}
	through := latestEvidence(before.evidence)
	err = s.store.LearningTx(ctx, func(tx Tx) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		current, err := readSnapshot(ctx, tx, scope, now)
		if err != nil {
			return err
		}
		cursor, err := tx.FeedbackLearning(ctx, scope)
		if err != nil {
			return err
		}
		// New facts and retractions make the entire response stale. The next
		// owner pass retries from the unchanged durable cursor.
		if cursor != checkpoint || !sameEvidence(before, &current) || !sameModelState(before.state, current.state) {
			return conflict("profile_changed", "profile evidence changed during feedback learning; retry")
		}
		if s.config.Load() != config {
			return conflict("ai_config_changed", "AI configuration changed during feedback learning; retry")
		}
		for i := range result.Interests {
			result.Interests[i].Name = profile.NormalizeTopic(result.Interests[i].Name)
		}
		current.state.FeedbackUpdates = append(current.state.FeedbackUpdates, profile.FeedbackUpdate{
			Layers: result.Layers, EvidenceIDs: result.EvidenceIDs, Interests: result.Interests, InterestsLocal: result.InterestsLocal,
		})
		if err := tx.SaveProfile(ctx, scope, current.state, current.cursor); err != nil {
			return err
		}
		return tx.SaveFeedbackLearning(ctx, scope, FeedbackLearningState{Cursor: through, LastLearnedAtMs: now})
	})
	if err == nil {
		status.Cursor, status.LastLearnedAtMs, status.Pending, status.Updated = through, now, 0, true
	}
	return status, err
}

func sameModelState(a, b profile.State) bool {
	return reflect.DeepEqual(a.Inferred, b.Inferred) && reflect.DeepEqual(a.ModelEvidence, b.ModelEvidence) &&
		reflect.DeepEqual(a.ModelInterests, b.ModelInterests) && a.ModelInterestsLocal == b.ModelInterestsLocal &&
		reflect.DeepEqual(a.FeedbackUpdates, b.FeedbackUpdates)
}
