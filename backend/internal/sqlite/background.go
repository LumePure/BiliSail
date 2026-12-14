package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	rec "github.com/CKopoer/BiliSail/backend/internal/recommendation"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

func (s *Store) ActivatePipeline(ctx context.Context, scope profile.Scope, now int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE recommendation_background SET active=0
WHERE principal_id=? AND source_id=? AND account_id<>? AND active=1`,
		scope.Principal, scope.Source, scope.Account); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO recommendation_background
(principal_id, source_id, account_id, activated_at_ms) VALUES (?,?,?,?)
ON CONFLICT (principal_id, source_id, account_id) DO UPDATE SET active=1`,
		scope.Principal, scope.Source, scope.Account, now); err != nil {
		return err
	}
	return tx.Commit()
}

func (t learningTx) EnqueueDiscoveryTask(ctx context.Context, scope profile.Scope, input sourceapi.TaskInput, now int64) error {
	_, _, err := enqueueTaskTx(ctx, t.tx, scope.Principal, scope.Source, scope.Account, input, now)
	return err
}

func (s *Store) PipelineScopes(ctx context.Context, principal string) ([]profile.Scope, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT source_id,account_id
FROM recommendation_background WHERE principal_id=? AND active=1 ORDER BY source_id,account_id`, principal)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var scopes []profile.Scope
	for rows.Next() {
		scope := profile.Scope{Principal: principal}
		if err := rows.Scan(&scope.Source, &scope.Account); err != nil {
			return nil, err
		}
		scopes = append(scopes, scope)
	}
	return scopes, rows.Err()
}

func (s *Store) PipelineStatus(ctx context.Context, scope profile.Scope) (rec.PipelineStatus, error) {
	var raw []byte
	status := rec.PipelineStatus{State: "idle", Target: rec.PoolTarget}
	err := s.db.QueryRowContext(ctx, `SELECT status_json FROM recommendation_background
WHERE principal_id=? AND source_id=? AND account_id=?`,
		scope.Principal, scope.Source, scope.Account).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return status, nil
	}
	if err != nil {
		return status, err
	}
	return status, json.Unmarshal(raw, &status)
}

func (s *Store) SavePipelineStatus(ctx context.Context, scope profile.Scope, status rec.PipelineStatus) error {
	raw, err := json.Marshal(status)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE recommendation_background SET status_json=?
WHERE principal_id=? AND source_id=? AND account_id=?`,
		string(raw), scope.Principal, scope.Source, scope.Account)
	return err
}

func (s *Store) DiscoveryTasks(ctx context.Context, scope profile.Scope, now int64) ([]sourceapi.Task, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := expireLeases(ctx, tx, scope.Principal, scope.Source, scope.Account, now); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT task_id FROM tasks
WHERE principal_id=? AND source_id=? AND account_id=? AND task_type='search'
AND status IN ('queued','leased') AND json_extract(payload_json,'$.pipeline')=1
ORDER BY created_at_ms,task_id`, scope.Principal, scope.Source, scope.Account)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rowErr := rows.Err()
	rows.Close()
	if rowErr != nil {
		return nil, rowErr
	}
	items := make([]sourceapi.Task, 0, len(ids))
	for _, id := range ids {
		task, err := scanTask(ctx, tx, scope.Principal, scope.Source, scope.Account, id)
		if err != nil {
			return nil, err
		}
		items = append(items, task)
	}
	return items, tx.Commit()
}
