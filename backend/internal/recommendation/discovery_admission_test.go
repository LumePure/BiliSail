package recommendation_test

import (
	"encoding/json"
	"testing"

	rec "github.com/CKopoer/BiliSail/backend/internal/recommendation"
)

func newStartInput(t *testing.T, raw string) rec.StartInput {
	t.Helper()
	var input rec.StartInput
	must(t, json.Unmarshal([]byte(raw), &input))
	return input
}

func TestDiscoveryRunDoesNotRankImportedHistory(t *testing.T) {
	f := newFixture(t)
	f.item(a, "history", "wood", 0, "")
	f.item(a, "discovery", "wood", 0, `,"discoveryStrategy":"search"`)
	// Discover-only is an additive wire option. Existing callers can
	// still start a run over the original source candidate inventory.
	input := newStartInput(t, `{"discovery":true}`)
	run, err := f.svc.Start(f.ctx, principal, a, input)
	must(t, err)
	page, err := f.svc.Page(f.ctx, principal, a, run.ID, "", 10)
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].Candidate.CandidateID != "demo:discovery" {
		t.Fatalf("discovery page: %+v", page)
	}
}
