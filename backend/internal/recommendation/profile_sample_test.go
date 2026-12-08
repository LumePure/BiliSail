package recommendation

import (
	"fmt"
	"slices"
	"testing"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
)

func TestProfileSampleReservesEarlyFavoritesAndCoversWatchTimeline(t *testing.T) {
	var history []profile.Evidence
	for i := range 600 {
		kind := "watch.progress"
		if i == 2 {
			kind = "favorite"
		} else if i%3 == 0 {
			kind = "watch.completed"
		}
		history = append(history, profile.Evidence{
			ID: fmt.Sprint(i), LedgerID: int64(i + 1), Kind: kind, AtMs: int64(i) * profile.DayMs,
		})
	}
	history[3].RetractedAtMs = profile.DayMs
	got := sampleProfileEvidence(history)
	if len(got) != 100 || !slices.ContainsFunc(got, func(item profile.Evidence) bool { return item.ID == "2" }) ||
		slices.ContainsFunc(got, func(item profile.Evidence) bool { return item.ID == "3" }) {
		t.Fatal("expected a representative, retraction-aware 100-item sample")
	}
	for i := range 6 {
		if !slices.ContainsFunc(got, func(item profile.Evidence) bool {
			return item.Kind == "watch.completed" && item.AtMs/(100*profile.DayMs) == int64(i)
		}) {
			t.Fatalf("no completed view survived in history segment %d", i)
		}
	}
}

func TestImportedShortWatchesRemainWeakUnlessCompleted(t *testing.T) {
	input := contentMetadata{WatchSeconds: 5, VideoDurationSeconds: 100}
	if got := normalizeEvent("watch", input); got != "" {
		t.Fatalf("ordinary live watch changed: %q", got)
	}
	input.SourceHistory = true
	if got := normalizeEvent("watch", input); got != "watch.quick" || profile.Weight(got) >= profile.Weight("watch.progress") {
		t.Fatalf("short history watch not retained as weak evidence: %q", got)
	}
	input.VideoDurationSeconds = 6
	if got := normalizeEvent("watch", input); got != "watch.completed" {
		t.Fatalf("short completed video not recognized: %q", got)
	}
}
