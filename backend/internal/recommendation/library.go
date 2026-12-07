package recommendation

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

type SavedItem struct {
	Collection   string              `json:"collection"`
	Candidate    sourceapi.Candidate `json:"candidate"`
	SavedAtMs    int64               `json:"savedAtMs"`
	RemovedAtMs  int64               `json:"removedAtMs,omitempty"`
	NativeAction string              `json:"nativeAction,omitempty"`
	NativeStatus string              `json:"nativeStatus,omitempty"`
	NativeAtMs   int64               `json:"nativeAtMs,omitempty"`
}

type HistoryItem struct {
	Entry
	RunID string `json:"runId"`
	AtMs  int64  `json:"atMs"`
}

type SavedChange struct {
	Action       string
	NativeAction string
	NativeStatus string
}

type LibraryCursor struct {
	AtMs int64
	Key  string
}

func (c LibraryCursor) String() string {
	return strconv.FormatInt(c.AtMs, 10) + "/" + c.Key
}

func savedCollection(value string) bool {
	return value == "favorite" || value == "watch-later"
}

func libraryCursor(raw string, n int) (LibraryCursor, error) {
	if !validLimit(n) {
		return LibraryCursor{}, bad("invalid_page", "limit must be 1 to 100")
	}
	if raw == "" {
		return LibraryCursor{}, nil
	}
	stamp, key, ok := strings.Cut(raw, "/")
	at, err := strconv.ParseInt(stamp, 10, 64)
	if !ok || err != nil || at <= 0 || key == "" || len(key) > 544 {
		return LibraryCursor{}, bad("invalid_cursor", "invalid library cursor")
	}
	return LibraryCursor{AtMs: at, Key: key}, nil
}

func (s *Service) SavedItems(ctx context.Context, p sourceapi.Principal, scope profile.Scope, collection, before string, n int) ([]SavedItem, string, error) {
	cursor, err := libraryCursor(before, n)
	if err != nil {
		return nil, "", err
	}
	if !savedCollection(collection) && collection != "removed" {
		return nil, "", bad("invalid_collection", "unknown saved collection")
	}
	if err := s.authorize(ctx, p, scope); err != nil {
		return nil, "", err
	}
	var items []SavedItem
	err = s.store.LearningTx(ctx, func(tx Tx) error {
		var err error
		items, err = tx.SavedItems(ctx, scope, collection, cursor, s.now().Add(-30*24*time.Hour).UnixMilli(), n+1)
		return err
	})
	if err != nil || len(items) <= n {
		return items, "", err
	}
	last := items[n-1]
	at := last.SavedAtMs
	if collection == "removed" {
		at = last.RemovedAtMs
	}
	return items[:n], (LibraryCursor{AtMs: at, Key: last.Collection + "/" + last.Candidate.CandidateID}).String(), nil
}

// ChangeSaved applies a local action or records the outcome of an explicitly
// requested native operation. It never calls a platform.
func (s *Service) ChangeSaved(ctx context.Context, p sourceapi.Principal, scope profile.Scope, collection, id string, change SavedChange) (SavedItem, error) {
	var result SavedItem
	if !savedCollection(collection) {
		return result, bad("invalid_collection", "unknown saved collection")
	}
	if err := s.authorize(ctx, p, scope); err != nil {
		return result, err
	}
	now := s.now().UnixMilli()
	var candidate sourceapi.Candidate
	if change.Action == "save" {
		c, err := s.sources.SourceCandidate(ctx, scope, id)
		if err != nil {
			apiErr, ok := sourceapi.AsAPIError(err)
			if !ok || apiErr.Code != "candidate_not_found" {
				return result, err
			}
		}
		candidate = c
	}
	err := s.store.LearningTx(ctx, func(tx Tx) error {
		var err error
		result, err = tx.ChangeSaved(ctx, scope, collection, id, candidate, change, now)
		return err
	})
	return result, err
}

func (s *Service) LibraryHistory(ctx context.Context, p sourceapi.Principal, scope profile.Scope, group, before string, n int) ([]HistoryItem, string, error) {
	cursor, err := libraryCursor(before, n)
	if err != nil {
		return nil, "", err
	}
	if group != "opened" && group != "shown" && group != "dismissed" {
		return nil, "", bad("invalid_history_group", "unknown recommendation history group")
	}
	if err := s.authorize(ctx, p, scope); err != nil {
		return nil, "", err
	}
	var items []HistoryItem
	err = s.store.LearningTx(ctx, func(tx Tx) error {
		var err error
		items, err = tx.LibraryHistory(ctx, scope, group, cursor, s.now().Add(-30*24*time.Hour).UnixMilli(), n+1)
		return err
	})
	if err != nil || len(items) <= n {
		return items, "", err
	}
	last := items[n-1]
	return items[:n], (LibraryCursor{AtMs: last.AtMs, Key: last.Candidate.CandidateID}).String(), nil
}

// Open records a deliberate open independently of the user's current feedback.
// The first open can teach the existing weak click signal for an unrated card.
func (s *Service) Open(ctx context.Context, p sourceapi.Principal, scope profile.Scope, runID string, rank int) error {
	run, err := s.ownedRun(ctx, p, scope, runID)
	if err != nil {
		return err
	}
	if rank < 1 || rank > run.Count {
		return sourceapi.Error(http.StatusNotFound, "entry_not_found", "recommendation rank was not found")
	}
	now := s.now().UnixMilli()
	return s.store.LearningTx(ctx, func(tx Tx) error {
		entries, err := tx.Entries(ctx, scope, runID, rank-1, 1)
		if err != nil {
			return err
		}
		if len(entries) != 1 || entries[0].Rank != rank {
			return sourceapi.Error(http.StatusNotFound, "entry_not_found", "recommendation rank was not found")
		}
		entry := entries[0]
		if err := tx.MarkOpen(ctx, scope, runID, rank, now); err != nil {
			return err
		}
		if entry.OpenedAtMs > 0 || entry.Feedback != "" {
			return nil
		}
		return tx.RecordFeedback(ctx, scope, runID, rank, profile.Evidence{
			Kind: "click", CandidateID: entry.Candidate.CandidateID,
			Topics: metadata(entry.Candidate.Metadata).topics(), AtMs: now,
		})
	})
}
