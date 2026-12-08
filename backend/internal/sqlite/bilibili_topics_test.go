package sqlite

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	rec "github.com/CKopoer/BiliSail/backend/internal/recommendation"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

func TestBilibiliHistoricalEvidenceUsesNewCandidateTopics(t *testing.T) {
	ctx := t.Context()
	store, err := Open(filepath.Join(t.TempDir(), "history.sqlite"))
	replayOK(t, err)
	defer store.Close()
	scope := profile.Scope{Principal: "owner", Source: "bilibili", Account: "bilibili-42"}
	principal := sourceapi.Principal{ID: scope.Principal, AllowedSources: []string{scope.Source}, RecommendationProfile: true}
	_, err = store.UpsertCapabilities(ctx, scope.Principal, scope.Source, sourceapi.Capabilities{
		SourceVersion: "v1", CandidateTypes: []string{"video"}, EventTypes: []string{"watch"},
	}, replayTestAt)
	replayOK(t, err)
	_, err = store.UpsertAccount(ctx, scope.Principal, scope.Source, scope.Account, "42", "", replayTestAt)
	replayOK(t, err)
	ingest := func(key, metadata string) {
		t.Helper()
		_, err := store.IngestCandidates(ctx, scope.Principal, scope.Source, scope.Account, sourceapi.CandidateBatch{
			IdempotencyKey: key,
			Items: []sourceapi.CandidateInput{{
				PlatformItemID: "BV1AbCdEfGhJ", Kind: "video",
				URL: "https://www.bilibili.com/video/BV1AbCdEfGhJ", Title: "fixture", Metadata: json.RawMessage(metadata),
			}},
		}, replayTestAt)
		replayOK(t, err)
	}
	ingest("old-history", `{"authorName":"channel name"}`)
	_, err = store.IngestEvents(ctx, scope.Principal, scope.Source, scope.Account, sourceapi.EventBatch{
		IdempotencyKey: "old-watch",
		Items: []sourceapi.EventInput{{
			PlatformEventID: "watch-1", CandidateID: "bilibili:BV1AbCdEfGhJ", EventType: "watch",
			OccurredAtMs: replayTestAt, Metadata: json.RawMessage(`{"watchSeconds":90,"videoDurationSeconds":100}`),
		}},
	}, replayTestAt)
	replayOK(t, err)
	svc := rec.New(store, store, rec.Options{Now: func() time.Time { return time.UnixMilli(replayTestAt) }})
	before, err := svc.Profile(ctx, principal, scope)
	replayOK(t, err)
	if len(before.Interests) != 0 {
		t.Fatalf("topicless input created interests: %+v", before.Interests)
	}
	ingest("resynced-history", `{"categoryName":"科学科普","authorName":"channel name"}`)
	got, err := svc.Profile(ctx, principal, scope)
	replayOK(t, err)
	if len(got.Interests) != 1 || got.Interests[0].Name != "科学科普" || got.Interests[0].Count != 1 || got.SourceCursor != before.SourceCursor {
		t.Fatalf("resync should enrich the same watch event: %+v", got.Interests)
	}
	ingest("sparse-feed", `{"authorName":"channel name"}`)
	got, err = svc.Profile(ctx, principal, scope)
	replayOK(t, err)
	if len(got.Interests) != 1 || got.Interests[0].Count != 1 {
		t.Fatalf("an influx of sparse candidates should preserve evidence: %+v", got.Interests)
	}
	items, err := svc.Evidence(ctx, principal, scope, 0, 20)
	replayOK(t, err)
	if len(items) != 1 || items[0].Kind != "watch.completed" || items[0].LedgerID != 1 {
		t.Fatalf("rewrote event identity or inserted duplicates: %+v", items)
	}
	replayOK(t, svc.RetractEvent(ctx, principal, scope, items[0].Sequence))
	got, err = svc.Profile(ctx, principal, scope)
	replayOK(t, err)
	if len(got.Interests) != 0 {
		t.Fatalf("enrichment bypassed retraction: %+v", got.Interests)
	}
}
