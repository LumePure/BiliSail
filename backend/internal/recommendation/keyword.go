package recommendation

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

// These are the single-source planner defaults in OpenBiliClaw 61a2806.
const (
	KeywordCacheHigh       = 30
	KeywordCacheLow        = 10
	KeywordGenerationBatch = 30
	KeywordFetchBatch      = 5
	KeywordHistorySize     = 150
	KeywordHistoryWindow   = 48 * time.Hour
	KeywordPlanTTL         = 12 * time.Hour
	KeywordPoolTarget      = PoolTarget
)

type KeywordPlanner interface {
	CacheKey(profile.View) string
	Plan(context.Context, KeywordRequest) (KeywordPlan, error)
}

type KeywordPoolSnapshot struct {
	Usable      int            `json:"usable"`
	Target      int            `json:"target"`
	TopicCounts map[string]int `json:"topic_counts"`
}

type KeywordRequest struct {
	Scope          profile.Scope
	Profile        profile.View
	Pool           KeywordPoolSnapshot
	RecentKeywords []string
	Need           int
	At             time.Time
}

// Present preserves the difference between an explicit list and an omission.
type KeywordPlan struct {
	Keywords []string `json:"keywords"`
	Explore  []string `json:"explore"`
	Present  bool     `json:"present"`
}

type KeywordUse struct {
	Keyword   string `json:"keyword"`
	Kind      string `json:"kind"`
	UsedAtMs  int64  `json:"usedAtMs"`
	LocalOnly bool   `json:"localOnly,omitempty"`
}

// The account-owned queue, response cache and short generation lease share one
// transaction. A model call always runs after that transaction commits.
type KeywordPlanCache struct {
	ProfileKey    string       `json:"profileKey"`
	Pending       []string     `json:"pending"`
	Explore       []string     `json:"explore"`
	Used          []KeywordUse `json:"used"`
	Status        string       `json:"status"`
	ErrorCode     string       `json:"errorCode,omitempty"`
	GeneratedAtMs int64        `json:"generatedAtMs"`
	ExpiresAtMs   int64        `json:"expiresAtMs"`
	GenerationKey string       `json:"generationKey,omitempty"`
	LeaseOwner    string       `json:"leaseOwner,omitempty"`
	LeaseUntilMs  int64        `json:"leaseUntilMs,omitempty"`
	LocalOnly     bool         `json:"localOnly,omitempty"`
}

func (s *Service) ClaimKeywords(ctx context.Context, p sourceapi.Principal, scope profile.Scope, limit int) (DiscoveryHints, error) {
	if limit <= 0 || limit > KeywordCacheHigh {
		return DiscoveryHints{}, bad("invalid_keyword_limit", "keyword limit must be between 1 and 30")
	}
	return s.keywordDiscovery(ctx, p, scope, limit)
}

func keywordProfileKey(view profile.View, model KeywordPlanner) string {
	// High-churn observations and timestamps must not invalidate search plans.
	view.SourceCursor, view.Awareness, view.Insights, view.LayerEvidence = 0, nil, nil, nil
	view.Core.Portrait, view.Surface.Context = "", ""
	view.Interests = slices.Clone(view.Interests)
	for i := range view.Interests {
		view.Interests[i].Count, view.Interests[i].LastAtMs = 0, 0
		view.Interests[i].Weight = math.Round(view.Interests[i].Weight*10) / 10
	}
	sort.Slice(view.Interests, func(i, j int) bool { return view.Interests[i].Name < view.Interests[j].Name })
	probes := make([]profile.Probe, 0)
	for _, probe := range view.Probes {
		if probe.Kind == "interest" && probe.Status == "active" {
			probes = append(probes, profile.Probe{Topic: probe.Topic, Kind: probe.Kind, Status: probe.Status})
		}
	}
	view.Probes = probes
	raw, _ := json.Marshal(view)
	modelKey := "unconfigured"
	if model != nil {
		modelKey = model.CacheKey(view)
	}
	return fmt.Sprintf("%s:%t:%x", modelKey, keywordIncludesPrivate(model), sha256.Sum256(raw))
}

