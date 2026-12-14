package profile

import "slices"

func (s State) withFeedback(evidence []Evidence) State {
	if len(s.FeedbackUpdates) == 0 {
		return s
	}
	active := make(map[string]bool, len(evidence))
	for _, e := range evidence {
		active[e.ID] = e.RetractedAtMs == 0 && Weight(e.Kind) != 0
	}
	provenance := make(map[string][]string, len(s.ModelEvidence))
	for layer, refs := range s.ModelEvidence {
		provenance[layer] = refs
	}
	s.ModelEvidence = provenance
	s.ModelInterests = slices.DeleteFunc(slices.Clone(s.ModelInterests), func(interest InferredInterest) bool {
		return len(interest.EvidenceIDs) == 0 || slices.ContainsFunc(interest.EvidenceIDs, func(id string) bool { return !active[id] })
	})
	for _, update := range s.FeedbackUpdates {
		layers := update.Layers
		fields := map[string]bool{"core": layers.Core != nil, "values": layers.Values != nil,
			"roles": layers.Roles != nil, "surface": layers.Surface != nil, "preferences": layers.Preferences != nil}
		for layer, present := range fields {
			refs := update.EvidenceIDs[layer]
			valid := present && len(refs) > 0 && !slices.ContainsFunc(refs, func(id string) bool { return !active[id] })
			if valid {
				provenance[layer] = refs
				continue
			}
			switch layer {
			case "core":
				layers.Core = nil
			case "values":
				layers.Values = nil
			case "roles":
				layers.Roles = nil
			case "surface":
				layers.Surface = nil
			case "preferences":
				layers.Preferences = nil
			}
		}
		s.Inferred.Merge(layers)
		for _, interest := range update.Interests {
			interest.EvidenceIDs = slices.DeleteFunc(slices.Clone(interest.EvidenceIDs), func(id string) bool { return !active[id] })
			if len(interest.EvidenceIDs) == 0 {
				continue
			}
			i := slices.IndexFunc(s.ModelInterests, func(item InferredInterest) bool {
				return item.Name == interest.Name && item.Polarity == interest.Polarity
			})
			if i < 0 {
				s.ModelInterests = append(s.ModelInterests, interest)
			} else {
				refs := slices.Clone(s.ModelInterests[i].EvidenceIDs)
				for _, id := range interest.EvidenceIDs {
					if !slices.Contains(refs, id) {
						refs = append(refs, id)
					}
				}
				s.ModelInterests[i].EvidenceIDs = refs
			}
			s.ModelInterestsLocal = s.ModelInterestsLocal || update.InterestsLocal
		}
	}
	return s
}
