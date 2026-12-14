package profile

import (
	"errors"
	"math"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type Scope struct {
	Principal string `json:"-"`
	Source    string `json:"sourceId"`
	Account   string `json:"accountId"`
}

type Core struct {
	Portrait  string   `json:"portrait"`
	Traits    []string `json:"traits"`
	DeepNeeds []string `json:"deepNeeds"`
}
type Values struct {
	Principles []string `json:"principles"`
	Drivers    []string `json:"drivers"`
}
type Roles struct {
	Roles        []string `json:"roles"`
	LifeStage    string   `json:"lifeStage"`
	CurrentPhase string   `json:"currentPhase"`
}
type Surface struct {
	CognitiveStyle []string `json:"cognitiveStyle"`
	PreferredPace  string   `json:"preferredPace"`
	Context        string   `json:"context"`
}
type Preferences struct {
	Exploration       float64  `json:"exploration"`
	PreferredDuration string   `json:"preferredDuration"`
	FavoriteCreators  []string `json:"favoriteCreators"`
}
type Edit struct {
	Core        *Core        `json:"core,omitempty"`
	Values      *Values      `json:"values,omitempty"`
	Roles       *Roles       `json:"roles,omitempty"`
	Surface     *Surface     `json:"surface,omitempty"`
	Preferences *Preferences `json:"preferences,omitempty"`
}
type Correction struct {
	Topic    string `json:"topic"`
	Polarity string `json:"polarity"` // prefer, avoid, neutral, or empty (release)
}
type Topic struct {
	Name      string  `json:"name"`
	Polarity  string  `json:"polarity"`
	State     string  `json:"state"`
	Weight    float64 `json:"weight"`
	Count     int     `json:"evidenceCount"`
	LastAtMs  int64   `json:"lastEvidenceAtMs,omitempty"`
	Manual    bool    `json:"manual"`
	LocalOnly bool    `json:"-"`
	Inferred  bool    `json:"-"`
}

type InferredInterest struct {
	Name        string   `json:"name"`
	Polarity    string   `json:"polarity"`
	EvidenceIDs []string `json:"evidenceIds"`
}
type Evidence struct {
	LedgerID      int64    `json:"ledgerId"`
	ID            string   `json:"id"`
	Sequence      int64    `json:"sequence,omitempty"`
	CandidateID   string   `json:"candidateId,omitempty"`
	Kind          string   `json:"kind"`
	Topics        []string `json:"topics"`
	AtMs          int64    `json:"atMs"`
	RetractedAtMs int64    `json:"retractedAtMs,omitempty"`
	// These fields preserve source causality and stay out of the evidence wire format.
	SourceOccurredAtMs int64              `json:"-"`
	SourceActionDomain SourceActionDomain `json:"-"`
}

type SourceActionDomain int

const (
	SiteAction SourceActionDomain = iota
	LegacyFeedback
	RecommendationFeedback
)

type Awareness struct {
	Topic       string   `json:"topic"`
	State       string   `json:"state"`
	EvidenceIDs []string `json:"evidenceIds"`
}
type Insight struct {
	Topic       string   `json:"topic"`
	Polarity    string   `json:"polarity"`
	Confidence  float64  `json:"confidence"`
	Verdict     string   `json:"verdict"`
	EvidenceIDs []string `json:"evidenceIds"`
}
type View struct {
	Core          Core                `json:"core"`
	Values        Values              `json:"values"`
	Interests     []Topic             `json:"interests"`
	Roles         Roles               `json:"roles"`
	Surface       Surface             `json:"surface"`
	Preferences   Preferences         `json:"preferences"`
	Awareness     []Awareness         `json:"awareness"`
	Insights      []Insight           `json:"insights"`
	Probes        []Probe             `json:"probes"`
	SourceCursor  int64               `json:"sourceCursor"`
	LayerEvidence map[string][]string `json:"layerEvidence"`
}

// State stores the editable overlay separately from model output and evidence.
// Replaying behavioral facts can never overwrite an explicit correction.
type State struct {
	Manual              Edit
	Inferred            Edit
	ModelEvidence       map[string][]string
	ModelInterests      []InferredInterest `json:",omitempty"`
	ModelInterestsLocal bool               `json:",omitempty"`
	Corrections         map[string]string
	Probes              []Probe
	FeedbackUpdates     []FeedbackUpdate `json:",omitempty"`
}

type FeedbackUpdate struct {
	Layers         Edit
	EvidenceIDs    map[string][]string
	Interests      []InferredInterest
	InterestsLocal bool
}

func (e Edit) Validate() error {
	validList := func(list []string) bool {
		if len(list) > 32 {
			return false
		}
		for _, value := range list {
			if !validText(value, 160) || strings.TrimSpace(value) == "" {
				return false
			}
		}
		return true
	}
	if (e.Core != nil && (!validList(e.Core.Traits) || !validList(e.Core.DeepNeeds) || !validText(e.Core.Portrait, 4000))) ||
		(e.Values != nil && (!validList(e.Values.Principles) || !validList(e.Values.Drivers))) ||
		(e.Roles != nil && (!validList(e.Roles.Roles) || !validText(e.Roles.LifeStage, 160) || !validText(e.Roles.CurrentPhase, 160))) ||
		(e.Surface != nil && (!validList(e.Surface.CognitiveStyle) || !validText(e.Surface.Context, 4000) ||
			!slices.Contains([]string{"", "fast", "moderate", "slow"}, e.Surface.PreferredPace))) ||
		(e.Preferences != nil && (math.IsNaN(e.Preferences.Exploration) || e.Preferences.Exploration < 0 || e.Preferences.Exploration > 1 ||
			!slices.Contains([]string{"", "short", "medium", "long"}, e.Preferences.PreferredDuration) || !validList(e.Preferences.FavoriteCreators))) {
		return errors.New("invalid profile layer or preference")
	}
	return nil
}

func validText(s string, maxChars int) bool {
	return utf8.ValidString(s) && utf8.RuneCountInString(s) <= maxChars &&
		strings.IndexFunc(s, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\t' }) < 0
}

func NormalizeTopic(s string) string {
	if !validText(s, 120) {
		return ""
	}
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}
func (e *Edit) Merge(p Edit) {
	if p.Core != nil {
		e.Core = p.Core
	}
	if p.Values != nil {
		e.Values = p.Values
	}
	if p.Roles != nil {
		e.Roles = p.Roles
	}
	if p.Surface != nil {
		e.Surface = p.Surface
	}
	if p.Preferences != nil {
		e.Preferences = p.Preferences
	}
}
func (s *State) Correct(c Correction) {
	if s.Corrections == nil {
		s.Corrections = make(map[string]string)
	}
	if c.Polarity == "" {
		delete(s.Corrections, c.Topic)
		return
	}
	s.Corrections[c.Topic] = c.Polarity
	for i, p := range s.Probes {
		if p.Topic == c.Topic && (p.Status == "active" || p.Status == "deferred") {
			s.Probes[i].Status = "superseded"
		}
	}
}

func Weight(kind string) float64 {
	switch kind {
	case "watch.completed", "favorite":
		return 1
	case "like":
		return 1.2
	case "click", "search", "watch.progress", "follow":
		return 0.25
	case "view":
		return 0.1
	case "watch.quick":
		return 0.075
	case "coin", "comment":
		return 0.5
	case "dislike":
		return -1.5
	case "hide":
		return -0.6
	}
	return 0
}

// ApplySourceRetractions projects source-side undo events without losing
// either fact. A manual retraction of an undo excludes it on reprojection.
func ApplySourceRetractions(evidence []Evidence) {
	order := make([]int, 0, len(evidence))
	for i, e := range evidence {
		if e.Sequence > 0 && e.RetractedAtMs == 0 && e.CandidateID != "" && e.SourceActionDomain != RecommendationFeedback &&
			(strings.HasPrefix(e.Kind, "retract.") || slices.Contains([]string{"like", "favorite", "follow"}, e.Kind)) {
			order = append(order, i)
		}
	}
	actionTime := func(e Evidence) int64 {
		// Scoring time is bounded by receipt time. A future-dated positive
		// still cannot be canceled by an undo that occurred before it.
		if e.SourceOccurredAtMs > 0 && !strings.HasPrefix(e.Kind, "retract.") {
			return e.SourceOccurredAtMs
		}
		return e.AtMs
	}
	sort.SliceStable(order, func(i, j int) bool {
		a, b := evidence[order[i]], evidence[order[j]]
		if at, bt := actionTime(a), actionTime(b); at != bt {
			return at < bt
		}
		// Equal event times use the source sequence, not ledger insertion order.
		return a.Sequence < b.Sequence
	})
	type identity struct {
		id, kind string
		domain   SourceActionDomain
	}
	prior := make(map[identity][]int)
	for _, i := range order {
		e := evidence[i]
		if action, ok := strings.CutPrefix(e.Kind, "retract."); ok {
			key := identity{e.CandidateID, action, e.SourceActionDomain}
			// Imports and browser collectors can describe the same live
			// like. A single platform undo ends that entire prior state.
			for _, index := range prior[key] {
				evidence[index].RetractedAtMs = e.AtMs
			}
			delete(prior, key)
		} else {
			key := identity{e.CandidateID, e.Kind, e.SourceActionDomain}
			prior[key] = append(prior[key], i)
		}
	}
}

const DayMs = int64(24 * time.Hour / time.Millisecond)

type topicEvidence struct {
	first, last int64
	count       int
	sum         float64
	matured     bool
	ids         []string
	localOnly   bool
	inferred    bool
}

func (s State) Project(evidence []Evidence, cursor, now int64) View {
	s = s.withFeedback(evidence)
	edit, modelEvidence := s.effectiveLayers(evidence)
	v := View{SourceCursor: cursor, Preferences: Preferences{Exploration: 0.5},
		Interests: []Topic{}, Awareness: []Awareness{}, Insights: []Insight{}, Probes: []Probe{}}
	v.LayerEvidence = modelEvidence
	if edit.Core != nil {
		v.Core = *edit.Core
	}
	if edit.Values != nil {
		v.Values = *edit.Values
	}
	if edit.Roles != nil {
		v.Roles = *edit.Roles
	}
	if edit.Surface != nil {
		v.Surface = *edit.Surface
	}
	if edit.Preferences != nil {
		v.Preferences = *edit.Preferences
	}
	topics := make(map[string]*topicEvidence)
	claims := make(map[string][]InferredInterest)
	active := make(map[string]bool, len(evidence))
	for _, item := range evidence {
		active[item.ID] = item.RetractedAtMs == 0
	}
	for _, interest := range s.ModelInterests {
		if len(interest.EvidenceIDs) == 0 || slices.ContainsFunc(interest.EvidenceIDs, func(id string) bool { return !active[id] }) {
			continue
		}
		for _, id := range interest.EvidenceIDs {
			claims[id] = append(claims[id], interest)
		}
	}
	add := func(key string, ev Evidence, weight float64, inferred, localOnly bool) {
		at := min(ev.AtMs, now)
		info := topics[key]
		if info == nil {
			info = &topicEvidence{first: at, last: at}
			topics[key] = info
		}
		if at-info.last >= 30*DayMs {
			info.matured = true
		}
		if at-info.last >= 60*DayMs {
			info.sum = 0
		}
		info.last = at
		info.count++
		info.sum += weight
		info.localOnly = info.localOnly || localOnly
		info.inferred = info.inferred || inferred
		if len(info.ids) == 8 {
			info.ids = info.ids[1:]
		}
		info.ids = append(info.ids, ev.ID)
	}
	for _, ev := range evidence {
		w := Weight(ev.Kind)
		if w == 0 || ev.RetractedAtMs != 0 {
			continue
		}
		for _, key := range ev.Topics {
			if !slices.ContainsFunc(claims[ev.ID], func(interest InferredInterest) bool { return interest.Name == key }) {
				add(key, ev, w, false, false)
			}
		}
		for _, interest := range claims[ev.ID] {
			weight := math.Abs(w)
			if interest.Polarity == "avoid" {
				weight = -weight
			}
			add(interest.Name, ev, weight, true, s.ModelInterestsLocal)
		}
	}
	for key := range s.Corrections {
		if topics[key] == nil {
			topics[key] = &topicEvidence{}
		}
	}
	names := make([]string, 0, len(topics))
	for name := range topics {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		e := topics[name]
		t := Topic{Name: name, Count: e.count, LastAtMs: e.last, Polarity: "neutral", State: "trial", Weight: min(1, math.Abs(e.sum)/5), LocalOnly: e.localOnly, Inferred: e.inferred}
		if e.sum > 0 {
			t.Polarity = "prefer"
		} else if e.sum < 0 {
			t.Polarity = "avoid"
		}
		switch {
		case now-e.last >= 60*DayMs:
			t.State, t.Weight = "archived", 0
		case now-e.last >= 30*DayMs:
			t.State, t.Weight = "decaying", t.Weight*0.5
		case e.matured || e.count >= 5 || (e.count >= 2 && e.last-e.first >= 7*DayMs):
			t.State = "active"
		}
		if value, ok := s.Corrections[name]; ok {
			t.Polarity, t.State, t.Manual = value, "active", true
			t.Weight = 1
			if value == "neutral" {
				t.Weight = 0
			}
		}
		v.Interests = append(v.Interests, t)
		if e.count > 0 {
			v.Awareness = append(v.Awareness, Awareness{Topic: name, State: t.State, EvidenceIDs: e.ids})
		}
		if t.Manual || (e.count >= 2 && t.State != "archived" && t.Polarity != "neutral") {
			verdict := "pending"
			if t.Manual {
				verdict = "confirmed"
				if t.Polarity == "neutral" {
					verdict = "rejected"
				}
			}
			v.Insights = append(v.Insights, Insight{Topic: name, Polarity: t.Polarity, Confidence: t.Weight, Verdict: verdict, EvidenceIDs: e.ids})
		}
	}
	for _, p := range s.Probes {
		v.Probes = append(v.Probes, p.Observe(evidence, now))
	}
	sort.SliceStable(v.Interests, func(i, j int) bool {
		a, b := v.Interests[i], v.Interests[j]
		if a.Manual != b.Manual {
			return a.Manual
		}
		if a.Inferred != b.Inferred {
			return a.Inferred
		}
		return false
	})
	return v
}

func (s State) effectiveLayers(evidence []Evidence) (Edit, map[string][]string) {
	active := make(map[string]bool)
	for _, e := range evidence {
		if e.RetractedAtMs == 0 {
			active[e.ID] = true
		}
	}
	inferred := s.Inferred
	provenance := make(map[string][]string)
	valid := func(layer string, manual bool) bool {
		refs := s.ModelEvidence[layer]
		if manual || len(refs) == 0 {
			return false
		}
		for _, id := range refs {
			if !active[id] {
				return false
			}
		}
		provenance[layer] = refs
		return true
	}
	if !valid("core", s.Manual.Core != nil) {
		inferred.Core = nil
	}
	if !valid("values", s.Manual.Values != nil) {
		inferred.Values = nil
	}
	if !valid("roles", s.Manual.Roles != nil) {
		inferred.Roles = nil
	}
	if !valid("surface", s.Manual.Surface != nil) {
		inferred.Surface = nil
	}
	if !valid("preferences", s.Manual.Preferences != nil) {
		inferred.Preferences = nil
	}
	inferred.Merge(s.Manual)
	return inferred, provenance
}
