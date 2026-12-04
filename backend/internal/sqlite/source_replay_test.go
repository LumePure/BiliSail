package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	rec "github.com/CKopoer/BiliSail/backend/internal/recommendation"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

const replayTestAt = int64(1796342400000)

var replayScope = profile.Scope{Principal: "owner", Source: "demo", Account: "reader"}
var replayPrincipal = sourceapi.Principal{ID: "owner", AllowedSources: []string{"demo"}, RecommendationProfile: true}

func existingV2(t *testing.T, count int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "v2.sqlite")
	db, err := sql.Open("sqlite", sqliteDSN(path))
	replayOK(t, err)
	defer db.Close()
	_, err = db.Exec(`PRAGMA application_id=1112298308;
 CREATE TABLE schema_migrations(version INTEGER PRIMARY KEY,name TEXT NOT NULL,applied_at_ms INTEGER NOT NULL);`)
	replayOK(t, err)
	for i, migration := range []string{"001_source_runtime.sql", "002_recommendation_learning.sql"} {
		script, err := migrations.ReadFile("migrations/" + migration)
		replayOK(t, err)
		_, err = db.Exec(string(script))
		replayOK(t, err)
		_, err = db.Exec(`INSERT INTO schema_migrations VALUES(?,?,1)`, i+1, migration)
		replayOK(t, err)
	}
	ctx := context.Background()
	v2 := &Store{db: db}
	_, err = v2.UpsertCapabilities(ctx, "owner", "demo", sourceapi.Capabilities{SourceVersion: "v2", CandidateTypes: []string{"video"}}, 1)
	replayOK(t, err)
	_, err = v2.UpsertAccount(ctx, "owner", "demo", "reader", "42", "", 1)
	replayOK(t, err)
	tx, err := db.Begin()
	replayOK(t, err)
	defer tx.Rollback()
	for i := 1; i <= count; i++ {
		kind, meta := "unknown", `{}`
		if i == 1 || i == count {
			kind, meta = "feedback", `{"feedback_type":"like","topic":"craft"}`
		}
		if i == 2 {
			kind, meta = "like", `{"topic":"craft"}`
		}
		id := fmt.Sprint(i)
		_, err = tx.Exec(`INSERT INTO source_events(principal_id,source_id,account_id,platform_event_id,event_id,event_type,occurred_at_ms,metadata_json,received_at_ms)
 VALUES('owner','demo','reader',?,?,?,?,?,?)`, id, "demo:"+id, kind, replayTestAt, meta, replayTestAt)
		replayOK(t, err)
	}
	_, err = tx.Exec(`INSERT INTO learning_profiles VALUES('owner','demo','reader',?,
 '{"Corrections":{"craft":"avoid"},"Manual":{"preferences":{"exploration":0}}}')`, count)
	replayOK(t, err)
	_, err = tx.Exec(`INSERT INTO learning_evidence(principal_id,source_id,account_id,evidence_id,source_sequence,candidate_id,kind,topics_json,occurred_at_ms,retracted_at_ms)
 VALUES('owner','demo','reader','demo:2',2,'','like','["craft"]',?,?),
 ('owner','demo','reader','rec/feedback/previous/1/fact',NULL,'demo:1','like','["craft"]',?,0)`, replayTestAt, replayTestAt, replayTestAt)
	replayOK(t, err)
	replayOK(t, tx.Commit())
	return path
}

func replayOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestV2LearningReplayRepairsSkippedFactsAndKeepsCurrentOverlay(t *testing.T) {
	path := existingV2(t, 1001)
	ctx := context.Background()
	open := func() (*Store, *rec.Service) {
		s, err := Open(path)
		replayOK(t, err)
		t.Cleanup(func() { _ = s.Close() })
		return s, rec.New(s, s, rec.Options{Now: func() time.Time { return time.UnixMilli(replayTestAt) }})
	}
	store, svc := open()
	_, err := svc.Rebuild(ctx, replayPrincipal, replayScope, false)
	if apiErr, ok := sourceapi.AsAPIError(err); !ok || apiErr.Code != "source_replay_pending" {
		t.Fatalf("large legacy replay must explicitly request continuation, got %v", err)
	}
	replayOK(t, store.LearningTx(ctx, func(tx rec.Tx) error {
		_, cursor, err := tx.LoadProfile(ctx, replayScope)
		if err != nil || cursor != 1001 {
			t.Fatalf("forward cursor changed during historical replay: %d, %v", cursor, err)
		}
		items, err := tx.Evidence(ctx, replayScope, 0, 10)
		if err != nil || len(items) != 3 || items[2].ID != "demo:1" {
			t.Fatalf("only the first historical fact should be committed: %+v, %v", items, err)
		}
		return nil
	}))
	replayOK(t, store.Close())

	store, svc = open()
	for range 2 {
		view, err := svc.Rebuild(ctx, replayPrincipal, replayScope, false)
		replayOK(t, err)
		if view.SourceCursor != 1001 || view.Preferences.Exploration != 0 || len(view.Interests) != 1 ||
			!view.Interests[0].Manual || view.Interests[0].Polarity != "avoid" || view.Interests[0].Count != 3 {
			t.Fatalf("replay changed current overlay or lost behavioral facts: %+v", view)
		}
		items, err := svc.Evidence(ctx, replayPrincipal, replayScope, 0, 10)
		replayOK(t, err)
		if len(items) != 4 || items[0].LedgerID != 1 || items[0].ID != "demo:2" || items[0].RetractedAtMs != replayTestAt ||
			items[1].LedgerID != 2 || items[1].Sequence != 0 || items[1].RetractedAtMs != 0 ||
			items[2].ID != "demo:1" || items[3].ID != "demo:1001" {
			t.Fatalf("replay did not preserve the existing ledger/current feedback or inserted duplicates: %+v", items)
		}
	}
}

func TestV2LearningReplayRollsBackFactsWhenCheckpointCannotCommit(t *testing.T) {
	ctx := context.Background()
	store, err := Open(existingV2(t, 3))
	replayOK(t, err)
	defer store.Close()
	_, err = store.db.Exec(`CREATE TRIGGER fail_replay_checkpoint BEFORE UPDATE OF replay_cursor ON learning_profiles
 BEGIN SELECT RAISE(ABORT, 'checkpoint failed'); END;`)
	replayOK(t, err)
	svc := rec.New(store, store, rec.Options{})
	if _, err := svc.Rebuild(ctx, replayPrincipal, replayScope, false); err == nil {
		t.Fatal("replay accepted a failed checkpoint")
	}
	var facts int
	err = store.db.QueryRow(`SELECT count(*) FROM learning_evidence`).Scan(&facts)
	replayOK(t, err)
	if facts != 2 {
		t.Fatalf("failed checkpoint left %d evidence rows, want original 2", facts)
	}
	_, err = store.db.Exec(`DROP TRIGGER fail_replay_checkpoint`)
	replayOK(t, err)
	_, err = svc.Rebuild(ctx, replayPrincipal, replayScope, false)
	replayOK(t, err)
	err = store.db.QueryRow(`SELECT count(*) FROM learning_evidence`).Scan(&facts)
	replayOK(t, err)
	if facts != 4 {
		t.Fatalf("retry kept %d evidence rows, want original 2 and replayed 2", facts)
	}
}
