package recommendation

import (
	"context"
	"fmt"
	"slices"
	"sort"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

type accountSnapshot struct {
	state    profile.State
	cursor   int64
	evidence []profile.Evidence
	view     profile.View
	seen     map[string]bool
}

// syncEvents reads outside the SQLite write transaction. Concurrent consumers
// compare the cursor before writing a whole page of facts and its checkpoint.
func (s *Service) syncEvents(ctx context.Context, scope profile.Scope) error {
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
		page, err := s.sources.ListEvents(ctx, scope.Principal, scope.Source, scope.Account, after, 100)
		if err != nil {
			return err
		}
		if len(page.Items) == 0 {
			return nil
		}
		if page.NextCursor <= after {
			return fmt.Errorf("source event cursor did not advance")
		}
		evidence := make([]profile.Evidence, 0, len(page.Items))
		candidates := make(map[string][]string)
		for _, e := range page.Items {
			meta := metadata(e.Metadata)
			kind := normalizeEvent(e.EventType, meta)
			if kind == "" {
				continue
			}
			var topics []string
			id := e.CandidateID
			if id == "" && meta.PlatformItemID != "" && len(meta.PlatformItemID) <= 256 {
				id = scope.Source + ":" + meta.PlatformItemID
			}
			if id != "" {
				var ok bool
				topics, ok = candidates[id]
				if !ok {
					c, err := s.sources.SourceCandidate(ctx, scope, id)
					apiErr, known := sourceapi.AsAPIError(err)
					if err != nil && (e.CandidateID != "" || !known || apiErr.Code != "candidate_not_found") {
						return err
					}
					if err == nil {
						topics = metadata(c.Metadata).topics()
					}
					candidates[id] = topics
				}
			}
			topics = mergeTopics(topics, meta.topics())
			if e.EventType == "search" && len(topics) == 0 {
				topics = mergeTopics(nil, []string{meta.Query})
			}
			evidence = append(evidence, profile.Evidence{ID: e.EventID, Sequence: e.Sequence, CandidateID: id, Kind: kind, Topics: topics, AtMs: min(e.OccurredAtMs, e.ReceivedAtMs)})
		}
		var next int64
		if err := s.store.LearningTx(ctx, func(tx Tx) error {
			state, cursor, err := tx.LoadProfile(ctx, scope)
			if err != nil {
				return err
			}
			next = cursor
			if cursor != after {
				return nil
			}
			for _, e := range evidence {
				if err := tx.AppendEvent(ctx, scope, e); err != nil {
					return err
				}
			}
			next = page.NextCursor
			return tx.SaveProfile(ctx, scope, state, next)
		}); err != nil {
			return err
		}
		after = next
	}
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
		case "", "like", "dislike", "comment":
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
	if s.providers.Profile == nil {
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
	active := make([]profile.Evidence, 0, 100)
	for i := len(snapshot.evidence) - 1; i >= 0 && len(active) < 100; i-- {
		if snapshot.evidence[i].RetractedAtMs == 0 {
			e := snapshot.evidence[i]
			e.Topics = slices.Clone(e.Topics)
			active = append(active, e)
		}
	}
	if len(active) == 0 {
		return profile.View{}, conflict("no_profile_evidence", "no active evidence is available for inference")
	}
	call, cancel := context.WithTimeout(ctx, modelBudget)
	defer cancel()
	inference, err := s.providers.Profile.Infer(call, InferenceRequest{Scope: scope, Evidence: active})
	if err != nil || call.Err() != nil {
		return profile.View{}, failed("profile model")
	}
	if err := validateInference(inference, active); err != nil {
		return profile.View{}, err
	}
	return s.changeProfile(ctx, p, scope, func(current *accountSnapshot, _ int64) error {
		if !sameEvidence(snapshot, current) {
			return conflict("profile_changed", "evidence changed during inference; retry rebuild")
		}
		current.state.Inferred = inference.Layers
		current.state.ModelEvidence = inference.EvidenceIDs
		return nil
	})
}

func sameEvidence(a accountSnapshot, b *accountSnapshot) bool {
	if a.cursor != b.cursor || len(a.evidence) != len(b.evidence) {
		return false
	}
	for i, e := range a.evidence {
		if e.ID != b.evidence[i].ID || e.RetractedAtMs != b.evidence[i].RetractedAtMs {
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
