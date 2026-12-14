package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	rec "github.com/CKopoer/BiliSail/backend/internal/recommendation"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

func TestKeywordPlansMigrateAndRemainTransactionalAndScoped(t *testing.T) {
	path := filepath.Join(t.TempDir(), "before-keywords.sqlite")
	db, err := sql.Open("sqlite", sqliteDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`PRAGMA application_id=1112298308;
CREATE TABLE schema_migrations(version INTEGER PRIMARY KEY,name TEXT NOT NULL,applied_at_ms INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	entries, err := migrations.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		version, err := migrationVersion(entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		if version > 10 {
			continue
		}
		script, err := migrations.ReadFile("migrations/" + entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec(string(script)); err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec("INSERT INTO schema_migrations VALUES(?,?,1)", version, entry.Name()); err != nil {
			t.Fatal(err)
		}
	}
	legacy := &Store{db: db}
	ctx := context.Background()
	if _, err = legacy.UpsertCapabilities(ctx, "owner", "demo", sourceapi.Capabilities{SourceVersion: "v10", CandidateTypes: []string{"video"}}, 1); err != nil {
		t.Fatal(err)
	}
	if _, err = legacy.UpsertAccount(ctx, "owner", "demo", "reader", "42", "", 1); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	scope := profile.Scope{Principal: "owner", Source: "demo", Account: "reader"}
	rollback := errors.New("rollback")
	err = store.LearningTx(ctx, func(tx rec.Tx) error {
		if err := tx.SaveKeywordPlan(ctx, scope, rec.KeywordPlanCache{ProfileKey: "test", Pending: []string{"摄影 教程"}}); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	err = store.LearningTx(ctx, func(tx rec.Tx) error {
		_, found, err := tx.LoadKeywordPlan(ctx, scope)
		if err != nil {
			return err
		}
		if found {
			return fmt.Errorf("rolled-back queue was persisted")
		}
		return tx.SaveKeywordPlan(ctx, scope, rec.KeywordPlanCache{ProfileKey: "test", Pending: []string{"摄影 教程"}})
	})
	if err != nil {
		t.Fatal(err)
	}
	err = store.LearningTx(ctx, func(tx rec.Tx) error {
		other := scope
		other.Principal = "other-owner"
		_, found, err := tx.LoadKeywordPlan(ctx, other)
		if found {
			return fmt.Errorf("keyword queue crossed principal scope")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
