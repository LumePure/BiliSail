package recommendation

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

const eventPageSize = 100
const replayPagesPerCall = 10

// syncEvents reads outside the SQLite write transaction. Each page and its
// checkpoint commit together after the consumer verifies its cursor.
func (s *Service) syncEvents(ctx context.Context, scope profile.Scope) error {
	if err := s.replaySourceEvents(ctx, scope); err != nil {
		return err
	}
	var after int64
	err := s.store.LearningTx(ctx, func(tx Tx) error {
		_, cursor, err := tx.LoadProfile(ctx, scope)
		after = cursor
		return err
	})
	if err != nil {
		return err
	}
	for {
		page, err := s.eventPage(ctx, scope, after)
		if err != nil {
			return err
		}
		if len(page.Items) == 0 {
			return nil
		}
		evidence, err := s.eventEvidence(ctx, scope, page.Items)
		if err != nil {
			return err
		}
		var next int64
		if err := s.store.LearningTx(ctx, func(tx Tx) error {
			state, cursor, err := tx.LoadProfile(ctx, scope)
			next = cursor
			if err != nil || cursor != after {
				return err
			}
			if err := appendSourceEvidence(ctx, tx, scope, evidence); err != nil {
				return err
			}
			next = page.NextCursor
			return tx.SaveProfile(ctx, scope, state, next)
		}); err != nil {
			return err
		}
		after = next
	}
}

func (s *Service) replaySourceEvents(ctx context.Context, scope profile.Scope) error {
	var after, through int64
	err := s.store.LearningTx(ctx, func(tx Tx) error {
		var err error
		after, through, err = tx.SourceReplay(ctx, scope)
		return err
	})
	if err != nil {
		return err
	}
	for pages := 0; after < through && pages < replayPagesPerCall; pages++ {
		page, err := s.eventPage(ctx, scope, after)
		if err != nil {
			return err
		}
		// The migration snapshots each old cursor once. Events accepted after
		// that point are consumed by the ordinary forward cursor.
		end := len(page.Items)
		for end > 0 && page.Items[end-1].Sequence > through {
			end--
		}
		next := through
		if len(page.Items) > 0 {
			next = min(page.NextCursor, through)
		}
		evidence, err := s.eventEvidence(ctx, scope, page.Items[:end])
		if err != nil {
			return err
		}
		if err := s.store.LearningTx(ctx, func(tx Tx) error {
			current, _, err := tx.SourceReplay(ctx, scope)
			if err != nil {
				return err
			}
			if current != after {
				next = current
				return nil
			}
			if err := appendSourceEvidence(ctx, tx, scope, evidence); err != nil {
				return err
			}
			return tx.SaveSourceReplay(ctx, scope, next)
		}); err != nil {
			return err
		}
		after = next
	}
	if after < through {
		return sourceapi.Error(http.StatusServiceUnavailable, "source_replay_pending", "historical source evidence replay is still in progress; retry the request")
	}
	return nil
}

func (s *Service) eventPage(ctx context.Context, scope profile.Scope, after int64) (sourceapi.EventPage, error) {
	page, err := s.sources.ListEvents(ctx, scope.Principal, scope.Source, scope.Account, after, eventPageSize)
	if err == nil && len(page.Items) > 0 && page.NextCursor <= after {
		return page, fmt.Errorf("source event cursor did not advance")
	}
	return page, err
}

func appendSourceEvidence(ctx context.Context, tx Tx, scope profile.Scope, evidence []profile.Evidence) error {
	for _, e := range evidence {
		if err := tx.AppendEvent(ctx, scope, e); err != nil {
			return err
		}
	}
	return nil
}

// CandidateTopics projects the source taxonomy used by candidate-linked evidence.
func CandidateTopics(raw json.RawMessage) []string {
	return metadata(raw).topics()
}

