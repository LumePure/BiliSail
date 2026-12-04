package profile

import (
	"errors"
	"slices"
)

type Probe struct {
	ID                 string   `json:"id"`
	Topic              string   `json:"topic"`
	Kind               string   `json:"kind"`
	Status             string   `json:"status"`
	CreatedAtMs        int64    `json:"createdAtMs"`
	UntilMs            int64    `json:"untilMs"`
	Defers             int      `json:"defers"`
	EvidenceIDs        []string `json:"evidenceIds,omitempty"`
	BasisIDs           []string `json:"basisIds,omitempty"`
	AfterLedgerID      int64    `json:"afterLedgerId,omitempty"`
	ObservationStartMs int64    `json:"observationStartMs"`
}

func NewProbe(id, topic, kind string, now int64) Probe {
	return Probe{ID: id, Topic: topic, Kind: kind, Status: "active", CreatedAtMs: now, UntilMs: now + probeTTL(kind), ObservationStartMs: now}
}

func probeTTL(kind string) int64 {
	if kind == "interest" {
		return 14 * DayMs
	}
	return 3 * DayMs
}

// Observe never turns a behavioral hypothesis into a manual verdict. A
// promotion can disappear when supporting evidence is retracted.
func (p Probe) Observe(facts []Evidence, now int64) Probe {
	current := p.At(now)
	if p.Status != "active" {
		return current
	}
	start, end := p.ObservationStartMs, p.UntilMs
	ids := make([]string, 0, 3)
	current.EvidenceIDs = nil
	for _, e := range facts {
		if e.RetractedAtMs == 0 && slices.Contains(p.BasisIDs, e.ID) {
			current.EvidenceIDs = append(current.EvidenceIDs, e.ID)
		}
	}
	items := make(map[string]bool)
	for _, e := range facts {
		if e.AtMs < start || e.AtMs >= end || e.AtMs > now || e.RetractedAtMs != 0 ||
			e.CandidateID == "" || e.LedgerID <= p.AfterLedgerID || items[e.CandidateID] || !slices.Contains(e.Topics, p.Topic) {
			continue
		}
		w := Weight(e.Kind)
		if (p.Kind == "interest" && w >= 1) || (p.Kind == "avoidance" && w < 0) {
			items[e.CandidateID] = true
			ids = append(ids, e.ID)
			if len(ids) >= 3 {
				current.Status = "promoted"
				break
			}
		}
	}
	current.EvidenceIDs = append(current.EvidenceIDs, ids...)
	return current
}
func (p Probe) At(now int64) Probe {
	if p.Status == "deferred" && now >= p.UntilMs {
		return p.activate(now)
	}
	if p.Status == "active" && now >= p.UntilMs {
		p.Status = "expired"
		p.UntilMs += 7 * DayMs
	}
	return p
}

func (p Probe) activate(now int64) Probe {
	p.Status, p.UntilMs = "active", now+probeTTL(p.Kind)
	p.ObservationStartMs = now
	p.EvidenceIDs = nil
	return p
}

// ResumeDeferredProbes opens one persistent window on observation, not at the
// elapsed snooze deadline. Existing facts cannot promote the renewed probe.
func (s *State) ResumeDeferredProbes(now, latestLedgerID int64) []string {
	var resumed []string
	for i, p := range s.Probes {
		if p.Status == "deferred" && now >= p.UntilMs {
			p = p.activate(now)
			p.AfterLedgerID = latestLedgerID
			s.Probes[i] = p
			resumed = append(resumed, p.ID)
		}
	}
	return resumed
}
func (p Probe) Polarity() string {
	if p.Kind == "avoidance" {
		return "avoid"
	}
	return "prefer"
}
func (p Probe) Act(action string, now int64) (Probe, error) {
	p = p.At(now)
	switch {
	case action == "confirm" && p.Status == "active":
		p.Status, p.UntilMs = "confirmed", 0
	case action == "reject" && (p.Status == "active" || p.Status == "deferred"):
		p.Status, p.UntilMs = "rejected", now+30*DayMs
	case action == "defer" && p.Status == "active":
		p.Defers++
		switch p.Defers {
		case 1, 2:
			p.Status, p.UntilMs = "deferred", now+int64(7*p.Defers)*DayMs
		default:
			p.Status, p.UntilMs = "expired", now+30*DayMs
		}
	case action == "restore" && (p.Status == "expired" || p.Status == "rejected" || p.Status == "deferred"):
		p = p.activate(now)
	default:
		return p, errors.New("action is not available for the current probe status")
	}
	return p, nil
}

func (p Probe) BlocksNew(now int64) bool {
	p = p.At(now)
	return p.Status == "active" || p.Status == "deferred" ||
		((p.Status == "expired" || p.Status == "rejected") && now < p.UntilMs)
}
