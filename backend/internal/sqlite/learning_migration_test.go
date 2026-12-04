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
	if err := store.db.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&version); err != nil || version != 2 {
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
