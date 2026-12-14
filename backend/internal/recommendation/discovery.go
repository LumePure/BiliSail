package recommendation

import (
	"context"
	"slices"
	"sort"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

// DiscoveryHints are inputs for a source-owned discoverer, not search results
// or authorization to execute a task on the user's platform account.
type DiscoveryHints struct {
	Keywords         []string `json:"keywords"`
	Related          []string `json:"relatedCandidateIds"`
	Explore          []string `json:"explore"`
	Avoid            []string `json:"avoid"`
	UseRanking       bool     `json:"useRanking"`
	KeywordState     string   `json:"keywordState,omitempty"`
	KeywordErrorCode string   `json:"keywordErrorCode,omitempty"`
	PendingKeywords  int      `json:"pendingKeywords"`
	PendingExplore   int      `json:"pendingExplore"`
	PoolAvailable    int      `json:"poolAvailable"`
}

func (s *Service) Discovery(ctx context.Context, p sourceapi.Principal, scope profile.Scope) (DiscoveryHints, error) {
	return s.keywordDiscovery(ctx, p, scope, 0)
}
func discoveryHints(s accountSnapshot) DiscoveryHints {
	h := DiscoveryHints{Keywords: []string{}, Related: []string{}, Explore: []string{}, Avoid: []string{}, UseRanking: true}
	ranked := slices.Clone(s.view.Interests)
	sort.SliceStable(ranked, func(i, j int) bool {
		a, b := ranked[i], ranked[j]
		if a.Manual != b.Manual {
			return a.Manual
		}
		if a.Inferred != b.Inferred {
			return a.Inferred
		}
		return a.Weight > b.Weight
	})
	excluded := make(map[string]bool)
	for _, topic := range ranked {
		if topic.Manual && topic.Polarity == "avoid" {
			excluded[topic.Name] = true
			h.Avoid = append(h.Avoid, topic.Name)
		}
		if !topic.LocalOnly && topic.Polarity == "prefer" && topic.State != "archived" && len(h.Keywords) < 8 {
			h.Keywords = append(h.Keywords, topic.Name)
		}
	}
	if s.view.Preferences.Exploration > 0 {
		for _, p := range s.view.Probes {
			if p.Kind == "interest" && p.Status == "active" && !excluded[p.Topic] && len(h.Explore) < 4 {
				h.Explore = append(h.Explore, p.Topic)
			}
		}
	}
	negative := make(map[string]bool)
	for _, e := range s.evidence {
		if e.RetractedAtMs == 0 && (e.Kind == "dislike" || e.Kind == "hide") {
			negative[e.CandidateID] = true
		}
	}
	for i := len(s.evidence) - 1; i >= 0 && len(h.Related) < 12; i-- {
		e := s.evidence[i]
		if e.RetractedAtMs != 0 || profile.Weight(e.Kind) < 1 || e.CandidateID == "" || negative[e.CandidateID] ||
			slices.Contains(h.Related, e.CandidateID) || slices.ContainsFunc(e.Topics, func(t string) bool { return excluded[t] }) {
			continue
		}
		h.Related = append(h.Related, e.CandidateID)
	}
	return h
}