func (s *Service) keywordDiscovery(ctx context.Context, p sourceapi.Principal, scope profile.Scope, claim int) (DiscoveryHints, error) {
	if err := s.prepare(ctx, p, scope); err != nil {
		return DiscoveryHints{}, err
	}
	if err := s.activatePipeline(ctx, scope); err != nil {
		return DiscoveryHints{}, err
	}
	now := s.now()
	model := s.config.Load().providers.Keywords
	var snapshot accountSnapshot
	if err := s.store.LearningTx(ctx, func(tx Tx) error {
		var err error
		snapshot, err = readSnapshot(ctx, tx, scope, now.UnixMilli())
		return err
	}); err != nil {
		return DiscoveryHints{}, err
	}
	pool, err := s.keywordPoolSnapshot(ctx, scope, snapshot, now.UnixMilli())
	if err != nil {
		return DiscoveryHints{}, err
	}
	key := keywordProfileKey(snapshot.view, model)
	var cache KeywordPlanCache
	var request KeywordRequest
	var generationKey, owner string
	var needsGeneration bool
	err = s.store.LearningTx(ctx, func(tx Tx) error {
		var err error
		cache, _, err = tx.LoadKeywordPlan(ctx, scope)
		if err != nil {
			return err
		}
		cache = currentKeywordCache(cache, key, now.UnixMilli())
		request = KeywordRequest{Scope: scope, Profile: snapshot.view, Pool: pool,
			RecentKeywords: keywordHistory(cache, keywordIncludesPrivate(model), now.UnixMilli()), Need: min(KeywordGenerationBatch, KeywordCacheHigh-len(cache.Pending)), At: now}
		// A stable profile and unchanged pool/history reuse the same generation.
		// Consumption changes recent_keywords and therefore advances the cache.
		raw, _ := json.Marshal(struct {
			Key    string
			Pool   KeywordPoolSnapshot
			Recent []string
		}{key, pool, request.RecentKeywords})
		generationKey = string(raw)
		needsGeneration = len(cache.Pending) < KeywordCacheLow && pool.Usable < pool.Target &&
			cache.LeaseUntilMs <= now.UnixMilli() && cache.GenerationKey != generationKey
		if needsGeneration {
			owner, err = randomID()
			if err != nil {
				return err
			}
			cache.LeaseOwner, cache.LeaseUntilMs = owner, now.Add(time.Minute).UnixMilli()
		}
		return tx.SaveKeywordPlan(ctx, scope, cache)
	})
	if err != nil {
		return DiscoveryHints{}, err
	}
	if needsGeneration {
		plan := KeywordPlan{}
		state, errorCode := "ready", ""
		if model == nil {
			state = "unconfigured"
			fallback := discoveryHints(snapshot)
			plan = KeywordPlan{Present: true, Keywords: keywordFallback(snapshot.view), Explore: fallback.Explore}
		} else {
			planCtx, cancel := context.WithTimeout(ctx, 42*time.Second)
			plan, err = model.Plan(planCtx, request)
			cancel()
			if ctx.Err() != nil {
				s.releaseKeywordLease(context.WithoutCancel(ctx), scope, owner)
				return DiscoveryHints{}, ctx.Err()
			}
			if err != nil || !plan.Present {
				state = "fallback_omitted"
				if err != nil {
					state, errorCode = "fallback_failed", "provider_failed"
					if apiErr, ok := sourceapi.AsAPIError(err); ok {
						errorCode = apiErr.Code
					}
				}
				fallback := discoveryHints(snapshot)
				plan = KeywordPlan{Present: true, Keywords: keywordFallback(snapshot.view), Explore: fallback.Explore}
			} else if len(plan.Keywords) == 0 {
				state = "declined"
			}
		}
		err = s.store.LearningTx(ctx, func(tx Tx) error {
			var err error
			cache, _, err = tx.LoadKeywordPlan(ctx, scope)
			if err != nil || cache.LeaseOwner != owner {
				return err
			}
			latest, err := readSnapshot(ctx, tx, scope, s.now().UnixMilli())
			if err != nil {
				return err
			}
			latestKey := keywordProfileKey(latest.view, s.config.Load().providers.Keywords)
			if latestKey != key {
				cache = currentKeywordCache(cache, latestKey, s.now().UnixMilli())
				cache.Status = "profile_changed"
				return tx.SaveKeywordPlan(ctx, scope, cache)
			}
			cache.Pending = appendKeywordWords(cache.Pending, plan.Keywords, cache, KeywordCacheHigh, s.now().UnixMilli())
			if latest.view.Preferences.Exploration > 0 {
				cache.Explore = appendKeywordWords(cache.Explore, plan.Explore, cache, 15, s.now().UnixMilli())
			}
			if state != "declined" && len(cache.Pending) < KeywordCacheLow {
				recycleKeywordWords(&cache, KeywordCacheLow-len(cache.Pending), s.now().UnixMilli(), model == nil || keywordIncludesPrivate(model))
			}
			cache.GenerationKey = generationKey
			cache.LocalOnly = keywordIncludesPrivate(model) || model == nil || (state != "ready" && len(plan.Explore) > 0)
			if state == "fallback_failed" {
				cache.GenerationKey = ""
			}
			if state == "ready" && len(cache.Pending) == 0 && len(cache.Explore) == 0 {
				state = "exhausted"
			}
			cache.GeneratedAtMs, cache.ExpiresAtMs = s.now().UnixMilli(), s.now().Add(KeywordPlanTTL).UnixMilli()
			cache.Status, cache.ErrorCode, cache.LeaseOwner, cache.LeaseUntilMs = state, errorCode, "", 0
			return tx.SaveKeywordPlan(ctx, scope, cache)
		})
		if err != nil {
			return DiscoveryHints{}, err
		}
	}
	var hints DiscoveryHints
	err = s.store.LearningTx(ctx, func(tx Tx) error {
		latest, err := readSnapshot(ctx, tx, scope, s.now().UnixMilli())
		if err != nil {
			return err
		}
		cache, _, err = tx.LoadKeywordPlan(ctx, scope)
		if err != nil {
			return err
		}
		cache = currentKeywordCache(cache, keywordProfileKey(latest.view, s.config.Load().providers.Keywords), s.now().UnixMilli())
		hints = discoveryHints(latest)
		hints.Keywords = slices.Clone(cache.Pending[:min(len(cache.Pending), KeywordFetchBatch)])
		hints.Explore = slices.Clone(cache.Explore[:min(len(cache.Explore), KeywordFetchBatch)])
		if claim > 0 {
			hints.Keywords, hints.Explore = claimKeywordWords(&cache, claim, s.now().UnixMilli())
		}
		if hints.Keywords == nil {
			hints.Keywords = []string{}
		}
		if hints.Explore == nil {
			hints.Explore = []string{}
		}
		hints.KeywordState, hints.KeywordErrorCode = cache.Status, cache.ErrorCode
		if cache.LeaseUntilMs > s.now().UnixMilli() {
			hints.KeywordState = "planning"
		}
		if hints.KeywordState == "" && pool.Usable >= pool.Target {
			hints.KeywordState = "pool_full"
		}
		hints.PendingKeywords, hints.PendingExplore = len(cache.Pending), len(cache.Explore)
		hints.PoolAvailable = pool.Usable
		return tx.SaveKeywordPlan(ctx, scope, cache)
	})
	return hints, err
}

