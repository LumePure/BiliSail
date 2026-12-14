package recommendation

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

type contentMetadata struct {
	Topics                []string `json:"topics"`
	Tags                  []string `json:"tags"`
	Topic                 string   `json:"topic"`
	Category              string   `json:"category"`
	Creator               string   `json:"creator"`
	DurationMs            int64    `json:"durationMs"`
	Query                 string   `json:"query"`
	PlatformItemID        string   `json:"platformItemId"`
	BVID                  string   `json:"bvid"`
	URL                   string   `json:"url"`
	EventNamespace        string   `json:"event_namespace"`
	ProfileUpdateOwner    string   `json:"profile_update_owner"`
	RecommendationID      int64    `json:"recommendation_id"`
	Action                string   `json:"action"`
	FeedbackType          string   `json:"feedbackType"`
	LegacyFeedbackType    string   `json:"feedback_type"`
	RetractedAction       string   `json:"retractedAction"`
	LegacyRetractedAction string   `json:"retracted_action"`
	WatchSeconds          float64  `json:"watchSeconds"`
	SourceHistory         bool     `json:"sourceHistory"`
	VideoDurationSeconds  float64  `json:"videoDurationSeconds"`
	AuthorName            string   `json:"authorName"`
	ValidUntilMs          *int64   `json:"validUntilMs"`
	TemporalState         string   `json:"temporalState"`
	TemporalClass         string   `json:"temporalClass"`
	TemporalScope         string   `json:"temporalScope"`
	TemporalConfidence    float64  `json:"temporalConfidence"`
	TemporalNextReviewMs  *int64   `json:"temporalNextReviewAtMs"`
	DiscoveryStrategy     string   `json:"discoveryStrategy"`
}

func metadata(raw json.RawMessage) contentMetadata {
	// Decode recognized v1 metadata fields independently; a source may attach
	// unrelated structures under other names or use a different optional type.
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	var m contentMetadata
	for _, field := range []struct {
		key string
		dst any
	}{
		{"topics", &m.Topics}, {"tags", &m.Tags}, {"topic", &m.Topic}, {"category", &m.Category},
		{"creator", &m.Creator}, {"durationMs", &m.DurationMs}, {"query", &m.Query},
		{"authorName", &m.AuthorName}, {"platformItemId", &m.PlatformItemID}, {"action", &m.Action},
		{"bvid", &m.BVID}, {"url", &m.URL}, {"event_namespace", &m.EventNamespace},
		{"profile_update_owner", &m.ProfileUpdateOwner}, {"recommendation_id", &m.RecommendationID},
		{"feedbackType", &m.FeedbackType}, {"retractedAction", &m.RetractedAction},
		{"feedback_type", &m.LegacyFeedbackType}, {"retracted_action", &m.LegacyRetractedAction},
		{"watchSeconds", &m.WatchSeconds}, {"videoDurationSeconds", &m.VideoDurationSeconds},
		{"sourceHistory", &m.SourceHistory},
		{"validUntilMs", &m.ValidUntilMs}, {"temporalState", &m.TemporalState},
		{"temporalClass", &m.TemporalClass}, {"temporalScope", &m.TemporalScope},
		{"temporalConfidence", &m.TemporalConfidence}, {"temporalNextReviewAtMs", &m.TemporalNextReviewMs},
		{"discoveryStrategy", &m.DiscoveryStrategy},
	} {
		if raw, ok := fields[field.key]; ok {
			_ = json.Unmarshal(raw, field.dst)
		}
	}
	if m.Category == "" {
		_ = json.Unmarshal(fields["categoryName"], &m.Category)
	}
	if m.FeedbackType == "" {
		m.FeedbackType = strings.ToLower(strings.TrimSpace(m.LegacyFeedbackType))
	}
	if m.RetractedAction == "" {
		m.RetractedAction = strings.ToLower(strings.TrimSpace(m.LegacyRetractedAction))
	}
	return m
}
func (m contentMetadata) topics() []string {
	return mergeTopics(append([]string{m.Topic, m.Category}, m.Topics...), m.Tags)
}
func mergeTopics(a, b []string) []string {
	out := make([]string, 0, min(len(a)+len(b), 24))
	for _, list := range [][]string{a, b} {
		for _, item := range list {
			name := profile.NormalizeTopic(item)
			if name == "" || slices.Contains(out, name) {
				continue
			}
			out = append(out, name)
			if len(out) == 24 {
				return out
			}
		}
	}
	return out
}

