package sqlite

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	rec "github.com/CKopoer/BiliSail/backend/internal/recommendation"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

func TestLearningMigrationUpgradesV1AndKeepsSourceRecords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v1.sqlite")
	db, err := sql.Open("sqlite", sqliteDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	script, err := migrations.ReadFile("migrations/001_source_runtime.sql")
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`PRAGMA application_id=1112298308;
 CREATE TABLE schema_migrations(version INTEGER PRIMARY KEY,name TEXT NOT NULL,applied_at_ms INTEGER NOT NULL);
 INSERT INTO schema_migrations VALUES(1,'001_source_runtime.sql',1);` + string(script))
	if err != nil {
		t.Fatal(err)
	}
	v1 := &Store{db: db}
	ctx := context.Background()
	_, err = v1.UpsertCapabilities(ctx, "owner", "demo", sourceapi.Capabilities{SourceVersion: "v1", CandidateTypes: []string{"video"}}, 1)
	if err != nil {
		t.Fatal(err)
	}
	_, err = v1.UpsertAccount(ctx, "owner", "demo", "reader", "9007199254740993", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := v1.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var version int
	if err := store.db.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&version); err != nil || version != 13 {
		t.Fatalf("version=%d err=%v", version, err)
	}
	acct, err := store.GetAccount(ctx, "owner", "demo", "reader")
	if err != nil || acct.PlatformAccountID != "9007199254740993" {
		t.Fatalf("account=%+v err=%v", acct, err)
	}
	err = store.LearningTx(ctx, func(tx rec.Tx) error {
		return tx.SaveProfile(ctx, profile.Scope{Principal: "owner", Source: "demo", Account: "reader"}, profile.State{}, 0)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRecommendationLibraryMigrationPreservesPreviouslyRatedClick(t *testing.T) {
	path := filepath.Join(t.TempDir(), "before-library.sqlite")
	db, err := sql.Open("sqlite", sqliteDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`
PRAGMA application_id=1112298308;
CREATE TABLE schema_migrations(version INTEGER PRIMARY KEY,name TEXT NOT NULL,applied_at_ms INTEGER NOT NULL);`)
	if err != nil {
		t.Fatal(err)
	}
	for i, name := range []string{
		"001_source_runtime.sql", "002_recommendation_learning.sql",
		"003_source_evidence_replay.sql", "004_bilibili_session_epoch.sql",
	} {
		script, err := migrations.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(string(script)); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("INSERT INTO schema_migrations VALUES (?,?,1)", i+1, name); err != nil {
			t.Fatal(err)
		}
	}
	_, err = db.Exec(`
INSERT INTO sources(source_id,owner_principal_id,source_version,candidate_types_json,event_types_json,task_types_json,operations_json,updated_at_ms)
VALUES('demo','owner','v1','["video"]','[]','[]','[]',1);
INSERT INTO accounts(principal_id,source_id,account_id,platform_account_id,display_name,created_at_ms,updated_at_ms)
VALUES('owner','demo','reader','42','',1,1);
INSERT INTO recommendation_runs(id,principal_id,source_id,account_id,run_json,created_at_ms)
VALUES('run','owner','demo','reader','{}',1000);
INSERT INTO recommendation_entries(run_id,rank,candidate_source_id,candidate_account_id,candidate_id,entry_json,feedback)
VALUES('run',1,'demo','reader','demo:video','{}','like');
INSERT INTO learning_evidence(principal_id,source_id,account_id,evidence_id,candidate_id,kind,topics_json,occurred_at_ms,retracted_at_ms)
VALUES('owner','demo','reader','rec/feedback/run/1/click','demo:video','click','[]',1200,1300),
      ('owner','demo','reader','rec/feedback/run/1/like','demo:video','like','[]',1300,0);`)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	var opened, feedback int64
	var kind string
	err = upgraded.db.QueryRow(`
SELECT opened_at_ms,feedback_at_ms,feedback FROM recommendation_entries WHERE run_id='run' AND rank=1`).Scan(&opened, &feedback, &kind)
	if err != nil || opened != 1200 || feedback != 1300 || kind != "like" {
		t.Fatalf("opened=%d feedback=%d kind=%q err=%v", opened, feedback, kind, err)
	}
}
