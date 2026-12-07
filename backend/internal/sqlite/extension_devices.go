package sqlite

import (
	"context"
	"fmt"

	"github.com/CKopoer/BiliSail/backend/platform/bilibili"
)

// BindBilibiliExtensionDevice keeps the browser's epoch attached to the
// approved device, so a replacement can legitimately start a fresh epoch.
func (s *Store) BindBilibiliExtensionDevice(ctx context.Context, principalID, accountID, fingerprint string, nowMs int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	change, err := tx.ExecContext(ctx, `
		INSERT INTO bilibili_extension_devices (principal_id, source_id, account_id, device_fingerprint)
		VALUES (?, ?, ?, ?)
		ON CONFLICT (principal_id, source_id, account_id) DO UPDATE
		SET device_fingerprint = excluded.device_fingerprint
		WHERE device_fingerprint != excluded.device_fingerprint
	`, principalID, bilibili.SourceID, accountID, fingerprint)
	if err != nil {
		return err
	}
	count, err := change.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		return tx.Commit()
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM bilibili_browser_sessions
		WHERE principal_id = ? AND source_id = ? AND account_id = ?
	`, principalID, bilibili.SourceID, accountID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE tasks
		SET lease_expires_at_ms = min(lease_expires_at_ms, ?)
		WHERE principal_id = ? AND source_id = ? AND account_id = ? AND status = 'leased'
			AND EXISTS (SELECT 1 FROM task_attempts a
				WHERE a.task_id = tasks.task_id AND a.attempt = tasks.attempts
					AND a.transport = 'extension' AND a.outcome = 'leased')
	`, nowMs, principalID, bilibili.SourceID, accountID); err != nil {
		return err
	}
	if err := expireLeases(ctx, tx, principalID, bilibili.SourceID, accountID, nowMs); err != nil {
		return fmt.Errorf("expire replaced browser's task leases: %w", err)
	}
	return tx.Commit()
}