func blocked(c sourceapi.Candidate, m contentMetadata, s accountSnapshot, now int64) bool {
	if s.seen[c.CandidateID] || m.stale(c, now) {
		return true
	}
	topics := m.topics()
	for _, t := range s.view.Interests {
		if !t.Manual || t.Polarity != "avoid" {
			continue
		}
		if slices.Contains(topics, t.Name) || titleMatches(c.Title, t.Name) {
			return true
		}
	}
	return false
}

func (m contentMetadata) stale(c sourceapi.Candidate, now int64) bool {
	if m.TemporalScope == "hook" {
		return false
	}
	if m.TemporalState == "expired" || m.TemporalState == "superseded" ||
		m.ValidUntilMs != nil && *m.ValidUntilMs <= now {
		return true
	}
	if m.TemporalConfidence < 0.8 || m.TemporalConfidence > 1 {
		return false
	}
	if m.TemporalNextReviewMs != nil {
		return *m.TemporalNextReviewMs <= now
	}
	p := m.timePolicy()
	return p.reviewDays > 0 && c.PublishedAtMs != nil && *c.PublishedAtMs > 0 && *c.PublishedAtMs <= now-p.reviewDays*profile.DayMs
}

type timePolicy struct {
	halfLife, cap float64
	reviewDays    int64
}

func (m contentMetadata) timePolicy() timePolicy {
	switch m.TemporalClass {
	case "breaking":
		return timePolicy{1, 0.85, 3}
	case "current":
		return timePolicy{14, 0.60, 60}
	case "versioned":
		return timePolicy{60, 0.30, 120}
	default:
		return timePolicy{}
	}
}

func titleMatches(title, topic string) bool {
	// Exact phrase boundaries avoid blocking words such as "craft" in
	// "aircraft"; CJK titles can carry the full phrase without word breaks.
	title = strings.ToLower(strings.Join(strings.Fields(title), " "))
	if strings.ContainsAny(topic, " ") || strings.IndexFunc(topic, func(r rune) bool { return r >= 0x2e80 }) >= 0 {
		return strings.Contains(title, topic)
	}
	return slices.Contains(strings.FieldsFunc(title, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	}), topic)
}