func keywordFallback(view profile.View) []string {
	ranked := slices.Clone(view.Interests)
	sort.SliceStable(ranked, func(i, j int) bool { return ranked[i].Weight > ranked[j].Weight })
	words := []string{}
	for _, topic := range ranked {
		if topic.Polarity == "prefer" && topic.State != "archived" && !topic.LocalOnly && !slices.Contains(words, topic.Name) {
			words = append(words, topic.Name)
		}
		if len(words) >= KeywordGenerationBatch {
			break
		}
	}
	return words
}

func currentKeywordCache(cache KeywordPlanCache, key string, now int64) KeywordPlanCache {
	used := cache.Used
	used = used[max(0, len(used)-KeywordHistorySize):]
	if cache.ProfileKey != key || (cache.ExpiresAtMs > 0 && cache.ExpiresAtMs <= now) {
		cache = KeywordPlanCache{ProfileKey: key}
	}
	cache.Used = used
	return cache
}

func keywordIncludesPrivate(model KeywordPlanner) bool {
	private, ok := model.(interface{ IncludesPrivate() bool })
	return ok && private.IncludesPrivate()
}

func keywordHistory(cache KeywordPlanCache, includePrivate bool, now int64) []string {
	words := make([]string, 0, len(cache.Used))
	for _, used := range cache.Used {
		if used.UsedAtMs > now-KeywordHistoryWindow.Milliseconds() && (includePrivate || !used.LocalOnly) {
			words = append(words, used.Keyword)
		}
	}
	return words
}

func keywordMatch(word string) string {
	word = strings.Map(func(r rune) rune {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return -1
		}
		return unicode.ToLower(r)
	}, word)
	// OpenBiliClaw's cooldown family strips only generic trailing form words.
	suffixes := []string{"深度解析", "技术解析", "原理解析", "复盘分析", "实测评测", "入门教程", "完整教程", "详细教程",
		"教程", "复盘", "解析", "分析", "盘点", "解说", "科普", "测评", "评测", "实测", "推荐", "攻略", "教学",
		"explained", "tutorial", "analysis", "review", "guide", "tips"}
	for {
		trimmed := word
		for _, suffix := range suffixes {
			if strings.HasSuffix(word, suffix) && len(word) > len(suffix) {
				trimmed = strings.TrimSuffix(word, suffix)
				break
			}
		}
		if trimmed == word {
			return word
		}
		word = trimmed
	}
}

