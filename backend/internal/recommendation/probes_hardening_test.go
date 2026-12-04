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

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	rec "github.com/CKopoer/BiliSail/backend/internal/recommendation"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

func TestDeferredProbeStartsFreshAfterOfflineAndPersistsItsWindow(t *testing.T) {
	f := newFixture(t)
	p, err := f.svc.Propose(f.ctx, principal, a, "craft", "interest")
	must(t, err)
	_, err = f.svc.ProbeAction(f.ctx, principal, a, p.ID, "defer")
	must(t, err)
	f.now = f.now.Add(30 * 24 * time.Hour)
	// Facts already in the ledger when the window starts do not promote it.
	for _, id := range []string{"old1", "old2", "old3"} {
		f.item(a, id, "craft", 0, "")
		f.event(a, id, "demo:"+id, "like")
	}
	v, err := f.svc.Profile(f.ctx, principal, a)
	must(t, err)
	first := v.Probes[0]
	if first.Status != "active" || first.Defers != 1 || first.ObservationStartMs != f.now.UnixMilli() ||
		first.UntilMs != f.now.Add(14*24*time.Hour).UnixMilli() || len(first.EvidenceIDs) != 0 {
		t.Fatalf("first observation after offline = %+v, want a fresh active window", first)
	}
	must(t, f.db.Close())
	f.open()
	f.now = f.now.Add(13 * 24 * time.Hour)
	for _, id := range []string{"new1", "new2", "new3"} {
		f.item(a, id, "craft", 0, "")
		f.event(a, id, "demo:"+id, "like")
	}
	v, err = f.svc.Profile(f.ctx, principal, a)
	must(t, err)
	got := v.Probes[0]
	if got.Status != "promoted" || got.UntilMs != first.UntilMs || got.ObservationStartMs != first.ObservationStartMs || len(got.EvidenceIDs) != 3 {
		t.Fatalf("reopened observation = %+v, want the original window with new evidence", got)
	}
}

func TestRestoreCanBeTheFirstObservationOfADueDeferredProbe(t *testing.T) {
	f := newFixture(t)
	p, err := f.svc.Propose(f.ctx, principal, a, "craft", "avoidance")
	must(t, err)
	_, err = f.svc.ProbeAction(f.ctx, principal, a, p.ID, "defer")
	must(t, err)
	f.now = f.now.Add(8 * 24 * time.Hour)
	v, err := f.svc.ProbeAction(f.ctx, principal, a, p.ID, "restore")
	must(t, err)
	got := v.Probes[0]
	if got.Status != "active" || got.Defers != 1 || got.UntilMs != f.now.Add(3*24*time.Hour).UnixMilli() {
		t.Fatalf("restored = %+v, want a fresh active window", got)
	}
}

func TestProbeGenerationRevisitsExpiryButNotUserRejection(t *testing.T) {
	f := newFixture(t)
	_, err := f.svc.Correct(f.ctx, principal, a, profile.Correction{Topic: "woodwork", Polarity: "prefer"})
	must(t, err)
	f.item(a, "adjacent", "woodwork", 0, `,"tags":["accept-revisit","never-revisit"]`)
	p, err := f.svc.Propose(f.ctx, principal, a, "never-revisit", "interest")
	must(t, err)
	_, err = f.svc.ProbeAction(f.ctx, principal, a, p.ID, "reject")
	must(t, err)
	_, err = f.svc.Propose(f.ctx, principal, a, "never-revisit", "interest")
	code(t, err, "probe_exists")
	_, err = f.svc.Propose(f.ctx, principal, a, "accept-revisit", "interest")
	must(t, err)
	f.now = f.now.Add(31 * 24 * time.Hour)
	v, err := f.svc.GenerateProbes(f.ctx, principal, a)
	must(t, err)
	if len(v.Probes) != 3 || v.Probes[0].Status != "rejected" || v.Probes[1].Status != "expired" ||
		v.Probes[2].Topic != "accept-revisit" || v.Probes[2].Status != "active" {
		t.Fatalf("after cooldown = %+v, want only the expired topic re-proposed", v.Probes)
	}
	// Make the rejected topic the only eligible adjacency.
	_, err = f.svc.Correct(f.ctx, principal, a, profile.Correction{Topic: "accept-revisit", Polarity: "neutral"})
	must(t, err)
	v, err = f.svc.GenerateProbes(f.ctx, principal, a)
	must(t, err)
	if len(v.Probes) != 3 {
		t.Fatalf("automatically re-proposed a user-rejected topic: %+v", v.Probes)
	}
	if _, err := f.svc.Propose(f.ctx, principal, a, "never-revisit", "interest"); err != nil {
		t.Fatalf("explicit proposal after the reject cooldown: %v", err)
	}
}

