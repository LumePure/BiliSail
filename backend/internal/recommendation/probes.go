package recommendation

import (
	"context"
	"slices"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

// GenerateProbes proposes one adjacent interest and one possible avoidance.
// It only uses this account's candidate metadata and revisable evidence.
func (s *Service) GenerateProbes(ctx context.Context, p sourceapi.Principal, scope profile.Scope) (profile.View, error) {
	if err := s.authorize(ctx, p, scope); err != nil {
		return profile.View{}, err
	}
	var pool []sourceapi.Candidate
	err := s.scanCandidates(ctx, scope, func(item sourceapi.Candidate) error {
		pool = append(pool, item)
		return nil
	})
	if err != nil {
		return profile.View{}, err
	}
	return s.changeProfile(ctx, p, scope, func(snapshot *accountSnapshot, now int64) error {
		for _, probe := range proposeFromEvidence(pool, snapshot, now) {
			id, err := randomID()
			if err != nil {
				return err
			}
			probe.ID = id
			probe.AfterLedgerID = latestEvidence(snapshot.evidence)
			snapshot.state.Probes = append(snapshot.state.Probes, probe)
		}
		return nil
	})
}
func proposeFromEvidence(pool []sourceapi.Candidate, snapshot *accountSnapshot, now int64) []profile.Probe {
	var result []profile.Probe
	// Don't keep creating parallel unanswered hypotheses of the same kind.
	busy := map[string]bool{}
	for _, p := range snapshot.view.Probes {
		if p.Status == "active" || p.Status == "deferred" {
			busy[p.Kind] = true
		}
	}
	refs := make(map[string][]string, len(snapshot.view.Awareness))
	known := make(map[string]profile.Topic, len(snapshot.view.Interests))
	for _, a := range snapshot.view.Awareness {
		refs[a.Topic] = a.EvidenceIDs
	}
	for _, t := range snapshot.view.Interests {
		known[t.Name] = t
	}
	if !busy["interest"] && snapshot.view.Preferences.Exploration > 0 {
		var novel string
		var evidenceIDs []string
		best := -1.0
		for _, item := range pool {
			meta := metadata(item.Metadata)
			topics := meta.topics()
			if blocked(item, meta, *snapshot, now) || len(topics) < 2 {
				continue
			}
			var adjacent profile.Topic
			if slices.ContainsFunc(topics, func(name string) bool {
				t := known[name]
				if t.Polarity == "prefer" && t.State != "archived" && t.Weight > adjacent.Weight {
					adjacent = t
				}
				return t.Polarity == "avoid" && t.State != "archived"
			}) || adjacent.Weight == 0 {
				continue
			}
			for _, name := range topics {
				if known[name].Name != "" || checkProbe(snapshot, name, now) != nil {
					continue
				}
				if adjacent.Weight > best || adjacent.Weight == best && name < novel {
					novel, evidenceIDs, best = name, refs[adjacent.Name], adjacent.Weight
				}
			}
		}
		if novel != "" {
			probe := profile.NewProbe("", novel, "interest", now)
			probe.BasisIDs = evidenceIDs
			result = append(result, probe)
		}
	}
	if !busy["avoidance"] {
		var top profile.Topic
		for _, t := range snapshot.view.Interests {
			if t.Polarity != "avoid" || t.State == "archived" || t.Count < 2 || checkProbe(snapshot, t.Name, now) != nil {
				continue
			}
			if !slices.ContainsFunc(result, func(p profile.Probe) bool { return p.Topic == t.Name }) && t.Weight > top.Weight {
				top = t
			}
		}
		if top.Name != "" {
			probe := profile.NewProbe("", top.Name, "avoidance", now)
			probe.BasisIDs = refs[top.Name]
			result = append(result, probe)
		}
	}
	return result
}
