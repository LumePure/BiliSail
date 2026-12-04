package bilibili

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

func TestStableAccountAliasUsesCanonicalPlatformID(t *testing.T) {
	accountID, platformID, err := StableAccountAlias("00012345")
	if err != nil {
		t.Fatal(err)
	}
	if accountID != "bilibili-12345" || platformID != "12345" {
		t.Fatalf("alias = %q, platform ID = %q", accountID, platformID)
	}
}

func TestStableAccountAliasRejectsNonDecimalAndZeroIDs(t *testing.T) {
	for _, input := range []string{"", "0", "12x", "18446744073709551616"} {
		if _, _, err := StableAccountAlias(input); err == nil {
			t.Errorf("StableAccountAlias(%q) unexpectedly succeeded", input)
		}
	}
}

func TestNormalizeCandidatePreservesPublicFieldsWithoutCredentialMaterial(t *testing.T) {
	secret := fmt.Sprintf("synthetic-cookie-%d", time.Now().UnixNano())
	raw, err := json.Marshal(map[string]any{
		"bvid":     "BV1AbCdEfGhJ",
		"aid":      json.Number("123456789012"),
		"title":    "A public video",
		"desc":     "A short public description",
		"pubdate":  json.Number("1700000000"),
		"duration": json.Number("83"),
		"owner":    map[string]any{"name": "Creator", "mid": json.Number("7788")},
		"stat":     map[string]any{"view": json.Number("100"), "danmaku": json.Number("7")},
		"pic":      "https://i0.hdslb.com/bfs/archive/cover.jpg?token=discard-me",
		"cookie":   secret,
	})
	if err != nil {
		t.Fatal(err)
	}

	candidate, err := NormalizeCandidate(raw)
	if err != nil {
		t.Fatal(err)
	}
	if candidate.PlatformItemID != "BV1AbCdEfGhJ" || candidate.Kind != "video" {
		t.Fatalf("candidate identity = %q/%q", candidate.PlatformItemID, candidate.Kind)
	}
	if candidate.URL != "https://www.bilibili.com/video/BV1AbCdEfGhJ" || candidate.Title != "A public video" {
		t.Fatalf("candidate URL/title = %q / %q", candidate.URL, candidate.Title)
	}
	if candidate.Description != "A short public description" || candidate.PublishedAtMs == nil || *candidate.PublishedAtMs != 1_700_000_000_000 {
		t.Fatalf("candidate description/date = %q / %v", candidate.Description, candidate.PublishedAtMs)
	}
	metadata := string(candidate.Metadata)
	for _, forbidden := range []string{"cookie", secret, "discard-me", "token"} {
		if strings.Contains(strings.ToLower(metadata), strings.ToLower(forbidden)) {
			t.Errorf("candidate metadata contains %q: %s", forbidden, metadata)
		}
	}
	if !strings.Contains(metadata, `"authorName":"Creator"`) || !strings.Contains(metadata, `"durationMs":83000`) || !strings.Contains(metadata, `"playCount":100`) {
		t.Fatalf("public metadata fields were lost: %s", metadata)
	}
}

func TestNormalizeEventKeepsBilibiliActionAndDropsUnapprovedFields(t *testing.T) {
	secret := fmt.Sprintf("synthetic-cookie-%d", time.Now().UnixNano())
	raw, err := json.Marshal(map[string]any{
		"event_id":        "browser-event-42",
		"source_platform": "bilibili",
		"type":            "dislike",
		"timestamp":       json.Number("1730000000123"),
		"title":           "A public video",
		"url":             "https://www.bilibili.com/video/BV1AbCdEfGhJ?token=discard-me",
		"metadata": map[string]any{
			"content_id": "BV1AbCdEfGhJ",
			"cookie":     secret,
		},
		"context": map[string]any{"pageType": "video"},
	})
	if err != nil {
		t.Fatal(err)
	}

	event, err := NormalizeEvent(raw)
	if err != nil {
		t.Fatal(err)
	}
	if event.PlatformEventID != "browser-event-42" || event.EventType != "interaction" || event.OccurredAtMs != 1_730_000_000_123 {
		t.Fatalf("normalized event = %#v", event)
	}
	metadata := string(event.Metadata)
	if !strings.Contains(metadata, `"action":"dislike"`) || !strings.Contains(metadata, `"platformItemId":"BV1AbCdEfGhJ"`) {
		t.Fatalf("normalized action/content fields missing: %s", metadata)
	}
	for _, forbidden := range []string{"cookie", secret, "discard-me", "token"} {
		if strings.Contains(strings.ToLower(metadata), strings.ToLower(forbidden)) {
			t.Errorf("event metadata contains %q: %s", forbidden, metadata)
		}
	}
}

func TestNormalizeEventRejectsAnotherPlatform(t *testing.T) {
	_, err := NormalizeEvent(json.RawMessage(`{"event_id":"x","source_platform":"x","type":"click","timestamp":1}`))
	if err == nil {
		t.Fatal("an event from another platform was accepted into the Bilibili account")
	}
}

func TestCandidateBatchIdempotencyKeyIsStableForSameNormalizedInput(t *testing.T) {
	items := []CandidateInput{
		{PlatformItemID: "BV1AbCdEfGhJ", Kind: "video", URL: "https://www.bilibili.com/video/BV1AbCdEfGhJ", Title: "Video"},
	}
	first := CandidateBatchIdempotencyKey("attempt-1", items)
	if first == "" || first != CandidateBatchIdempotencyKey("attempt-1", items) {
		t.Fatal("replaying the same normalized candidate batch changed its idempotency key")
	}
	if first == CandidateBatchIdempotencyKey("attempt-2", items) {
		t.Fatal("different attempts unexpectedly share a candidate batch idempotency key")
	}
}

func TestRegisterAccountUsesStableBilibiliSourceAndVerifiedPlatformMID(t *testing.T) {
	repository := &registrationRepository{}
	account, err := RegisterAccount(context.Background(), repository, "principal-1", "00012345", "Creator", 1_730_000_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if account.SourceID != SourceID || account.AccountID != "bilibili-12345" || account.PlatformAccountID != "12345" || account.DisplayName != "Creator" {
		t.Fatalf("registered account = %#v", account)
	}
	if repository.sourceID != SourceID || repository.capabilities.SourceVersion != SourceVersion || repository.accountID != account.AccountID || repository.platformID != account.PlatformAccountID {
		t.Fatalf("registration calls = %#v", repository)
	}
}

type registrationRepository struct {
	sourceID     string
	capabilities sourceapi.Capabilities
	accountID    string
	platformID   string
}

func (repository *registrationRepository) UpsertCapabilities(_ context.Context, _, sourceID string, capabilities sourceapi.Capabilities, _ int64) (sourceapi.Source, error) {
	repository.sourceID = sourceID
	repository.capabilities = capabilities
	return sourceapi.Source{SourceID: sourceID, Capabilities: capabilities}, nil
}

func (repository *registrationRepository) UpsertAccount(_ context.Context, _, sourceID, accountID, platformID, displayName string, nowMs int64) (sourceapi.Account, error) {
	repository.sourceID = sourceID
	repository.accountID = accountID
	repository.platformID = platformID
	return sourceapi.Account{SourceID: sourceID, AccountID: accountID, PlatformAccountID: platformID, DisplayName: displayName, CreatedAtMs: nowMs, UpdatedAtMs: nowMs}, nil
}
