package recommendation

import (
	"context"
	"slices"
	"sort"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

type accountSnapshot struct {
	state         profile.State
	cursor        int64
	evidence      []profile.Evidence
	view          profile.View
	seen          map[string]bool
	resumedProbes []string
}

func normalizeEvent(kind string, m contentMetadata) string {
	if kind == "interaction" {
		kind = m.Action
	}
	switch kind {
	case "watch", "click":
		switch {
		case m.VideoDurationSeconds > 0 && m.WatchSeconds/m.VideoDurationSeconds >= 0.8:
			return "watch.completed"
		case m.WatchSeconds >= 30:
			return "watch.progress"
		case kind == "watch" && m.SourceHistory && m.VideoDurationSeconds > 0 && m.WatchSeconds >= 0:
			return "watch.quick"
		default:
			if kind == "watch" {
				return ""
			}
		}
	case "feedback":
		switch m.FeedbackType {
		case "retraction":
			if slices.Contains([]string{"like", "favorite", "follow"}, m.RetractedAction) {
				return "retract." + m.RetractedAction
			}
			return ""
		case "dismiss":
			return ""
		case "", "like", "dislike", "comment", "skip":
			return m.FeedbackType
		default:
			return ""
		}
	case "retraction":
		if slices.Contains([]string{"like", "favorite", "follow"}, m.RetractedAction) {
			return "retract." + m.RetractedAction
		}
	}
	if profile.Weight(kind) == 0 {
		return ""
	}
	return kind
}

func readSnapshot(ctx context.Context, tx Tx, scope profile.Scope, now int64) (accountSnapshot, error) {
	var snapshot accountSnapshot
	var err error
	snapshot.state, snapshot.cursor, err = tx.LoadProfile(ctx, scope)
	if err != nil {
		return snapshot, err
	}
	snapshot.evidence, err = tx.Evidence(ctx, scope, 0, -1)
	if err != nil {
		return snapshot, err
	}
	snapshot.resumedProbes = snapshot.state.ResumeDeferredProbes(now, latestEvidence(snapshot.evidence))
	if len(snapshot.resumedProbes) > 0 {
		if err := tx.SaveProfile(ctx, scope, snapshot.state, snapshot.cursor); err != nil {
			return snapshot, err
		}
	}
	profile.ApplySourceRetractions(snapshot.evidence)
	sort.SliceStable(snapshot.evidence, func(i, j int) bool { return snapshot.evidence[i].AtMs < snapshot.evidence[j].AtMs })
	snapshot.view = snapshot.state.Project(snapshot.evidence, snapshot.cursor, now)
	snapshot.seen = make(map[string]bool)
	for _, e := range snapshot.evidence {
		if e.RetractedAtMs != 0 || e.CandidateID == "" {
			continue
		}
		switch e.Kind {
		case "dislike", "hide":
			snapshot.seen[e.CandidateID] = true
		case "watch.completed":
			snapshot.seen[e.CandidateID] = true
		}
	}
	return snapshot, nil
}

func (s *Service) Profile(ctx context.Context, p sourceapi.Principal, scope profile.Scope) (profile.View, error) {
	return s.changeProfile(ctx, p, scope, nil)
}
func (s *Service) changeProfile(ctx context.Context, p sourceapi.Principal, scope profile.Scope, change func(*accountSnapshot, int64) error) (profile.View, error) {
	var view profile.View
	if err := s.prepare(ctx, p, scope); err != nil {
		return view, err
	}
	now := s.now().UnixMilli()
	err := s.store.LearningTx(ctx, func(tx Tx) error {
		state, err := readSnapshot(ctx, tx, scope, now)
		if err != nil {
			return err
		}
		view = state.view
		if change == nil {
			return nil
		}
		if err := change(&state, now); err != nil {
			return err
		}
		if err := tx.SaveProfile(ctx, scope, state.state, state.cursor); err != nil {
			return err
		}
		view = state.state.Project(state.evidence, state.cursor, now)
		return nil
	})
	return view, err
}
func (s *Service) Edit(ctx context.Context, p sourceapi.Principal, scope profile.Scope, edit profile.Edit) (profile.View, error) {
	if err := edit.Validate(); err != nil {
		return profile.View{}, bad("invalid_profile", err.Error())
	}
	return s.changeProfile(ctx, p, scope, func(snapshot *accountSnapshot, _ int64) error { snapshot.state.Manual.Merge(edit); return nil })
}
func (s *Service) Correct(ctx context.Context, p sourceapi.Principal, scope profile.Scope, c profile.Correction) (profile.View, error) {
	c.Topic = profile.NormalizeTopic(c.Topic)
	if c.Topic == "" || !slices.Contains([]string{"", "prefer", "avoid", "neutral"}, c.Polarity) {
		return profile.View{}, bad("invalid_correction", "topic and polarity are invalid")
	}
	return s.changeProfile(ctx, p, scope, func(snapshot *accountSnapshot, _ int64) error { snapshot.state.Correct(c); return nil })
}

func (s *Service) Evidence(ctx context.Context, p sourceapi.Principal, scope profile.Scope, after int64, limit int) ([]profile.Evidence, error) {
	if after < 0 || !validLimit(limit) {
		return nil, bad("invalid_page", "invalid evidence page")
	}
	if err := s.prepare(ctx, p, scope); err != nil {
		return nil, err
	}
	var items []profile.Evidence
	err := s.store.LearningTx(ctx, func(tx Tx) error {
		all, err := tx.Evidence(ctx, scope, 0, -1)
		if err != nil {
			return err
		}
		profile.ApplySourceRetractions(all)
		i, _ := slices.BinarySearchFunc(all, after, func(e profile.Evidence, id int64) int {
			if e.LedgerID <= id {
				return -1
			}
			return 1
		})
		items = all[i:min(i+limit, len(all))]
		return nil
	})
	return items, err
}
func (s *Service) RetractEvent(ctx context.Context, p sourceapi.Principal, scope profile.Scope, sequence int64) error {
	if sequence < 1 {
		return bad("invalid_sequence", "source sequence must be positive")
	}
	if err := s.prepare(ctx, p, scope); err != nil {
		return err
	}
	return s.store.LearningTx(ctx, func(tx Tx) error { return tx.RetractEvent(ctx, scope, sequence, s.now().UnixMilli()) })
}
func (s *Service) Propose(ctx context.Context, p sourceapi.Principal, scope profile.Scope, topic, kind string) (profile.Probe, error) {
	topic = profile.NormalizeTopic(topic)
	if topic == "" || (kind != "interest" && kind != "avoidance") {
		return profile.Probe{}, bad("invalid_probe", "probe needs a topic and an interest or avoidance kind")
	}
	id, err := randomID()
	if err != nil {
		return profile.Probe{}, err
	}
	var probe profile.Probe
	_, err = s.changeProfile(ctx, p, scope, func(snapshot *accountSnapshot, now int64) error {
		if err := checkProbe(snapshot, topic, now); err != nil {
			return err
		}
		probe = profile.NewProbe(id, topic, kind, now)
		probe.AfterLedgerID = latestEvidence(snapshot.evidence)
		for _, a := range snapshot.view.Awareness {
			if a.Topic == topic {
				probe.BasisIDs = a.EvidenceIDs
				break
			}
		}
		snapshot.state.Probes = append(snapshot.state.Probes, probe)
		return nil
	})
	return probe, err
}

func checkProbe(snapshot *accountSnapshot, topic string, now int64) error {
	if _, ok := snapshot.state.Corrections[topic]; ok {
		return conflict("manual_correction_exists", "release the manual correction before probing this topic")
	}
	for _, old := range snapshot.state.Probes {
		if old.Topic == topic && old.BlocksNew(now) {
			return conflict("probe_exists", "this topic already has a probe or is cooling down")
		}
	}
	return nil
}

func (s *Service) ProbeAction(ctx context.Context, p sourceapi.Principal, scope profile.Scope, id, action string) (profile.View, error) {
	if !slices.Contains([]string{"confirm", "reject", "defer", "restore"}, action) {
		return profile.View{}, bad("invalid_probe_action", "unknown probe action")
	}
	return s.changeProfile(ctx, p, scope, func(snapshot *accountSnapshot, now int64) error {
		for i, item := range snapshot.state.Probes {
			if item.ID != id {
				continue
			}
			if action == "restore" {
				if _, ok := snapshot.state.Corrections[item.Topic]; ok {
					return conflict("manual_correction_exists", "this topic has a manual correction")
				}
				for j, other := range snapshot.state.Probes {
					if j != i && other.Topic == item.Topic && other.BlocksNew(now) {
						return conflict("probe_exists", "another probe already covers this topic")
					}
				}
				if slices.Contains(snapshot.resumedProbes, item.ID) {
					return nil
				}
			}
			observed := item.Observe(snapshot.evidence, now)
			var updated profile.Probe
			var err error
			if observed.Status == "promoted" && action == "confirm" {
				updated = observed
				updated.Status, updated.UntilMs = "confirmed", 0
			} else {
				updated, err = item.Act(action, now)
			}
			if err != nil {
				return conflict("invalid_probe_status", err.Error())
			}
			if action == "restore" {
				updated.AfterLedgerID = latestEvidence(snapshot.evidence)
			}
			snapshot.state.Probes[i] = updated
			if action == "confirm" {
				snapshot.state.Correct(profile.Correction{Topic: item.Topic, Polarity: item.Polarity()})
			}
			return nil
		}
		return sourceapi.Error(404, "probe_not_found", "probe was not found")
	})
}

func latestEvidence(evidence []profile.Evidence) int64 {
	var id int64
	for _, e := range evidence {
		id = max(id, e.LedgerID)
	}
	return id
}

// Rebuild reprojects the saved facts, excluding retracted evidence, with the
// original manual overlay. The opt-in model refresh never runs under a DB lock.
func (s *Service) Rebuild(ctx context.Context, p sourceapi.Principal, scope profile.Scope, useModel bool) (profile.View, error) {
	if !useModel {
		return s.Profile(ctx, p, scope)
	}
	if err := s.authorize(ctx, p, scope); err != nil {
		return profile.View{}, err
	}
	unlock := s.lockFeedback(scope)
	defer unlock()
	config := s.config.Load()
	if config.providers.Profile == nil {
		return profile.View{}, unavailable("profile model")
	}
	if err := s.syncEvents(ctx, scope); err != nil {
		return profile.View{}, err
	}
	now := s.now().UnixMilli()
	var snapshot accountSnapshot
	err := s.store.LearningTx(ctx, func(tx Tx) error {
		var err error
		snapshot, err = readSnapshot(ctx, tx, scope, now)
		return err
	})
	if err != nil {
		return profile.View{}, err
	}
	active := sampleProfileEvidence(snapshot.evidence)
	if len(active) == 0 {
		return profile.View{}, conflict("no_profile_evidence", "no active evidence is available for inference")
	}
	call, cancel := context.WithTimeout(ctx, ModelInferenceBudget)
	defer cancel()
	inference, err := config.providers.Profile.Infer(call, InferenceRequest{Scope: scope, Evidence: active})
	if err := providerOutcome(call, "profile model", err); err != nil {
		return profile.View{}, err
	}
	if err := validateInference(inference, active); err != nil {
		return profile.View{}, err
	}
	var view profile.View
	err = s.store.LearningTx(ctx, func(tx Tx) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		current, err := readSnapshot(ctx, tx, scope, now)
		if err != nil {
			return err
		}
		if !sameEvidence(snapshot, &current) || !sameModelState(snapshot.state, current.state) {
			return conflict("profile_changed", "evidence changed during inference; retry rebuild")
		}
		if s.config.Load() != config {
			return conflict("ai_config_changed", "AI configuration changed during inference; retry rebuild")
		}
		current.state.Inferred = inference.Layers
		current.state.ModelEvidence = inference.EvidenceIDs
		current.state.ModelInterests = inference.Interests
		current.state.ModelInterestsLocal = inference.InterestsLocal
		current.state.FeedbackUpdates = nil
		if err := tx.SaveProfile(ctx, scope, current.state, current.cursor); err != nil {
			return err
		}
		checkpoint, err := tx.FeedbackLearning(ctx, scope)
		if err != nil {
			return err
		}
		included := make(map[string]bool, len(active))
		for _, e := range active {
			included[e.ID] = true
		}
		through := latestEvidence(snapshot.evidence)
		for _, e := range snapshot.evidence {
			if e.LedgerID > checkpoint.Cursor && contentFeedback(e) && !included[e.ID] {
				through = min(through, e.LedgerID-1)
			}
		}
		checkpoint.Cursor = max(checkpoint.Cursor, through)
		checkpoint.LastLearnedAtMs = now
		if err := tx.SaveFeedbackLearning(ctx, scope, checkpoint); err != nil {
			return err
		}
		view = current.state.Project(current.evidence, current.cursor, now)
		return nil
	})
	return view, err
}