func (s *Service) eventEvidence(ctx context.Context, scope profile.Scope, events []sourceapi.Event) ([]profile.Evidence, error) {
	type cachedCandidate struct {
		kind, platformID string
		topics           []string
	}
	evidence := make([]profile.Evidence, 0, len(events))
	candidates := make(map[string]cachedCandidate)
	for _, e := range events {
		meta := metadata(e.Metadata)
		kind := normalizeEvent(e.EventType, meta)
		if kind == "" {
			continue
		}
		var topics []string
		id, candidateKind := eventCandidateIdentity(scope, e.CandidateID, kind, meta)
		if id != "" {
			c, ok := candidates[id]
			if !ok {
				item, err := s.sources.SourceCandidate(ctx, scope, id)
				apiErr, known := sourceapi.AsAPIError(err)
				if err != nil && (!known || apiErr.Code != "candidate_not_found") {
					return nil, err
				}
				if err == nil {
					c = cachedCandidate{kind: item.Kind, platformID: item.PlatformItemID, topics: CandidateTopics(item.Metadata)}
				}
				candidates[id] = c
			}
			switch {
			case c.kind == "" && e.CandidateID != "":
				return nil, sourceapi.Error(http.StatusNotFound, "candidate_not_found", "candidate was not found in this account")
			case candidateKind != "" && (c.kind != candidateKind || id != scope.Source+":"+c.platformID),
				strings.HasPrefix(kind, "retract.") && c.kind == "":
				id = ""
			default:
				topics = c.topics
			}
		}
		topics = mergeTopics(topics, meta.topics())
		if e.EventType == "search" && len(topics) == 0 {
			topics = mergeTopics(nil, []string{meta.Query})
		}
		evidence = append(evidence, profile.Evidence{
			ID: e.EventID, Sequence: e.Sequence, CandidateID: id, Kind: kind, Topics: topics,
			AtMs: min(e.OccurredAtMs, e.ReceivedAtMs), SourceOccurredAtMs: e.OccurredAtMs,
			SourceActionDomain: eventActionDomain(scope.Source, e.EventType, meta),
		})
	}
	return evidence, nil
}

func eventActionDomain(source, eventType string, m contentMetadata) profile.SourceActionDomain {
	if m.EventNamespace == "recommendation" || m.ProfileUpdateOwner == "content_feedback" || m.RecommendationID > 0 {
		return profile.RecommendationFeedback
	}
	if eventType == "feedback" || (eventType == "interaction" && m.Action == "feedback") {
		if m.FeedbackType != "retraction" {
			return profile.LegacyFeedback
		}
		// Earlier non-Bilibili direct feedback used this shape for both facts.
		// The Bilibili collector uses it to undo a site action instead.
		if source != "bilibili" && eventType == "feedback" {
			return profile.LegacyFeedback
		}
	}
	return profile.SiteAction
}

var biliVideoID = regexp.MustCompile(`^(?:BV[A-Za-z0-9]{10}|av[1-9][0-9]{0,19})$`)
var biliCreatorID = regexp.MustCompile(`^[1-9][0-9]{0,19}$`)

func eventCandidateIdentity(scope profile.Scope, explicit, kind string, m contentMetadata) (id, candidateKind string) {
	if scope.Source != "bilibili" {
		if explicit != "" {
			if strings.HasPrefix(kind, "retract.") && m.PlatformItemID != "" && explicit != scope.Source+":"+m.PlatformItemID {
				return "", ""
			}
			return explicit, ""
		}
		if m.PlatformItemID != "" && len(m.PlatformItemID) <= 256 && !strings.Contains(m.PlatformItemID, "://") {
			return scope.Source + ":" + m.PlatformItemID, ""
		}
		return "", ""
	}
	if explicit != "" && (!strings.HasPrefix(kind, "retract.") || (m.PlatformItemID == "" && m.BVID == "" && m.URL == "")) {
		return explicit, ""
	}
	pattern := biliVideoID
	candidateKind = "video"
	if kind == "follow" || kind == "retract.follow" {
		pattern = biliCreatorID
		candidateKind = "creator"
	}
	urlID := ""
	if m.URL != "" {
		urlID = biliItemFromURL(m.URL, candidateKind)
		if urlID == "" {
			return "", ""
		}
	}
	for _, value := range []string{m.PlatformItemID, m.BVID, urlID} {
		if value == "" {
			continue
		}
		if !pattern.MatchString(value) || (id != "" && id != value) {
			return "", ""
		}
		id = value
	}
	if id == "" || (explicit != "" && explicit != scope.Source+":"+id) {
		return "", ""
	}
	return scope.Source + ":" + id, candidateKind
}

func biliItemFromURL(raw, kind string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil {
		return ""
	}
	host := strings.ToLower(u.Host)
	path := strings.TrimSuffix(u.EscapedPath(), "/")
	if kind == "creator" && host == "space.bilibili.com" {
		return strings.TrimPrefix(path, "/")
	}
	if kind == "video" && (host == "www.bilibili.com" || host == "m.bilibili.com" || host == "bilibili.com") {
		if id, ok := strings.CutPrefix(path, "/video/"); ok {
			return id
		}
	}
	return ""
}
