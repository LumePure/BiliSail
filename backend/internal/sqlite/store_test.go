package sqlite

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestOpenPreservesAnUnrelatedSQLiteDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "existing.sqlite")
	db, err := sql.Open("sqlite", sqliteDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE TABLE legacy_data (value TEXT); INSERT INTO legacy_data VALUES ('keep')"); err != nil {
		t.Fatal(err)
	}
	store, err := Open(path)
	if err == nil {
		store.Close()
		t.Fatal("service adopted a database with an unrelated schema")
	}
	var value string
	if err := db.QueryRow("SELECT value FROM legacy_data").Scan(&value); err != nil || value != "keep" {
		t.Fatalf("existing row changed: %q, %v", value, err)
	}
	var applicationID, migrations int
	if err := db.QueryRow("PRAGMA application_id").Scan(&applicationID); err != nil || applicationID != 0 {
		t.Fatalf("existing database was stamped: %d, %v", applicationID, err)
	}
	if err := db.QueryRow("SELECT count(*) FROM sqlite_schema WHERE name = 'schema_migrations'").Scan(&migrations); err != nil || migrations != 0 {
		t.Fatalf("service migration ran against unrelated database: %d, %v", migrations, err)
	}
}