func score(c sourceapi.Candidate, a Account, s accountSnapshot, now int64) (Entry, bool) {
	m := metadata(c.Metadata)
	if blocked(c, m, s, now) {
		return Entry{}, false
	}
	e := Entry{Account: a, Candidate: c, Reasons: []Reason{}}
	published := c.ReceivedAtMs
	if c.PublishedAtMs != nil && *c.PublishedAtMs > 0 && *c.PublishedAtMs <= now+5*60*1000 {
		published = *c.PublishedAtMs
	}
	ageDays := float64(max(0, now-published)) / float64(profile.DayMs)
	e.Score = 0.65 * math.Exp(-ageDays/14)
	if p := m.timePolicy(); p.halfLife > 0 && m.TemporalConfidence >= 0.6 && m.TemporalConfidence <= 1 &&
		c.PublishedAtMs != nil && published == *c.PublishedAtMs && m.TemporalScope != "hook" {
		factor := 0.5
		if m.TemporalConfidence >= 0.8 {
			factor = 1
		}
		e.Score = p.cap * factor * math.Exp2(-ageDays/p.halfLife)
	}
	if ageDays < 7 {
		e.Reasons = append(e.Reasons, Reason{Code: "fresh"})
	}
	topics := m.topics()
	var positive, negative float64
	var best string
	for _, t := range s.view.Interests {
		if t.State == "archived" || (!slices.Contains(topics, t.Name) && !titleMatches(c.Title, t.Name)) {
			continue
		}
		if t.Polarity == "prefer" && (t.Weight > positive) {
			positive, best = t.Weight, t.Name
		}
		if t.Polarity == "avoid" {
			negative = max(negative, t.Weight)
		}
	}
	if positive > 0 {
		e.Score += 0.9 * positive
		e.Reasons = append(e.Reasons, Reason{Code: "interest", Detail: best})
	}
	if negative > 0 {
		e.Score -= 0.7 * negative
		e.Reasons = append(e.Reasons, Reason{Code: "soft_avoidance"})
	}
	if m.Creator == "" {
		m.Creator = m.AuthorName
	}
	if m.Creator != "" && slices.Contains(s.view.Preferences.FavoriteCreators, m.Creator) {
		e.Score += 0.2
		e.Reasons = append(e.Reasons, Reason{Code: "favorite_creator", Detail: m.Creator})
	}
	if durationMatches(m.DurationMs, s.view.Preferences.PreferredDuration) {
		e.Score += 0.1
		e.Reasons = append(e.Reasons, Reason{Code: "preferred_duration"})
	}
	if len(e.Reasons) == 0 {
		e.Reasons = append(e.Reasons, Reason{Code: "eligible"})
	}
	return e, true
}
func durationMatches(ms int64, preference string) bool {
	if ms <= 0 {
		return false
	}
	switch preference {
	case "short":
		return ms <= 5*60*1000
	case "medium":
		return ms > 5*60*1000 && ms <= 20*60*1000
	case "long":
		return ms > 20*60*1000
	}
	return false
}

func surpriseEligible(e Entry, s accountSnapshot) bool {
	if s.view.Preferences.Exploration == 0 || e.Score <= 0 {
		return false
	}
	topics := metadata(e.Candidate.Metadata).topics()
	if len(topics) == 0 {
		return false
	}
	novel := false
	for _, topic := range topics {
		for _, t := range s.view.Interests {
			if t.Name == topic && t.Polarity == "avoid" && t.State != "archived" {
				return false
			}
		}
		if !slices.ContainsFunc(s.view.Interests, func(t profile.Topic) bool { return t.Name == topic && t.State != "archived" }) {
			novel = true
		}
	}
	return novel && !slices.ContainsFunc(e.Reasons, func(r Reason) bool { return r.Code == "soft_avoidance" })
}