func sameEvidence(a accountSnapshot, b *accountSnapshot) bool {
	if a.cursor != b.cursor || len(a.evidence) != len(b.evidence) {
		return false
	}
	for i, e := range a.evidence {
		if e.ID != b.evidence[i].ID || e.RetractedAtMs != b.evidence[i].RetractedAtMs || !slices.Equal(e.Topics, b.evidence[i].Topics) {
			return false
		}
	}
	return true
}
func validateInference(result Inference, evidence []profile.Evidence) error {
	if err := result.Layers.Validate(); err != nil {
		return invalidProvider("profile model")
	}
	ids := make(map[string]bool, len(evidence))
	for _, e := range evidence {
		ids[e.ID] = true
	}
	if len(result.Interests) > 24 {
		return invalidProvider("profile model")
	}
	topics := make(map[string]bool, len(result.Interests))
	for i, interest := range result.Interests {
		name := profile.NormalizeTopic(interest.Name)
		if name == "" || topics[name] || (interest.Polarity != "prefer" && interest.Polarity != "avoid") ||
			len(interest.EvidenceIDs) == 0 || len(interest.EvidenceIDs) > 20 {
			return invalidProvider("profile model")
		}
		topics[name] = true
		refs := make(map[string]bool, len(interest.EvidenceIDs))
		support := false
		for _, id := range interest.EvidenceIDs {
			if !ids[id] || refs[id] {
				return invalidProvider("profile model")
			}
			refs[id] = true
		}
		for _, event := range evidence {
			if refs[event.ID] && (interest.Polarity == "avoid" && profile.Weight(event.Kind) < 0 ||
				interest.Polarity == "prefer" && profile.Weight(event.Kind) > 0 && event.Kind != "watch.quick") {
				support = true
				break
			}
		}
		if !support {
			return invalidProvider("profile model")
		}
		result.Interests[i].Name = name
	}
	fields := map[string]bool{"core": result.Layers.Core != nil, "values": result.Layers.Values != nil,
		"roles": result.Layers.Roles != nil, "surface": result.Layers.Surface != nil, "preferences": result.Layers.Preferences != nil}
	for name, present := range fields {
		refs := result.EvidenceIDs[name]
		if present != (len(refs) > 0) || len(refs) > 20 {
			return invalidProvider("profile model")
		}
		for _, id := range refs {
			if !ids[id] {
				return invalidProvider("profile model")
			}
		}
	}
	for name := range result.EvidenceIDs {
		if !fields[name] {
			return invalidProvider("profile model")
		}
	}
	return nil
}