func appendKeywordWords(pending, words []string, cache KeywordPlanCache, limit int, now int64) []string {
	seen := make(map[string]bool)
	for _, word := range pending {
		seen[keywordMatch(word)] = true
	}
	for _, word := range cache.Pending {
		seen[keywordMatch(word)] = true
	}
	for _, word := range cache.Explore {
		seen[keywordMatch(word)] = true
	}
	for _, used := range cache.Used {
		if used.UsedAtMs > now-KeywordHistoryWindow.Milliseconds() {
			seen[keywordMatch(used.Keyword)] = true
		}
	}
	for _, word := range words {
		word = strings.Join(strings.Fields(word), " ")
		key := keywordMatch(word)
		if key == "" || seen[key] || len(pending) >= limit {
			continue
		}
		seen[key] = true
		pending = append(pending, word)
	}
	return pending
}

func recycleKeywordWords(cache *KeywordPlanCache, need int, now int64, includePrivate bool) {
	seen := make(map[string]bool)
	for _, word := range cache.Pending {
		seen[keywordMatch(word)] = true
	}
	for _, word := range cache.Explore {
		seen[keywordMatch(word)] = true
	}
	for _, used := range cache.Used {
		if used.UsedAtMs > now-KeywordHistoryWindow.Milliseconds() {
			seen[keywordMatch(used.Keyword)] = true
		}
	}
	oldest := slices.Clone(cache.Used)
	sort.SliceStable(oldest, func(i, j int) bool { return oldest[i].UsedAtMs < oldest[j].UsedAtMs })
	for _, used := range oldest {
		key := keywordMatch(used.Keyword)
		if need <= 0 {
			return
		}
		if used.Kind != "regular" || key == "" || seen[key] || used.UsedAtMs > now-KeywordHistoryWindow.Milliseconds() || (used.LocalOnly && !includePrivate) {
			continue
		}
		cache.Pending = append(cache.Pending, used.Keyword)
		seen[key] = true
		need--
	}
}

func claimKeywordWords(cache *KeywordPlanCache, limit int, now int64) ([]string, []string) {
	regularLimit := limit
	if len(cache.Explore) > 0 {
		regularLimit--
	}
	regular := slices.Clone(cache.Pending[:min(regularLimit, len(cache.Pending))])
	cache.Pending = cache.Pending[len(regular):]
	explore := slices.Clone(cache.Explore[:min(limit-len(regular), len(cache.Explore))])
	cache.Explore = cache.Explore[len(explore):]
	for _, word := range regular {
		cache.Used = append(cache.Used, KeywordUse{Keyword: word, Kind: "regular", UsedAtMs: now, LocalOnly: cache.LocalOnly})
	}
	for _, word := range explore {
		cache.Used = append(cache.Used, KeywordUse{Keyword: word, Kind: "explore", UsedAtMs: now, LocalOnly: cache.LocalOnly})
	}
	cache.Used = cache.Used[max(0, len(cache.Used)-KeywordHistorySize):]
	return regular, explore
}

func (s *Service) releaseKeywordLease(ctx context.Context, scope profile.Scope, owner string) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_ = s.store.LearningTx(ctx, func(tx Tx) error {
		cache, _, err := tx.LoadKeywordPlan(ctx, scope)
		if err != nil || cache.LeaseOwner != owner {
			return err
		}
		cache.LeaseOwner, cache.LeaseUntilMs = "", 0
		return tx.SaveKeywordPlan(ctx, scope, cache)
	})
}

func (s *Service) keywordPoolSnapshot(ctx context.Context, scope profile.Scope, snapshot accountSnapshot, now int64) (KeywordPoolSnapshot, error) {
	pool := KeywordPoolSnapshot{Target: KeywordPoolTarget, TopicCounts: map[string]int{}}
	items, err := s.readyDiscoveryPool(ctx, scope, snapshot, now)
	for _, item := range items {
		pool.Usable++
		if item.Candidate.Visibility != "public" {
			continue
		}
		if item.Assessment.TopicGroup != "" {
			pool.TopicCounts[item.Assessment.TopicGroup]++
		}
	}
	return pool, err
}
