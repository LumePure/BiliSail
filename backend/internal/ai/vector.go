package ai

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"html"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

type candidateMetadata struct {
	Tags         []string `json:"tags"`
	Topics       []string `json:"topics"`
	Topic        string   `json:"topic"`
	Category     string   `json:"category"`
	CategoryName string   `json:"categoryName"`
	Creator      string   `json:"creator"`
	AuthorName   string   `json:"authorName"`
}

func candidateText(candidate sourceapi.Candidate) string {
	var metadata candidateMetadata
	_ = json.Unmarshal(candidate.Metadata, &metadata)
	tags := make([]string, 0, 16)
	seen := make(map[string]bool)
	appendTag := func(tag string) {
		tag = normalizedText(tag)
		if tag == "" || seen[tag] || len(tags) >= 24 {
			return
		}
		seen[tag] = true
		tags = append(tags, tag)
	}
	appendTag(metadata.Category)
	appendTag(metadata.CategoryName)
	appendTag(metadata.Topic)
	for _, value := range metadata.Topics {
		appendTag(value)
	}
	for _, value := range metadata.Tags {
		appendTag(value)
	}
	author := metadata.Creator
	if author == "" {
		author = metadata.AuthorName
	}

	const maxTagBytes = 1024
	tagText := truncateBytes(strings.Join(tags, " / "), maxTagBytes)
	fields := []struct{ label, value string }{
		{"标题", normalizedText(candidate.Title)},
		{"标签", tagText},
		{"作者", normalizedText(author)},
		{"简介", normalizedText(candidate.Description)},
	}
	var builder strings.Builder
	for _, field := range fields {
		if field.value == "" {
			continue
		}
		if builder.Len() > 0 {
			builder.WriteByte('\n')
		}
		if builder.Len()+len(field.label)+2 >= maxEmbeddingBytes {
			break
		}
		builder.WriteString(field.label)
		builder.WriteString(": ")
		remaining := maxEmbeddingBytes - builder.Len()
		builder.WriteString(truncateBytes(field.value, remaining))
		if builder.Len() >= maxEmbeddingBytes {
			break
		}
	}
	return strings.TrimSpace(builder.String())
}

func normalizedText(value string) string {
	value = html.UnescapeString(stripMarkup(value))
	return strings.Join(strings.Fields(value), " ")
}

func stripMarkup(value string) string {
	var builder strings.Builder
	inTag := false
	for _, r := range value {
		switch r {
		case '<':
			inTag = true
		case '>':
			if inTag {
				builder.WriteByte(' ')
				inTag = false
			} else {
				builder.WriteRune(r)
			}
		default:
			if !inTag {
				builder.WriteRune(r)
			}
		}
	}
	return builder.String()
}

func truncateBytes(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(value) <= limit {
		return value
	}
	value = value[:limit]
	for !utf8.ValidString(value) && len(value) > 0 {
		value = value[:len(value)-1]
	}
	return value
}

func contentFingerprint(text string) string {
	digest := sha256.Sum256([]byte(text))
	return hex.EncodeToString(digest[:])
}

func modelFingerprint(role RoleConfig) string {
	digest := sha256.Sum256([]byte(role.BaseURL + "\x00" + role.Model + "\x00" + strconv.Itoa(role.Dimensions)))
	return hex.EncodeToString(digest[:])
}

func profileText(view profile.View) string {
	parts := make([]string, 0, 32)
	add := func(label, value string) {
		if value = normalizedText(value); value != "" {
			parts = append(parts, label+": "+value)
		}
	}
	add("画像摘要", view.Core.Portrait)
	add("深层需求", strings.Join(view.Core.DeepNeeds, "、"))
	add("特质", strings.Join(view.Core.Traits, "、"))
	add("价值", strings.Join(append(append([]string(nil), view.Values.Principles...), view.Values.Drivers...), "、"))
	add("角色", strings.Join(view.Roles.Roles, "、"))
	add("阶段", view.Roles.LifeStage+" "+view.Roles.CurrentPhase)
	add("认知方式", strings.Join(view.Surface.CognitiveStyle, "、"))
	add("观看偏好", strings.Join([]string{view.Surface.PreferredPace, view.Preferences.PreferredDuration, strings.Join(view.Preferences.FavoriteCreators, "、")}, " "))
	for _, topic := range view.Interests {
		if topic.Polarity == "prefer" && topic.State != "archived" && topic.Weight > 0 {
			add("兴趣", topic.Name)
		}
	}
	return truncateBytes(strings.Join(parts, "\n"), maxEmbeddingBytes)
}

// Remote prompts receive the declared theme summary, not arbitrary profile
// prose created by a previous model or pasted into a local profile field.
func modelProfileText(view profile.View, local bool) string {
	if local {
		return profileText(view)
	}
	var topics []string
	for _, topic := range view.Interests {
		if !topic.LocalOnly && topic.Polarity == "prefer" && topic.State != "archived" && topic.Weight > 0 {
			topics = append(topics, normalizedText(topic.Name))
		}
	}
	return truncateBytes(strings.Join(topics, "、"), maxEmbeddingBytes)
}

func cosineSimilarity(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	dot, normA, normB := 0.0, 0.0, 0.0
	for i, value := range a {
		dot += float64(value) * float64(b[i])
		normA += float64(value) * float64(value)
		normB += float64(b[i]) * float64(b[i])
	}
	if normA == 0 || normB == 0 || math.IsNaN(dot) || math.IsInf(dot, 0) {
		return 0
	}
	return math.Max(-1, math.Min(1, dot/math.Sqrt(normA*normB)))
}