func (s *Service) rank(ctx context.Context, scope profile.Scope, entries []Entry, snapshots map[Account]accountSnapshot, mode string, run *Run, config *serviceConfig) ([]Entry, error) {
	candidates := entries
	if config.features.DirectorMode != "enforce" {
		for _, signal := range s.signals(config) {
			if signal.enabled {
				// Keep the original scores for the baseline if any provider fails.
				candidates = slices.Clone(entries)
				break
			}
		}
	}
	sortEntries(candidates)
	var result []Entry
	err := s.applySignals(ctx, scope, candidates, run, config)
	if err == nil {
		result, err = rankBaseline(ctx, candidates, snapshots, mode)
		if err == nil {
			err = s.direct(ctx, scope, result, run, config)
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		providerErr, ok := sourceapi.AsAPIError(err)
		if !ok || config.features.DirectorMode == "enforce" {
			return nil, err
		}
		run.ShadowError = providerErr.Code
		run.ShadowOrder, run.DecisionOrder = nil, nil
		result, err = rankBaseline(ctx, entries, snapshots, mode)
		if err != nil {
			return nil, err
		}
	}
	for i := range result {
		result[i].Rank = i + 1
	}
	return result, nil
}

func rankBaseline(ctx context.Context, entries []Entry, snapshots map[Account]accountSnapshot, mode string) ([]Entry, error) {
	sortEntries(entries)
	type option struct {
		entry    Entry
		topic    string
		surprise bool
	}
	pool := make([]option, 0, len(entries))
	for _, e := range entries {
		topics := metadata(e.Candidate.Metadata).topics()
		var primary string
		if len(topics) > 0 {
			primary = topics[0]
		}
		pool = append(pool, option{e, primary, surpriseEligible(e, snapshots[e.Account])})
	}
	result := make([]Entry, 0, min(len(entries), maxRun))
	topics, sources := map[string]int{}, map[string]int{}
	for len(pool) > 0 && len(result) < maxRun {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		best, bestValue := 0, math.Inf(-1)
		lastTopic, lastSource := "", ""
		if len(result) > 0 {
			lastSource = result[len(result)-1].Account.Source
			tags := metadata(result[len(result)-1].Candidate.Metadata).topics()
			if len(tags) > 0 {
				lastTopic = tags[0]
			}
		}
		for i, opt := range pool {
			value := opt.entry.Score - 0.20*float64(min(3, sources[opt.entry.Account.Source]))
			if opt.entry.Account.Source == lastSource {
				value -= 0.22
			}
			if opt.topic != "" {
				value -= 0.34 * float64(min(3, topics[opt.topic]))
				if opt.topic == lastTopic {
					value -= 0.34
				}
			}
			if opt.surprise && (mode == "surprise" || (len(result)+1)%5 == 0) {
				value += 0.85 * snapshots[opt.entry.Account].view.Preferences.Exploration
			}
			if value > bestValue {
				best, bestValue = i, value
			}
		}
		opt := pool[best]
		e := opt.entry
		if best > 0 && (e.Account.Source != pool[0].entry.Account.Source || opt.topic != pool[0].topic) {
			e.Reasons = append(e.Reasons, Reason{Code: "diversity"})
		}
		if opt.surprise && (mode == "surprise" || (len(result)+1)%5 == 0) {
			e.Reasons = append(e.Reasons, Reason{Code: "exploration", Detail: opt.topic})
		}
		result = append(result, e)
		sources[e.Account.Source]++
		if opt.topic != "" {
			topics[opt.topic]++
		}
		pool = append(pool[:best], pool[best+1:]...)
	}
	return result, nil
}

func sortEntries(entries []Entry) {
	sort.Slice(entries, func(i, j int) bool {
		return ranksBefore(entries[i], entries[j])
	})
}

func ranksBefore(a, b Entry) bool {
	if a.Score != b.Score {
		return a.Score > b.Score
	}
	return a.Candidate.CandidateID < b.Candidate.CandidateID
}

func (s *Service) checkProviders(config *serviceConfig) error {
	f, p := config.features, config.providers
	if !slices.Contains([]string{"off", "shadow", "enforce"}, f.DirectorMode) ||
		!slices.Contains([]string{"agent_only", "agent_jev", "jev_recurrent"}, f.DirectorStrategy) {
		return sourceapi.Error(503, "invalid_feature_config", "invalid director mode or strategy")
	}
	if f.DirectorMode != "off" && f.DirectorStrategy != "jev_recurrent" && p.Agent == nil {
		return unavailable("recommendation director agent")
	}
	if f.DirectorMode != "off" && f.DirectorStrategy != "agent_only" && !f.Jev {
		return sourceapi.Error(503, "feature_dependency_disabled", "this director strategy requires the Jev flag")
	}
	if f.Jev && p.Jev == nil {
		return unavailable("Jev")
	}
	for _, signal := range s.signals(config) {
		if signal.enabled && signal.provider == nil {
			return unavailable(signal.name)
		}
	}
	return nil
}

type signalConfig struct {
	enabled  bool
	name     string
	provider Signals
}

func (s *Service) signals(config *serviceConfig) []signalConfig {
	f, p := config.features, config.providers
	return []signalConfig{{f.Cover, "cover", p.Cover}, {f.Keyframes, "keyframes", p.Keyframes},
		{f.Embeddings, "embeddings", p.Embeddings}, {f.Danmaku, "danmaku", p.Danmaku}}
}
func (s *Service) applySignals(ctx context.Context, scope profile.Scope, entries []Entry, run *Run, config *serviceConfig) error {
	ctx, cancel := context.WithTimeout(ctx, embeddingSignalBudget)
	defer cancel()
	candidates := entries[:min(200, len(entries))]
	if len(candidates) == 0 {
		return nil
	}
	ids := make(map[string]int, len(candidates))
	for i, e := range candidates {
		ids[e.Candidate.CandidateID] = i
	}
	for _, signal := range s.signals(config) {
		if !signal.enabled {
			continue
		}
		if signal.name == "embeddings" {
			if provider, ok := signal.provider.(EmbeddingCoverageProvider); ok {
				if err := applySemanticSignal(ctx, scope, candidates, run, signal.provider, provider); err != nil {
					return err
				}
				continue
			}
		}
		values, err := signal.provider.Score(ctx, scope, copyEntries(candidates))
		if err := providerOutcome(ctx, signal.name, err); err != nil {
			return err
		}
		for id, v := range values {
			i, ok := ids[id]
			if !ok || math.IsNaN(v) || math.Abs(v) > 1 {
				return invalidProvider(signal.name)
			}
			if v == 0 {
				continue
			}
			candidates[i].Score += 0.25 * v
			candidates[i].Reasons = append(slices.Clone(candidates[i].Reasons), Reason{Code: signal.name + "_signal", Detail: strconv.FormatFloat(v, 'g', -1, 64)})
		}
	}
	return nil
}

func applySemanticSignal(ctx context.Context, scope profile.Scope, candidates []Entry, run *Run, scorer Signals, provider EmbeddingCoverageProvider) error {
	coverage := EmbeddingCoverage{State: "completed"}
	scopes := make([]profile.Scope, 0, len(run.Accounts))
	for _, account := range run.Accounts {
		accountScope := profile.Scope{Principal: scope.Principal, Source: account.Source, Account: account.Account}
		part, err := provider.EmbeddingCoverage(ctx, accountScope)
		if err := providerOutcome(ctx, "embeddings", err); err != nil {
			return err
		}
		coverage.Total += part.Total
		coverage.Indexed += part.Indexed
		coverage.Pending += part.Pending
		if part.State == "failed" || coverage.State == "completed" {
			coverage.State = part.State
		}
		if len(run.Accounts) == 1 {
			coverage.JobID = part.JobID
		}
		scopes = append(scopes, accountScope)
	}
	run.EmbeddingCoverage = &coverage
	run.SemanticStatus = coverage.State
	if coverage.State != "completed" {
		return nil
	}
	for _, accountScope := range scopes {
		group := make([]Entry, 0)
		positions := make(map[string]int)
		for i, entry := range candidates {
			if entry.Account.Source == accountScope.Source && entry.Account.Account == accountScope.Account {
				group = append(group, entry)
				positions[entry.Candidate.CandidateID] = i
			}
		}
		if len(group) == 0 {
			continue
		}
		values, err := scorer.Score(ctx, accountScope, copyEntries(group))
		if err := providerOutcome(ctx, "embeddings", err); err != nil {
			return err
		}
		for id, value := range values {
			i, ok := positions[id]
			if !ok || math.IsNaN(value) || math.Abs(value) > 1 {
				return invalidProvider("embeddings")
			}
			if value != 0 {
				candidates[i].Score += 0.25 * value
				candidates[i].Reasons = append(slices.Clone(candidates[i].Reasons), Reason{Code: "semantic_similarity", Detail: strconv.FormatFloat(value, 'g', -1, 64)})
			}
		}
	}
	return nil
}

func (s *Service) direct(ctx context.Context, scope profile.Scope, entries []Entry, run *Run, config *serviceConfig) error {
	if len(entries) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, DirectorBudget)
	defer cancel()
	window := entries[:min(40, len(entries))]
	order := slices.Clone(window)
	step := func(d Director, stage string) error {
		var err error
		order, err = directorPick(ctx, d, scope, stage, nil, order, len(order))
		return err
	}
	if config.features.DirectorMode == "off" {
		if config.features.Jev {
			if err := step(config.providers.Jev, "decision"); err != nil {
				return err
			}
			run.DecisionOrder = entryIDs(order)
		}
		return nil
	}
	if config.features.DirectorStrategy != "jev_recurrent" {
		if err := step(config.providers.Agent, config.features.DirectorStrategy); err != nil {
			return err
		}
	}
	if config.features.DirectorStrategy != "agent_only" {
		// Bound Jev to ten pair decisions. For each pair expose only
		// unselected candidates, with the previously chosen prefix.
		prefix := make([]Entry, 0, len(order))
		for calls := 0; len(order) > 0 && calls < 10; calls++ {
			pair, err := directorPick(ctx, config.providers.Jev, scope, config.features.DirectorStrategy, entryIDs(prefix), order, min(2, len(order)))
			if err != nil {
				return err
			}
			prefix = append(prefix, pair...)
			order = slices.DeleteFunc(order, func(e Entry) bool {
				return slices.ContainsFunc(pair, func(p Entry) bool { return e.Candidate.CandidateID == p.Candidate.CandidateID })
			})
		}
		order = append(prefix, order...)
	} else if config.features.Jev {
		agentOrder := slices.Clone(order)
		if err := step(config.providers.Jev, "decision"); err != nil {
			return err
		}
		run.DecisionOrder = entryIDs(order)
		order = agentOrder
	}
	if config.features.DirectorMode == "shadow" {
		run.ShadowOrder = entryIDs(order)
	} else {
		publicOnly := false
		if director, ok := config.providers.Agent.(interface{ IncludesPrivate() bool }); ok && config.features.DirectorStrategy == "agent_only" {
			publicOnly = !director.IncludesPrivate()
		}
		nPublic := 0
		if publicOnly {
			for _, entry := range order {
				if entry.Candidate.Visibility == "public" {
					nPublic++
				}
			}
		}
		for i := range order {
			if !publicOnly || (order[i].Candidate.Visibility == "public" && nPublic >= 2) {
				order[i].Reasons = append(order[i].Reasons, Reason{Code: "director", Detail: config.features.DirectorStrategy})
			}
		}
		copy(window, order)
	}
	return nil
}
func directorPick(ctx context.Context, d Director, scope profile.Scope, stage string, prefix []string, items []Entry, take int) ([]Entry, error) {
	ids, err := d.Order(ctx, DirectorRequest{Scope: scope, Stage: stage, Items: copyEntries(items), Prefix: prefix, Take: take})
	if err := providerOutcome(ctx, stage, err); err != nil {
		return nil, err
	}
	if len(ids) != take {
		return nil, invalidProvider(stage)
	}
	byID := make(map[string]Entry, len(items))
	for _, e := range items {
		byID[e.Candidate.CandidateID] = e
	}
	order := make([]Entry, 0, take)
	for _, id := range ids {
		e, ok := byID[id]
		if !ok {
			return nil, invalidProvider(stage)
		}
		order = append(order, e)
		delete(byID, id)
	}
	return order, nil
}
func entryIDs(items []Entry) []string {
	ids := make([]string, 0, len(items))
	for _, e := range items {
		ids = append(ids, e.Candidate.CandidateID)
	}
	return ids
}
func copyEntries(items []Entry) []Entry {
	result := slices.Clone(items)
	for i := range result {
		e := &result[i]
		e.Candidate.Metadata = slices.Clone(e.Candidate.Metadata)
		e.Reasons = slices.Clone(e.Reasons)
		if e.Candidate.PublishedAtMs != nil {
			published := *e.Candidate.PublishedAtMs
			e.Candidate.PublishedAtMs = &published
		}
	}
	return result
}
