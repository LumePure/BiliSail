package ai

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	rec "github.com/CKopoer/BiliSail/backend/internal/recommendation"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

//go:embed expression_prompt.txt
var expressionPrompt string

type expressionProvider struct {
	config RoleConfig
}

func (p *expressionProvider) IncludesPrivate() bool {
	return (&discoveryProvider{config: p.config}).IncludesPrivate()
}

func (p *expressionProvider) CacheKey(view profile.View) string {
	projection := discoveryProfilePrompt(view, p.IncludesPrivate())
	return fmt.Sprintf("expression-v1:%s:%x", modelFingerprint(p.config), sha256.Sum256([]byte(projection)))
}

type expressionItem struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Author      string   `json:"author,omitempty"`
	Description string   `json:"description,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	ContentType string   `json:"content_type"`
	Strategy    string   `json:"source_strategy,omitempty"`
	Style       string   `json:"style_key,omitempty"`
	Group       string   `json:"topic_group,omitempty"`
	Published   string   `json:"published_at,omitempty"`
	Evaluated   string   `json:"evaluated_at,omitempty"`
}

func (p *expressionProvider) Write(ctx context.Context, request rec.ExpressionRequest) (map[string]rec.ExpressionCopy, error) {
	client, err := newOpenAIClient(p.config, 28*time.Second)
	if err != nil {
		return nil, err
	}
	items := make([]expressionItem, 0, len(request.Candidates))
	ids := make([]string, 0, len(request.Candidates))
	for _, item := range request.Candidates {
		candidate := item.Candidate
		if !client.allowsCandidate(candidate) {
			continue
		}
		var metadata struct {
			candidateMetadata
			Strategy string `json:"discoveryStrategy"`
		}
		_ = json.Unmarshal(candidate.Metadata, &metadata)
		author := metadata.AuthorName
		if author == "" {
			author = metadata.Creator
		}
		data := expressionItem{
			ID: strconv.Itoa(len(items)), Title: limitRunes(normalizedText(candidate.Title), 300),
			Author: limitRunes(normalizedText(author), 100), Description: limitRunes(normalizedText(candidate.Description), 400),
			Tags: rec.CandidateTopics(candidate.Metadata), ContentType: candidate.Kind, Strategy: metadata.Strategy,
			Style: item.Assessment.StyleKey, Group: item.Assessment.TopicGroup,
		}
		if item.Assessment.EvaluatedAtMs > 0 {
			data.Evaluated = time.UnixMilli(item.Assessment.EvaluatedAtMs).UTC().Format(time.RFC3339)
		}
		if candidate.PublishedAtMs != nil && *candidate.PublishedAtMs > 0 && *candidate.PublishedAtMs <= item.Assessment.EvaluatedAtMs {
			data.Published = time.UnixMilli(*candidate.PublishedAtMs).UTC().Format(time.RFC3339)
		}
		items, ids = append(items, data), append(ids, candidate.CandidateID)
	}
	results := make(map[string]rec.ExpressionCopy, len(items))
	if len(items) == 0 {
		return results, nil
	}
	prefix := discoveryProfilePrompt(request.Profile, client.local) + discoveryPromptBlock("source_platform", request.Scope.Source) +
		discoveryPromptBlock("tone_profile", map[string]any{
			"density": request.Profile.Preferences.PreferredDuration,
			"warmth":  "自然友好", "humor": "克制", "directness": "直接说明具体内容和兴趣的联系",
		})
	retries := 6
	var write func([]expressionItem, int) error
	write = func(batch []expressionItem, depth int) error {
		if depth > 0 {
			if depth > 3 || retries == 0 {
				return nil
			}
			retries--
		}
		wire := slices.Clone(batch)
		for i := range wire {
			wire[i].ID = strconv.Itoa(i)
		}
		payload, err := json.Marshal(wire)
		if err != nil {
			return err
		}
		content, err := client.chatWithTokenBudget(ctx, []chatMessage{
			{Role: "system", Content: expressionPrompt},
			{Role: "user", Content: prefix + "<content_batch>\n" + string(payload) + "\n</content_batch>"},
		}, true, 8192)
		if err != nil {
			apiErr, ok := sourceapi.AsAPIError(err)
			if !ok || (apiErr.Code != "ai_invalid_response" && apiErr.Code != "ai_incomplete_response") {
				return err
			}
		}
		copies := parseExpressionCopies(content, len(batch))
		missing := make([]expressionItem, 0, len(batch))
		for i, item := range batch {
			copy, found := copies[strconv.Itoa(i)]
			if !found {
				missing = append(missing, item)
				continue
			}
			originalIndex, _ := strconv.Atoi(item.ID)
			results[ids[originalIndex]] = copy
		}
		if len(missing) == 0 {
			return nil
		}
		if len(missing) == len(batch) && len(batch) > 1 {
			mid := len(missing) / 2
			if err := write(missing[:mid], depth+1); err != nil {
				return err
			}
			return write(missing[mid:], depth+1)
		}
		return write(missing, depth+1)
	}
	err = write(items, 0)
	return results, err
}

func parseExpressionCopies(content string, size int) map[string]rec.ExpressionCopy {
	var wrapper struct {
		Results []json.RawMessage `json:"results"`
	}
	var rows []json.RawMessage
	if json.Unmarshal([]byte(content), &wrapper) == nil && wrapper.Results != nil {
		rows = wrapper.Results
	} else if json.Unmarshal([]byte(content), &rows) != nil {
		rows = []json.RawMessage{json.RawMessage(content)}
	}
	counts := make(map[string]int, len(rows))
	byID := make(map[string]rec.ExpressionCopy, len(rows))
	byCopy := make(map[string][]string, len(rows))
	for _, raw := range rows {
		var identity struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(raw, &identity) != nil {
			continue
		}
		if identity.ID == "" && size == 1 && len(rows) == 1 {
			identity.ID = "0"
		}
		index, err := strconv.Atoi(identity.ID)
		if err != nil || index < 0 || index >= size || strconv.Itoa(index) != identity.ID {
			continue
		}
		counts[identity.ID]++
		var copy rec.ExpressionCopy
		if json.Unmarshal(raw, &copy) != nil {
			continue
		}
		copy.Expression, copy.TopicLabel = strings.TrimSpace(copy.Expression), strings.TrimSpace(copy.TopicLabel)
		if copy.Expression == "" || copy.TopicLabel == "" {
			continue
		}
		byID[identity.ID] = copy
		byCopy[copy.Expression] = append(byCopy[copy.Expression], identity.ID)
	}
	for id, copy := range byID {
		if counts[id] != 1 || len(byCopy[copy.Expression]) != 1 {
			delete(byID, id)
		}
	}
	return byID
}
