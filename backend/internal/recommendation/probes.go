package recommendation

import (
	"context"
	"net/http"
	"reflect"
	"slices"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

// GenerateProbes proposes one adjacent interest and one possible avoidance.
// It only uses this account's candidate metadata and revisable evidence.
func (s *Service) GenerateProbes(ctx context.Context, p sourceapi.Principal, scope profile.Scope) (profile.View, error) {
	return s.GenerateProbesWithModel(ctx, p, scope, false)
}

func (s *Service) GenerateProbesWithModel(ctx context.Context, p sourceapi.Principal, scope profile.Scope, useModel bool) (profile.View, error) {
	if err := s.prepare(ctx, p, scope); err != nil {
		return profile.View{}, err
	}
	now := s.now().UnixMilli()
	var basis accountSnapshot
	err := s.store.LearningTx(ctx, func(tx Tx) error {
		var err error
		basis, err = readSnapshot(ctx, tx, scope, now)
		return err
	})
	if err != nil {
		return profile.View{}, err
	}
	var probes []profile.Probe
	if useModel {
		probes, err = s.proposeWithModel(ctx, scope, basis, now)
	} else {
		probes, err = s.proposeFromEvidence(ctx, scope, basis, now)
	}
	if err != nil {
		return profile.View{}, err
	}
	if len(probes) == 0 {
		return basis.view, nil
	}
	return s.changeProfile(ctx, p, scope, func(snapshot *accountSnapshot, now int64) error {
		// The source scan runs outside the transaction. Do not commit hypotheses
		// made from an earlier profile or evidence if they changed during the scan.
		if !reflect.DeepEqual(basis.state, snapshot.state) || !sameEvidence(basis, snapshot) {
			return conflict("profile_changed", "profile changed during probe generation; retry")
		}
		for _, proposal := range probes {
			id, err := randomID()
			if err != nil {
				return err
			}
			probe := profile.NewProbe(id, proposal.Topic, proposal.Kind, now)
			probe.BasisIDs = proposal.BasisIDs
			probe.AfterLedgerID = latestEvidence(snapshot.evidence)
			snapshot.state.Probes = append(snapshot.state.Probes, probe)
		}
		return nil
	})
}

func (s *Service) proposeWithModel(ctx context.Context, scope profile.Scope, basis accountSnapshot, now int64) ([]profile.Probe, error) {
	model := s.config.Load().providers.Probes
	if model == nil {
		return nil, unavailable("profile probe model")
	}
	evidence := make([]profile.Evidence, 0, 100)
	known := make(map[string]bool)
	for i := len(basis.evidence) - 1; i >= 0 && len(evidence) < 100; i-- {
		item := basis.evidence[i]
		if item.RetractedAtMs == 0 {
			known[item.ID] = true
			evidence = append(evidence, item)
		}
	}
	if len(evidence) == 0 {
		return nil, conflict("no_profile_evidence", "no active evidence is available for inference")
	}
	call, cancel := context.WithTimeout(ctx, ModelInferenceBudget)
	defer cancel()
	inferred, err := model.InferProbes(call, ProbeInferenceRequest{Scope: scope, Profile: basis.view, Evidence: evidence})
	if err := providerOutcome(call, "probe model", err); err != nil {
		return nil, err
	}
	if len(inferred) > 2 {
		return nil, invalidProvider("probe model")
	}
	proposals := make([]profile.Probe, 0, 2)
	kinds, topics := make(map[string]bool), make(map[string]bool)
	for _, item := range inferred {
		topic := profile.NormalizeTopic(item.Topic)
		if topic == "" || (item.Kind != "interest" && item.Kind != "avoidance") || kinds[item.Kind] || topics[topic] ||
			len(item.EvidenceIDs) == 0 || len(item.EvidenceIDs) > 20 {
			return nil, invalidProvider("probe model")
		}
		kinds[item.Kind], topics[topic] = true, true
		for _, id := range item.EvidenceIDs {
			if !known[id] {
				return nil, invalidProvider("probe model")
			}
		}
		if checkProbe(&basis, topic, now) != nil ||
			item.Kind == "interest" && basis.view.Preferences.Exploration == 0 ||
			slices.ContainsFunc(basis.view.Probes, func(p profile.Probe) bool {
				return p.Topic == topic && p.Status == "rejected" ||
					p.Kind == item.Kind && (p.Status == "active" || p.Status == "deferred")
			}) {
			continue
		}
		proposals = append(proposals, profile.Probe{Topic: topic, Kind: item.Kind, BasisIDs: item.EvidenceIDs})
	}
	return proposals, nil
}
func (s *Service) proposeFromEvidence(ctx context.Context, scope profile.Scope, snapshot accountSnapshot, now int64) ([]profile.Probe, error) {
	var result []profile.Probe
	// Don't keep creating parallel unanswered hypotheses of the same kind.
	busy := map[string]bool{}
	for _, p := range snapshot.view.Probes {
		if p.Status == "active" || p.Status == "deferred" {
			busy[p.Kind] = true
		}
	}
	// Rejection is a durable decision about automatic proposals. Manual
	// proposals still use the existing finite cooldown; restore keeps its ID.
	blockedTopics := make(map[string]bool, len(snapshot.state.Corrections))
	for topic := range snapshot.state.Corrections {
		blockedTopics[topic] = true
	}
	for _, p := range snapshot.state.Probes {
		if p.Status == "rejected" || p.BlocksNew(now) {
			blockedTopics[p.Topic] = true
		}
	}
	refs := make(map[string][]string, len(snapshot.view.Awareness))
	known := make(map[string]profile.Topic, len(snapshot.view.Interests))
	for _, a := range snapshot.view.Awareness {
		refs[a.Topic] = a.EvidenceIDs
	}
	hasAnchor := false
	for _, t := range snapshot.view.Interests {
		known[t.Name] = t
		hasAnchor = hasAnchor || t.Polarity == "prefer" && t.State != "archived" && t.Weight > 0
	}
	if hasAnchor && !busy["interest"] && snapshot.view.Preferences.Exploration > 0 {
		var novel string
		var evidenceIDs []string
		best := -1.0
		remainingBytes := maxCandidateSnapshotBytes
		complete, err := s.scanCandidates(ctx, scope, func(item sourceapi.Candidate) error {
			remainingBytes -= candidatePayloadBytes(item)
			if remainingBytes < 0 {
				return sourceapi.Error(http.StatusRequestEntityTooLarge, "candidate_snapshot_too_large", "probe candidate scan exceeds 16 MiB")
			}
			meta := metadata(item.Metadata)
			topics := meta.topics()
			if len(topics) < 2 || blocked(item, meta, snapshot, now) {
				return nil
			}
			var adjacent profile.Topic
			if slices.ContainsFunc(topics, func(name string) bool {
				t := known[name]
				if t.Polarity == "prefer" && t.State != "archived" && t.Weight > adjacent.Weight {
					adjacent = t
				}
				return t.Polarity == "avoid" && t.State != "archived"
			}) || adjacent.Weight == 0 {
				return nil
			}
			for _, name := range topics {
				if known[name].Name != "" || blockedTopics[name] {
					continue
				}
				if adjacent.Weight > best || adjacent.Weight == best && name < novel {
					novel, evidenceIDs, best = name, refs[adjacent.Name], adjacent.Weight
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		if !complete {
			return nil, sourceapi.Error(http.StatusRequestEntityTooLarge, "candidate_scan_limit_exceeded", "probe candidate scan exceeds 2000 candidates")
		}
		if novel != "" {
			result = append(result, profile.Probe{Topic: novel, Kind: "interest", BasisIDs: evidenceIDs})
		}
	}
	if !busy["avoidance"] {
		var top profile.Topic
		for _, t := range snapshot.view.Interests {
			if t.Polarity != "avoid" || t.State == "archived" || t.Count < 2 || blockedTopics[t.Name] {
				continue
			}
			if !slices.ContainsFunc(result, func(p profile.Probe) bool { return p.Topic == t.Name }) && t.Weight > top.Weight {
				top = t
			}
		}
		if top.Name != "" {
			result = append(result, profile.Probe{Topic: top.Name, Kind: "avoidance", BasisIDs: refs[top.Name]})
		}
	}
	return result, nil
}