func TestGenerateProbesRejectsIncompleteCandidateScan(t *testing.T) {
	for _, tt := range []struct {
		name     string
		total    int
		padding  int
		requests int
		code     string
	}{
		{name: "byte budget includes ineligible rows", total: 400, padding: 60 * 1024, requests: 3, code: "candidate_snapshot_too_large"},
		{name: "count budget does not silently truncate", total: 2001, requests: 20, code: "candidate_scan_limit_exceeded"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			_, err := f.svc.Correct(f.ctx, principal, a, profile.Correction{Topic: "woodwork", Polarity: "prefer"})
			must(t, err)
			sources := &probeCandidatePages{Sources: f.db, total: tt.total, padding: tt.padding}
			svc := rec.New(sources, f.db, rec.Options{Now: func() time.Time { return f.now }})
			_, err = svc.GenerateProbes(f.ctx, principal, a)
			if e, ok := sourceapi.AsAPIError(err); !ok || e.Status != http.StatusRequestEntityTooLarge || e.Code != tt.code {
				t.Errorf("GenerateProbes error = %v, want HTTP 413 %s", err, tt.code)
			}
			if sources.reads != tt.requests {
				t.Errorf("read %d source pages, want %d", sources.reads, tt.requests)
			}
			v, err := f.svc.Profile(f.ctx, principal, a)
			must(t, err)
			if len(v.Probes) != 0 {
				t.Errorf("partial scan persisted probes: %+v", v.Probes)
			}
		})
	}
}

func TestGenerateProbesAllowsClockAdvanceDuringAnUnchangedScan(t *testing.T) {
	f := newFixture(t)
	f.item(a, "anchor", "woodwork", 0, "")
	f.event(a, "watch", "demo:anchor", "watch.completed")
	// The event clock leads the first profile read by a millisecond.
	f.now = f.now.Add(-time.Millisecond)
	sources := &probeCandidatePages{Sources: f.db, total: 1, beforeRead: func() { f.now = f.now.Add(time.Millisecond) }}
	svc := rec.New(sources, f.db, rec.Options{Now: func() time.Time { return f.now }})
	v, err := svc.GenerateProbes(f.ctx, principal, a)
	must(t, err)
	if len(v.Probes) != 1 || v.Probes[0].Topic != "toolmaking" {
		t.Fatalf("generated = %+v, want the stored candidate's adjacency", v.Probes)
	}
}

type probeCandidatePages struct {
	rec.Sources
	total, padding, reads int
	beforeRead            func()
}

func (s *probeCandidatePages) ListCandidates(_ context.Context, _, source, _, after string, limit int) (sourceapi.CandidatePage, error) {
	s.reads++
	if s.beforeRead != nil {
		s.beforeRead()
	}
	var start int
	if after != "" {
		var err error
		start, err = strconv.Atoi(strings.TrimPrefix(after, source+":"))
		if err != nil {
			return sourceapi.CandidatePage{}, err
		}
	}
	end := min(start+limit, s.total)
	page := sourceapi.CandidatePage{Items: make([]sourceapi.Candidate, 0, end-start)}
	meta := json.RawMessage(`{"blob":"` + strings.Repeat("x", s.padding) + `"}`)
	for i := start + 1; i <= end; i++ {
		id := fmt.Sprintf("%04d", i)
		candidate := sourceapi.Candidate{
			CandidateID: source + ":" + id, PlatformItemID: id, Kind: "video", Visibility: "public",
			URL: "https://example.test/watch/" + id, Title: "Candidate " + id, Metadata: meta,
		}
		if i == 1 {
			candidate.Metadata = json.RawMessage(`{"topics":["woodwork","toolmaking"]}`)
		}
		page.Items = append(page.Items, candidate)
	}
	if end < s.total {
		page.NextCursor = page.Items[len(page.Items)-1].CandidateID
	}
	return page, nil
}
