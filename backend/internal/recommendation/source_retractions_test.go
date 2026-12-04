package recommendation_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	rec "github.com/CKopoer/BiliSail/backend/internal/recommendation"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

var bili = profile.Scope{Principal: "owner", Source: "bilibili", Account: "reader"}

func (f *fixture) biliSource() sourceapi.Principal {
	f.t.Helper()
	_, err := f.db.UpsertCapabilities(f.ctx, "owner", bili.Source, sourceapi.Capabilities{
		SourceVersion: "test", CandidateTypes: []string{"video"}, EventTypes: []string{"interaction", "feedback", "like"},
	}, f.now.UnixMilli())
	must(f.t, err)
	_, err = f.db.UpsertAccount(f.ctx, bili.Principal, bili.Source, bili.Account, "fixture-2", "", f.now.UnixMilli())
	must(f.t, err)
	p := principal
	p.AllowedSources = []string{"bilibili"}
	return p
}

func (f *fixture) sourceEvent(s profile.Scope, id, candidate, kind string, at time.Time, metadata string) {
	f.t.Helper()
	_, err := f.db.IngestEvents(f.ctx, s.Principal, s.Source, s.Account, sourceapi.EventBatch{
		IdempotencyKey: id, Items: []sourceapi.EventInput{{PlatformEventID: id, CandidateID: candidate,
			EventType: kind, OccurredAtMs: at.UnixMilli(), Metadata: json.RawMessage(metadata)}},
	}, f.now.UnixMilli())
	must(f.t, err)
}

func TestBilibiliURLRetractionOnlyCancelsTheEarlierSiteAction(t *testing.T) {
	f := newFixture(t)
	p := f.biliSource()
	const item, other = "BV1AbCdEfGhJ", "BV2AbCdEfGhJ"
	f.item(bili, item, "craft", 0, "")
	f.item(bili, other, "music", 0, "")
	run, err := f.svc.Start(f.ctx, p, bili, rec.StartInput{})
	must(t, err)
	must(t, f.svc.Feedback(f.ctx, p, bili, run.ID, 1, "like"))
	f.sourceEvent(bili, "site-before", "", "interaction", f.now, `{"action":"like","url":"https://www.bilibili.com/video/BV1AbCdEfGhJ"}`)
	f.sourceEvent(bili, "other-site", "bilibili:"+other, "like", f.now, `{}`)
	f.sourceEvent(bili, "rec-source", "", "feedback", f.now, `{"feedback_type":"like","event_namespace":"recommendation","recommendation_id":42,"bvid":"BV1AbCdEfGhJ"}`)
	f.sourceEvent(bili, "legacy-rec", "bilibili:"+item, "feedback", f.now, `{"feedback_type":"like"}`)
	f.sourceEvent(bili, "wrapped-rec", "bilibili:"+item, "interaction", f.now, `{"action":"feedback","feedbackType":"like"}`)
	f.sourceEvent(bili, "site-undo", "", "interaction", f.now, `{"action":"feedback","feedbackType":"retraction","retractedAction":"like","url":"https://www.bilibili.com/video/BV1AbCdEfGhJ/?spm_id_from=secret#page"}`)
	f.sourceEvent(bili, "site-after", "bilibili:"+item, "like", f.now, `{}`)
	f.sourceEvent(bili, "actual-later", "bilibili:"+item, "like", f.now.Add(time.Second), `{}`)
	// The exact arrival sequence is unsuitable here: the event occurred after
	// the retraction even though its supplied time is clamped for scoring.
	f.sourceEvent(bili, "site-undo-duplicate", "", "feedback", f.now, `{"feedback_type":"retraction","retracted_action":"like","url":"https://m.bilibili.com/video/BV1AbCdEfGhJ"}`)
	items, err := f.svc.Evidence(f.ctx, p, bili, 0, 20)
	must(t, err)
	byID := map[string]profile.Evidence{}
	for _, e := range items {
		byID[e.ID] = e
		if strings.Contains(e.CandidateID, "http") || strings.Contains(strings.Join(e.Topics, " "), "secret") {
			t.Fatalf("raw event URL leaked into learning evidence: %+v", e)
		}
	}
	if resolved := byID["bilibili:site-undo"].CandidateID; resolved != "bilibili:"+item {
		t.Fatalf("URL-only undo resolved to %q", resolved)
	}
	for _, id := range []string{"site-before", "site-after"} {
		if e := byID["bilibili:"+id]; e.CandidateID != "bilibili:"+item || e.RetractedAtMs == 0 {
			t.Fatalf("prior %s was not retracted: %+v", id, items)
		}
	}
	for _, id := range []string{"other-site", "rec-source", "legacy-rec", "wrapped-rec", "actual-later"} {
		if e := byID["bilibili:"+id]; e.CandidateID == "" || e.RetractedAtMs != 0 {
			t.Fatalf("unrelated or later %s was not kept: %+v", id, e)
		}
	}
	// Remove the second undo. The first only applies to earlier source sequence numbers at the same instant.
	must(t, f.svc.RetractEvent(f.ctx, p, bili, byID["bilibili:site-undo-duplicate"].Sequence))
	items, err = f.svc.Evidence(f.ctx, p, bili, 0, 20)
	must(t, err)
	for _, e := range items {
		if e.ID == "bilibili:site-after" && e.RetractedAtMs != 0 {
			t.Fatalf("same-millisecond subsequent like was canceled by the first undo: %+v", e)
		}
	}
	must(t, f.svc.RetractEvent(f.ctx, p, bili, byID["bilibili:site-undo"].Sequence))
	items, err = f.svc.Evidence(f.ctx, p, bili, 0, 20)
	must(t, err)
	for _, e := range items {
		if (e.ID == "bilibili:site-before" || e.Sequence == 0) && e.RetractedAtMs != 0 {
			t.Fatalf("undoing a site undo did not restore only the source like: %+v", e)
		}
	}
}

func TestBilibiliURLRetractionRequiresAnUnambiguousRegisteredIdentity(t *testing.T) {
	f := newFixture(t)
	p := f.biliSource()
	const item = "BV1AbCdEfGhJ"
	f.item(bili, item, "craft", 0, "")
	f.sourceEvent(bili, "site", "bilibili:"+item, "like", f.now, `{}`)
	for _, input := range []struct{ id, candidate, fields string }{
		{"spoof", "", `"url":"https://malicious.example/?u=bilibili.com/video/BV1AbCdEfGhJ"`},
		{"userinfo", "", `"url":"https://www.bilibili.com@malicious.example/video/BV1AbCdEfGhJ"`},
		{"unregistered", "", `"url":"https://www.bilibili.com/video/BV2AbCdEfGhJ"`},
		{"mismatch", "", `"url":"https://www.bilibili.com/video/BV2AbCdEfGhJ","platformItemId":"BV1AbCdEfGhJ"`},
		{"explicit-mismatch", "bilibili:" + item, `"url":"https://www.bilibili.com/video/BV2AbCdEfGhJ"`},
	} {
		f.sourceEvent(bili, input.id, input.candidate, "feedback", f.now, `{"feedback_type":"retraction","retracted_action":"like",`+input.fields+`}`)
	}
	items, err := f.svc.Evidence(f.ctx, p, bili, 0, 20)
	must(t, err)
	for _, e := range items {
		if e.ID == "bilibili:site" && e.RetractedAtMs != 0 || e.ID != "bilibili:site" && e.CandidateID != "" {
			t.Fatalf("unsafe URL/identity matched a candidate: %+v", e)
		}
	}
}
