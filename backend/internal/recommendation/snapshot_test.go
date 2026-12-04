package recommendation_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	rec "github.com/CKopoer/BiliSail/backend/internal/recommendation"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

func TestStartRejectsOversizedCandidateSnapshotAcrossPagesAndAccounts(t *testing.T) {
	f := newFixture(t)
	sources := &largeCandidatePages{
		Sources:     f.db,
		metadata:    json.RawMessage(`{"blob":"` + strings.Repeat("m", 58*1024) + `"}`),
		description: strings.Repeat("d", 4*1024),
	}
	directorCalled := false
	svc := rec.New(sources, f.db, rec.Options{
		Now:      func() time.Time { return f.now },
		Features: rec.Features{DirectorMode: "enforce", DirectorStrategy: "agent_only"},
		Providers: rec.Providers{Agent: directorFunc(func(_ context.Context, req rec.DirectorRequest) ([]string, error) {
			directorCalled = true
			ids := make([]string, req.Take)
			for i := range ids {
				ids[i] = req.Items[i].Candidate.CandidateID
			}
			return ids, nil
		})},
	})

	run, err := svc.Start(f.ctx, principal, a, rec.StartInput{
		IdempotencyKey: "oversized",
		Accounts:       []rec.Account{{Source: b.Source, Account: b.Account}},
	})
	if apiErr, ok := sourceapi.AsAPIError(err); !ok || apiErr.Status != http.StatusRequestEntityTooLarge ||
		apiErr.Code != "candidate_snapshot_too_large" {
		t.Errorf("Start error = %v, want HTTP 413 candidate_snapshot_too_large", err)
	}
	if run.ID != "" || run.Count != 0 {
		t.Errorf("Start returned a run despite overflow: %+v", run)
	}
	// The fourth page exceeds 16 MiB only with the strings included.
	// Each account alone stays below the budget; the fifth page should not be read.
	if sources.reads != 4 {
		t.Errorf("read %d candidate pages, want 4", sources.reads)
	}
	if directorCalled {
		t.Error("called the director for an oversized snapshot")
	}
	runs, err := svc.Runs(f.ctx, principal, a, "", 10)
	must(t, err)
	if len(runs) != 0 {
		t.Errorf("persisted a run despite overflow: %+v", runs)
	}
}

type largeCandidatePages struct {
	rec.Sources
	metadata    json.RawMessage
	description string
	reads       int
}

func (s *largeCandidatePages) ListCandidates(_ context.Context, _, source, _, after string, limit int) (sourceapi.CandidatePage, error) {
	s.reads++
	start := 0
	if after != "" {
		var err error
		start, err = strconv.Atoi(strings.TrimPrefix(after, source+":"))
		if err != nil {
			return sourceapi.CandidatePage{}, err
		}
	}
	total := 140
	if source == b.Source {
		total = 210
	}
	end := min(start+min(limit, 70), total)
	page := sourceapi.CandidatePage{Items: make([]sourceapi.Candidate, 0, end-start)}
	for i := start + 1; i <= end; i++ {
		id := fmt.Sprintf("%04d", i)
		page.Items = append(page.Items, sourceapi.Candidate{
			CandidateID: source + ":" + id, PlatformItemID: id, Kind: "video", Visibility: "public",
			URL: "https://example.test/watch/" + id, Title: "Candidate " + id,
			Description: s.description, Metadata: s.metadata,
		})
	}
	if end < total {
		page.NextCursor = page.Items[len(page.Items)-1].CandidateID
	}
	return page, nil
}
