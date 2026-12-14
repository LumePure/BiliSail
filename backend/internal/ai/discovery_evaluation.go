package ai

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	rec "github.com/CKopoer/BiliSail/backend/internal/recommendation"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

//go:embed discovery_prompt.txt
var discoveryPrompt string

type discoveryProvider struct {
	config RoleConfig
}

func (p *discoveryProvider) CacheKey(view profile.View) string {
	projection := discoveryProfilePrompt(view, p.IncludesPrivate())
	return fmt.Sprintf("sparse-system-v7:%s:%x", modelFingerprint(p.config), sha256.Sum256([]byte(projection)))
}

func (p *discoveryProvider) IncludesPrivate() bool {
	u, err := url.Parse(p.config.BaseURL)
	return err == nil && isLoopbackHost(u.Hostname())
}

type discoveryItem struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Author      string   `json:"author"`
	Mode        string   `json:"mode,omitempty"`
	ContentType string   `json:"content_type,omitempty"`
	Description string   `json:"description,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	Duration    int64    `json:"duration,omitempty"`
	Published   string   `json:"published_at,omitempty"`
	Views       *int64   `json:"view_count,omitempty"`
	Likes       *int64   `json:"like_count,omitempty"`
}

type discoveryResponse struct {
	ID            string          `json:"id"`
	Score         json.RawMessage `json:"score"`
	Reason        string          `json:"reason"`
	Group         string          `json:"topic_group"`
	Style         string          `json:"style_key"`
	Franchise     string          `json:"franchise_key"`
	TemporalClass string          `json:"temporal_class"`
	Confidence    float64         `json:"temporal_confidence"`
	Validity      string          `json:"temporal_validity_mode"`
	Until         string          `json:"temporal_valid_until"`
	Scope         string          `json:"temporal_scope"`
	Evidence      string          `json:"temporal_evidence"`
	State         string          `json:"temporal_state"`
}

func (p *discoveryProvider) Evaluate(ctx context.Context, request rec.DiscoveryRequest) (map[string]rec.DiscoveryAssessment, error) {
	client, err := newOpenAIClient(p.config, 28*time.Second)
	if err != nil {
		return nil, err
	}
	items := make([]discoveryItem, 0, len(request.Candidates))
	ids := make([]string, 0, len(request.Candidates))
	strategies := make([]string, 0, len(request.Candidates))
	for _, item := range request.Candidates {
		c := item.Candidate
		if !client.allowsCandidate(c) {
			continue
		}
		var meta struct {
			candidateMetadata
			DurationMs int64  `json:"durationMs"`
			Views      *int64 `json:"playCount"`
			Likes      *int64 `json:"likeCount"`
		}
		_ = json.Unmarshal(c.Metadata, &meta)
		author := meta.AuthorName
		if author == "" {
			author = meta.Creator
		}
		data := discoveryItem{
			ID: strconv.Itoa(len(items)), Title: limitRunes(normalizedText(c.Title), 300),
			Author: limitRunes(normalizedText(author), 100), Description: limitRunes(normalizedText(c.Description), 400),
			Tags: rec.CandidateTopics(c.Metadata), Duration: meta.DurationMs / 1000, Views: meta.Views, Likes: meta.Likes,
		}
		if c.PublishedAtMs != nil && *c.PublishedAtMs > 0 && *c.PublishedAtMs <= request.At.UnixMilli() {
			data.Published = time.UnixMilli(*c.PublishedAtMs).UTC().Format(time.RFC3339)
		}
		if c.Kind != "video" {
			data.ContentType = c.Kind
		}
		if item.Strategy == "explore" {
			data.Mode = "explore"
		}
		if !slices.Contains(strategies, item.Strategy) {
			strategies = append(strategies, item.Strategy)
		}
		items, ids = append(items, data), append(ids, c.CandidateID)
	}
	results := make(map[string]rec.DiscoveryAssessment, len(items))
	if len(items) == 0 {
		return results, nil
	}
	prefix := discoveryProfilePrompt(request.Profile, client.local) +
		discoveryPromptBlock("source_platform", request.Scope.Source) +
		discoveryPromptBlock("source_context", map[string]any{"strategies": strategies}) +
		discoveryPromptBlock("evaluation_context", map[string]string{"evaluated_at": request.At.Format(time.RFC3339)})
	retries := 6
	var evaluate func([]discoveryItem, int) error
	evaluate = func(batch []discoveryItem, depth int) error {
		if depth > 0 {
			if depth > 3 || retries == 0 {
				return nil
			}
			retries--
		}
		var localIDs = make(map[string]discoveryItem, len(batch))
		wireItems := slices.Clone(batch)
		for i, item := range batch {
			wireItems[i].ID = strconv.Itoa(i)
			localIDs[wireItems[i].ID] = item
		}
		payload, err := json.Marshal(map[string]any{
			"defaults": map[string]string{"source_platform": request.Scope.Source, "mode": "normal", "content_type": "video"},
			"items":    wireItems,
		})
		if err != nil {
			return err
		}
		content, err := client.chatWithTokenBudget(ctx, []chatMessage{
			{Role: "system", Content: discoveryPrompt},
			{Role: "user", Content: prefix + "<content_batch>\n" + string(payload) + "\n</content_batch>"},
		}, true, 16384)
		if err != nil {
			apiErr, ok := sourceapi.AsAPIError(err)
			if !ok || (apiErr.Code != "ai_invalid_response" && apiErr.Code != "ai_incomplete_response") {
				return err
			}
		}
		var parsed struct {
			Results []json.RawMessage `json:"results"`
		}
		_ = json.Unmarshal([]byte(content), &parsed)
		counts := make(map[string]int, len(parsed.Results))
		byID := make(map[string]discoveryResponse, len(parsed.Results))
		for _, raw := range parsed.Results {
			var identity struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(raw, &identity) != nil {
				continue
			}
			if identity.ID == "" && len(batch) == 1 && len(parsed.Results) == 1 {
				identity.ID = "0"
			}
			if _, ok := localIDs[identity.ID]; !ok {
				continue
			}
			counts[identity.ID]++
			var evaluation discoveryResponse
			if json.Unmarshal(raw, &evaluation) == nil {
				byID[identity.ID] = evaluation
			}
		}

		missing := make([]discoveryItem, 0, len(batch))
		for i, item := range batch {
			localID := wireItems[i].ID
			value, ok := normalizeDiscoveryResult(byID[localID], item, request.At)
			if counts[localID] != 1 || !ok {
				missing = append(missing, item)
				continue
			}
			originalIndex, _ := strconv.Atoi(item.ID)
			results[ids[originalIndex]] = value
		}
		if len(missing) == 0 {
			return nil
		}
		if len(missing) == len(batch) && len(batch) > 1 {
			mid := len(missing) / 2
			if err := evaluate(missing[:mid], depth+1); err != nil {
				return err
			}
			return evaluate(missing[mid:], depth+1)
		}
		return evaluate(missing, depth+1)
	}
	err = evaluate(items, 0)
	return results, err
}

func limitRunes(value string, limit int) string {
	for i := range value {
		if limit == 0 {
			return value[:i]
		}
		limit--
	}
	return value
}

func discoveryProfilePrompt(view profile.View, local bool) string {
	var prefer, avoid []string
	for _, topic := range view.Interests {
		if topic.State == "archived" || (!local && topic.LocalOnly) {
			continue
		}
		switch topic.Polarity {
		case "prefer":
			if len(prefer) < 40 {
				prefer = append(prefer, topic.Name)
			}
		case "avoid":
			if len(avoid) < 20 {
				avoid = append(avoid, topic.Name)
			}
		}
	}
	core, life, recent := map[string]any{}, map[string]any{}, map[string]any{}
	style := map[string]any{
		"preferred_duration":   view.Preferences.PreferredDuration,
		"exploration_openness": view.Preferences.Exploration,
	}
	if local {
		core["portrait"], core["traits"], core["deep_needs"], core["values"] = view.Core.Portrait, view.Core.Traits, view.Core.DeepNeeds, view.Values
		life["roles"], life["life_stage"], life["current_phase"] = view.Roles.Roles, view.Roles.LifeStage, view.Roles.CurrentPhase
		style["cognitive_style"], style["preferred_pace"] = view.Surface.CognitiveStyle, view.Surface.PreferredPace
		recent["context"] = view.Surface.Context
	}
	return discoveryPromptBlock("profile_core", core) +
		discoveryPromptBlock("profile_life_context", life) +
		discoveryPromptBlock("profile_interests", map[string]any{"interests": prefer, "disliked_topics": avoid}) +
		discoveryPromptBlock("profile_style_context", style) +
		discoveryPromptBlock("profile_recent_context", recent)
}

func discoveryPromptBlock(tag string, value any) string {
	raw, _ := json.Marshal(value)
	return "<" + tag + ">\n" + string(raw) + "\n</" + tag + ">\n"
}

func normalizeDiscoveryResult(raw discoveryResponse, item discoveryItem, now time.Time) (rec.DiscoveryAssessment, bool) {
	var text string
	if len(raw.Score) > 0 && raw.Score[0] == '"' {
		_ = json.Unmarshal(raw.Score, &text)
	} else {
		text = string(raw.Score)
	}
	score, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
	if err != nil || math.IsNaN(score) || math.IsInf(score, 0) || score < 0 || score > 1 {
		return rec.DiscoveryAssessment{}, false
	}
	result := rec.DiscoveryAssessment{DiscoveryMatch: rec.DiscoveryMatch{
		Score: math.Round(score*10000) / 10000, TopicGroup: limitRunes(strings.TrimSpace(raw.Group), 80),
		StyleKey: discoveryStyle(raw.Style), FranchiseKey: limitRunes(strings.TrimSpace(raw.Franchise), 100),
	}}
	if result.Score >= 0.5 {
		result.Reason = limitRunes(strings.TrimSpace(raw.Reason), 30)
	}
	applyDiscoveryTemporal(&result, raw, item, now)
	return result, true
}

func discoveryStyle(style string) string {
	switch style {
	case "deep_focus", "quick_scan", "hands_on", "decision_support", "story_immersion", "opinion_sparring",
		"social_chat", "daily_wander", "mood_release", "aesthetic_browse", "ambient_companion", "live_pulse", "curiosity_spark":
		return style
	}
	return ""
}
