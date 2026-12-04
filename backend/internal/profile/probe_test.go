package profile

import "testing"

func TestProbeActiveWindowByKind(t *testing.T) {
	const now = 10 * DayMs
	for _, tt := range []struct {
		kind string
		ttl  int64
	}{
		{kind: "interest", ttl: 14 * DayMs},
		{kind: "avoidance", ttl: 3 * DayMs},
	} {
		t.Run(tt.kind, func(t *testing.T) {
			p := NewProbe("probe", "craft", tt.kind, now)
			if got := p.UntilMs - now; got != tt.ttl {
				t.Errorf("initial active window = %d ms, want %d", got, tt.ttl)
			}
			deferred, err := p.Act("defer", now)
			if err != nil {
				t.Fatal(err)
			}
			if resumed := deferred.At(deferred.UntilMs); resumed.Status != "active" || resumed.UntilMs != deferred.UntilMs+tt.ttl {
				t.Errorf("resumed probe = %+v, want active for %d ms", resumed, tt.ttl)
			}
			restored, err := deferred.Act("restore", now+DayMs)
			if err != nil || restored.Status != "active" || restored.UntilMs != now+DayMs+tt.ttl {
				t.Errorf("restored probe = %+v, %v; want active for %d ms", restored, err, tt.ttl)
			}
		})
	}
}

func TestResumedInterestProbeObservesEvidenceLateInActiveWindow(t *testing.T) {
	const now = 10 * DayMs
	p, err := NewProbe("probe", "craft", "interest", now).Act("defer", now)
	if err != nil {
		t.Fatal(err)
	}
	p = p.At(p.UntilMs)
	at := p.ObservationStartMs + 13*DayMs
	facts := []Evidence{
		{ID: "one", CandidateID: "video1", LedgerID: 1, Topics: []string{"craft"}, Kind: "like", AtMs: at},
		{ID: "two", CandidateID: "video2", LedgerID: 2, Topics: []string{"craft"}, Kind: "like", AtMs: at},
		{ID: "three", CandidateID: "video3", LedgerID: 3, Topics: []string{"craft"}, Kind: "like", AtMs: at},
	}
	if observed := p.Observe(facts, at); observed.Status != "promoted" || len(observed.EvidenceIDs) != 3 {
		t.Fatalf("evidence on day 13 of the resumed interest window did not promote: %+v", observed)
	}
}

func TestProbeDefersStayCumulativeAcrossRestore(t *testing.T) {
	const now = 10 * DayMs
	for _, kind := range []string{"interest", "avoidance"} {
		t.Run(kind, func(t *testing.T) {
			p := NewProbe("probe", "craft", kind, now)
			act := func(action string, at int64) {
				t.Helper()
				next, err := p.Act(action, at)
				if err != nil {
					t.Fatalf("%s at %d: %v", action, at, err)
				}
				p = next
			}
			act("defer", now)
			if p.Status != "deferred" || p.Defers != 1 || p.UntilMs != now+7*DayMs {
				t.Fatalf("first defer = %+v", p)
			}
			act("restore", now+DayMs)
			if p.Status != "active" || p.Defers != 1 {
				t.Errorf("restore did not preserve the first defer: %+v", p)
			}
			act("defer", now+DayMs)
			if p.Status != "deferred" || p.Defers != 2 || p.UntilMs != now+15*DayMs {
				t.Errorf("second defer = %+v", p)
			}
			thirdAt := p.UntilMs
			act("defer", thirdAt)
			if p.Status != "expired" || p.Defers != 3 || p.UntilMs != thirdAt+30*DayMs {
				t.Errorf("third defer did not start 30 days of cooldown: %+v", p)
			}
			act("restore", thirdAt+DayMs)
			if p.Status != "active" || p.Defers != 3 {
				t.Errorf("restore during cooldown did not preserve three defers: %+v", p)
			}
			fourthAt := thirdAt + 2*DayMs
			act("defer", fourthAt)
			if p.Status != "expired" || p.Defers != 4 || p.UntilMs != fourthAt+30*DayMs ||
				!p.BlocksNew(fourthAt+30*DayMs-1) || p.BlocksNew(fourthAt+30*DayMs) {
				t.Errorf("defer after restoring a spent probe did not start 30 days of cooldown: %+v", p)
			}
		})
	}
}
