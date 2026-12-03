package sqlite

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/CKopoer/BiliSail/backend/sourceapi"
	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrations embed.FS

type Store struct {
	db *sql.DB
}

func Open(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("database path is required")
	}
	if path == ":memory:" {
		return nil, fmt.Errorf("a persistent database path is required")
	}
	absolutePath, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve database path: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(absolutePath), 0o700); err != nil {
		return nil, fmt.Errorf("create database directory: %w", err)
	}
	file, err := os.OpenFile(absolutePath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create database file: %w", err)
	}
	if err := file.Close(); err != nil {
		return nil, fmt.Errorf("close database file: %w", err)
	}
	db, err := sql.Open("sqlite", sqliteDSN(absolutePath))
	if err != nil {
		return nil, fmt.Errorf("open SQLite database: %w", err)
	}
	db.SetMaxOpenConns(8)
	db.SetMaxIdleConns(8)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("connect to SQLite database: %w", err)
	}
	if err := applyMigrations(ctx, db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate SQLite database: %w", err)
	}
	if _, err := db.ExecContext(ctx, "PRAGMA journal_mode=WAL"); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("enable SQLite WAL: %w", err)
	}
	return &Store{db: db}, nil
}

func sqliteDSN(absolutePath string) string {
	uriPath := filepath.ToSlash(absolutePath)
	if runtime.GOOS == "windows" && len(uriPath) >= 2 && uriPath[1] == ':' {
		uriPath = "/" + uriPath
	}
	fileURL := (&url.URL{Scheme: "file", Path: uriPath}).String()
	query := url.Values{}
	query.Set("_busy_timeout", "5000")
	query.Set("_foreign_keys", "1")
	query.Set("_txlock", "immediate")
	return fileURL + "?" + query.Encode()
}

func applyMigrations(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	const applicationID = 0x424C5344 // BLSD
	var currentID int
	if err := tx.QueryRowContext(ctx, "PRAGMA application_id").Scan(&currentID); err != nil {
		return err
	}
	switch currentID {
	case applicationID:
	case 0:
		var objects int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE name NOT LIKE 'sqlite_%'").Scan(&objects); err != nil {
			return err
		}
		if objects != 0 {
			return fmt.Errorf("database contains a different application's schema")
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA application_id=%d", applicationID)); err != nil {
			return err
		}
	default:
		return fmt.Errorf("database belongs to a different application")
	}
	if _, err := tx.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version INTEGER PRIMARY KEY,
			name TEXT NOT NULL,
			applied_at_ms INTEGER NOT NULL
		)`); err != nil {
		return err
	}
	entries, err := fs.ReadDir(migrations, "migrations")
	if err != nil {
		return err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	var currentVersion int
	if err := tx.QueryRowContext(ctx, "SELECT coalesce(max(version), 0) FROM schema_migrations").Scan(&currentVersion); err != nil {
		return err
	}
	if currentVersion > len(entries) {
		return fmt.Errorf("database schema is newer than this service")
	}
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".sql" {
			continue
		}
		version, err := migrationVersion(entry.Name())
		if err != nil {
			return err
		}
		if version <= currentVersion {
			continue
		}
		script, err := migrations.ReadFile(filepath.ToSlash(filepath.Join("migrations", entry.Name())))
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, string(script)); err != nil {
			return fmt.Errorf("migration %s: %w", entry.Name(), err)
		}
		_, err = tx.ExecContext(ctx,
			`INSERT INTO schema_migrations (version, name, applied_at_ms) VALUES (?, ?, ?)`,
			version, entry.Name(), time.Now().UTC().UnixMilli())
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func migrationVersion(name string) (int, error) {
	prefix, _, ok := strings.Cut(name, "_")
	if !ok {
		return 0, fmt.Errorf("invalid migration name %q", name)
	}
	version, err := strconv.Atoi(prefix)
	if err != nil || version < 1 {
		return 0, fmt.Errorf("invalid migration version in %q", name)
	}
	return version, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) Ping(ctx context.Context) error {
	var ready int
	return s.db.QueryRowContext(ctx, "SELECT version FROM schema_migrations ORDER BY version DESC LIMIT 1").Scan(&ready)
}

func (s *Store) GetAccount(ctx context.Context, principalID, sourceID, accountID string) (sourceapi.Account, error) {
	return readAccount(ctx, s.db, principalID, sourceID, accountID)
}

func readAccount(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, principalID, sourceID, accountID string) (sourceapi.Account, error) {
	var account sourceapi.Account
	err := q.QueryRowContext(ctx, `
		SELECT source_id, account_id, platform_account_id, display_name, created_at_ms, updated_at_ms
		FROM accounts
		WHERE principal_id = ? AND source_id = ? AND account_id = ?`,
		principalID, sourceID, accountID).Scan(
		&account.SourceID, &account.AccountID, &account.PlatformAccountID, &account.DisplayName,
		&account.CreatedAtMs, &account.UpdatedAtMs,
	)
	if err == sql.ErrNoRows {
		return sourceapi.Account{}, sourceapi.Error(403, "account_scope_denied", "account is not owned by this principal")
	}
	if err != nil {
		return sourceapi.Account{}, err
	}
	return account, nil
}

func readSource(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, principalID, sourceID string) (sourceapi.Source, error) {
	var source sourceapi.Source
	var candidateTypes, eventTypes, taskTypes, operations string
	err := q.QueryRowContext(ctx, `
		SELECT source_id, source_version, candidate_types_json, event_types_json,
			task_types_json, operations_json, updated_at_ms
		FROM sources WHERE source_id = ?`, sourceID).Scan(
		&source.SourceID, &source.Capabilities.SourceVersion, &candidateTypes,
		&eventTypes, &taskTypes, &operations, &source.UpdatedAtMs,
	)
	if err == sql.ErrNoRows {
		return sourceapi.Source{}, sourceapi.Error(404, "source_not_found", "source is not registered")
	}
	if err != nil {
		return sourceapi.Source{}, err
	}
	if principalID == "" {
		return sourceapi.Source{}, sourceapi.Error(403, "source_scope_denied", "source is not available to this principal")
	}
	if err := jsonUnmarshalLists(candidateTypes, eventTypes, taskTypes, operations,
		&source.Capabilities.CandidateTypes, &source.Capabilities.EventTypes,
		&source.Capabilities.TaskTypes, &source.Capabilities.Operations); err != nil {
		return sourceapi.Source{}, fmt.Errorf("decode source capabilities: %w", err)
	}
	return source, nil
}
