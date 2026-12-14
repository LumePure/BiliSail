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
	"sort"
	"strings"
	"time"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	rec "github.com/CKopoer/BiliSail/backend/internal/recommendation"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

// Adapted from build_query_generation_profile_summary and the merged-keyword
// prompt/parser in OpenBiliClaw 61a2806, limited to BiliSail's Bilibili source.
//
//go:embed keyword_prompt.txt
var keywordPrompt string

type keywordProvider struct{ config RoleConfig }

func (p *keywordProvider) local() bool {
	u, err := url.Parse(p.config.BaseURL)
	return err == nil && isLoopbackHost(u.Hostname())
}

func (p *keywordProvider) IncludesPrivate() bool { return p.local() }

func (p *keywordProvider) CacheKey(view profile.View) string {
	raw, _ := json.Marshal(keywordProfileSummary(view, p.local()))
	return fmt.Sprintf("merged-keywords-v1:%s:%x", modelFingerprint(p.config), sha256.Sum256(raw))
}

func (p *keywordProvider) Plan(ctx context.Context, request rec.KeywordRequest) (rec.KeywordPlan, error) {
	client, err := newOpenAIClient(p.config, 40*time.Second)
	if err != nil {
		return rec.KeywordPlan{}, err
	}
	need := min(rec.KeywordGenerationBatch, max(0, request.Need))
	if need == 0 {
		return rec.KeywordPlan{Present: true}, nil
	}
	avoid, prefer := keywordPoolHints(request)
	block := map[string]any{
		"platform": request.Scope.Source, "need": need, "recent_keywords": request.RecentKeywords,
		"avoid_topics": avoid, "avoid_styles": []string{}, "avoid_franchises": []string{},
		"prefer_axes": prefer, "cold_start": request.Pool.Usable == 0, "supply_hint": []string{},
	}
	prompt := discoveryPromptBlock("profile_summary", keywordProfileSummary(request.Profile, client.local)) +
		discoveryPromptBlock("pool_snapshot", request.Pool) + discoveryPromptBlock("platforms", []any{block})
	if request.Profile.Preferences.Exploration > 0 {
		prompt += discoveryPromptBlock("explore_domains", map[string]any{
			"need_domains": 5, "queries_per_domain": 3, "covered_topic_groups": avoid,
		})
	}
	content, err := client.chatWithTokenBudget(ctx, []chatMessage{
		{Role: "system", Content: keywordPrompt}, {Role: "user", Content: prompt},
	}, true, max(8192, need*48+1024))
	if err != nil {
		return rec.KeywordPlan{}, err
	}
	return parseKeywordPlan(content, request.Scope.Source, need, request.Profile.Preferences.Exploration > 0)
}

func keywordProfileSummary(view profile.View, local bool) map[string]any {
	interests, avoid := []any{}, []string{}
	ranked := slices.Clone(view.Interests)
	sort.SliceStable(ranked, func(i, j int) bool { return ranked[i].Weight > ranked[j].Weight })
	for _, topic := range ranked {
		if topic.State == "archived" || (!local && topic.LocalOnly) {
			continue
		}
		if topic.Polarity == "prefer" && len(interests) < 64 {
			interests = append(interests, map[string]any{"name": topic.Name, "weight": math.Round(topic.Weight*10) / 10})
		}
		if topic.Polarity == "avoid" && len(avoid) < 64 {
			avoid = append(avoid, topic.Name)
		}
	}
	style := map[string]any{"preferred_duration": view.Preferences.PreferredDuration}
	result := map[string]any{"interests": interests, "disliked_topics": avoid, "style": style,
		"exploration_openness": view.Preferences.Exploration}
	if local {
		result["core_traits"] = keywordList(view.Core.Traits, 8)
		result["deep_needs"] = keywordList(view.Core.DeepNeeds, 8)
		result["values"] = keywordList(view.Values.Principles, 8)
		result["motivational_drivers"] = keywordList(view.Values.Drivers, 8)
		result["cognitive_style"] = keywordList(view.Surface.CognitiveStyle, 8)
		result["current_phase"], result["life_stage"] = view.Roles.CurrentPhase, view.Roles.LifeStage
		style["preferred_pace"] = view.Surface.PreferredPace
		probes := []string{}
		for _, probe := range view.Probes {
			if probe.Kind == "interest" && probe.Status == "active" {
				probes = append(probes, probe.Topic)
			}
		}
		if len(probes) > 0 {
			result["speculative_interests"] = keywordList(probes, 8)
		}
	}
	return result
}

func keywordList(items []string, limit int) []string { return items[:min(len(items), limit)] }

func keywordPoolHints(request rec.KeywordRequest) ([]string, []string) {
	topics := make([]string, 0, len(request.Pool.TopicCounts))
	for topic := range request.Pool.TopicCounts {
		topics = append(topics, topic)
	}
	sort.Slice(topics, func(i, j int) bool {
		if request.Pool.TopicCounts[topics[i]] == request.Pool.TopicCounts[topics[j]] {
			return topics[i] < topics[j]
		}
		return request.Pool.TopicCounts[topics[i]] > request.Pool.TopicCounts[topics[j]]
	})
	prefer := []string{}
	for _, topic := range request.Profile.Interests {
		if topic.Polarity != "prefer" || topic.State == "archived" || topic.LocalOnly {
			continue
		}
		if request.Pool.TopicCounts[topic.Name] == 0 {
			prefer = append(prefer, topic.Name)
		}
		if request.Pool.Usable == 0 && len(topics) < 2 {
			topics = append(topics, topic.Name)
		}
	}
	return keywordList(topics, 8), keywordList(prefer, 8)
}

func parseKeywordPlan(content, platform string, cap int, explore bool) (rec.KeywordPlan, error) {
	result := rec.KeywordPlan{Keywords: []string{}, Explore: []string{}}
	start := strings.Index(content, "{")
	if start < 0 {
		return result, sourceapi.Error(502, "ai_invalid_response", "keyword plan contained no JSON object")
	}
	decoder := json.NewDecoder(strings.NewReader(content[start:]))
	var payload map[string]json.RawMessage
	if err := decoder.Decode(&payload); err != nil {
		return result, sourceapi.Error(502, "ai_invalid_response", "keyword plan contained invalid JSON")
	}
	if raw, ok := payload[platform]; ok && strings.HasPrefix(strings.TrimSpace(string(raw)), "[") {
		var words []any
		if json.Unmarshal(raw, &words) == nil {
			result.Present = true
			result.Keywords = keywordWords(words, cap)
		}
	}
	if explore {
		var domains []struct {
			Queries []any `json:"queries"`
		}
		if json.Unmarshal(payload["explore_domains"], &domains) == nil {
			for _, domain := range domains[:min(len(domains), 5)] {
				for _, word := range keywordWords(domain.Queries, 3) {
					if !slices.Contains(result.Explore, word) {
						result.Explore = append(result.Explore, word)
					}
				}
			}
		}
	}
	return result, nil
}

func keywordWords(words []any, cap int) []string {
	result := []string{}
	if cap <= 0 {
		return result
	}
	for _, value := range words {
		var text string
		switch word := value.(type) {
		case string:
			text = word
		case float64:
			text = fmt.Sprint(word)
		default:
			continue
		}
		text = limitRunes(strings.Join(strings.Fields(text), " "), 160)
		if text == "" || slices.Contains(result, text) {
			continue
		}
		result = append(result, text)
		if len(result) >= cap {
			break
		}
	}
	return result
}
