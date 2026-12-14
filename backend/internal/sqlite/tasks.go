package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/CKopoer/BiliSail/backend/platform/bilibili"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

const (
	defaultMaxAttempts = 3
	minLeaseDurationMs = 1000
	maxLeaseDurationMs = 300000
)

func (s *Store) EnqueueTask(ctx context.Context, principalID, sourceID, accountID string, input sourceapi.TaskInput, nowMs int64) (sourceapi.Task, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return sourceapi.Task{}, false, err
	}
	defer tx.Rollback()
	task, replayed, err := enqueueTaskTx(ctx, tx, principalID, sourceID, accountID, input, nowMs)
	if err != nil {
		return sourceapi.Task{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return sourceapi.Task{}, false, err
	}
	return task, replayed, nil
}

func enqueueTaskTx(ctx context.Context, tx *sql.Tx, principalID, sourceID, accountID string, input sourceapi.TaskInput, nowMs int64) (sourceapi.Task, bool, error) {
	payload, err := sourceapi.NormalizeJSONObject(input.Payload)
	if err != nil {
		return sourceapi.Task{}, false, sourceapi.Error(http.StatusBadRequest, "invalid_payload", "task payload must be a JSON object without credential fields")
	}
	input.Payload = payload
	if input.MaxAttempts == 0 {
		input.MaxAttempts = defaultMaxAttempts
	}
	if input.MaxAttempts < 1 || input.MaxAttempts > 10 {
		return sourceapi.Task{}, false, sourceapi.Error(http.StatusBadRequest, "invalid_max_attempts", "maxAttempts must be between 1 and 10")
	}
	requestHash, err := fingerprint(input)
	if err != nil {
		return sourceapi.Task{}, false, err
	}
	if _, err := readAccount(ctx, tx, principalID, sourceID, accountID); err != nil {
		return sourceapi.Task{}, false, err
	}

	var taskID, savedHash string
	err = tx.QueryRowContext(ctx, `
		SELECT task_id, request_hash FROM tasks
		WHERE principal_id = ? AND source_id = ? AND account_id = ? AND idempotency_key = ?`,
		principalID, sourceID, accountID, input.IdempotencyKey).Scan(&taskID, &savedHash)
	if err == nil {
		if savedHash != requestHash {
			return sourceapi.Task{}, false, sourceapi.Error(http.StatusConflict, "idempotency_conflict", "idempotencyKey was already used with a different request")
		}
		task, err := scanTask(ctx, tx, principalID, sourceID, accountID, taskID)
		if err != nil {
			return sourceapi.Task{}, false, err
		}
		return task, true, nil
	}
	if err != sql.ErrNoRows {
		return sourceapi.Task{}, false, err
	}
	if err := checkCapability(ctx, tx, sourceID, "task_types_json", []string{input.TaskType}, func(value string) string { return value }); err != nil {
		return sourceapi.Task{}, false, err
	}
	taskID, err = newID()
	if err != nil {
		return sourceapi.Task{}, false, err
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO tasks (
			task_id, principal_id, source_id, account_id, idempotency_key, request_hash,
			task_type, payload_json, status, attempts, max_attempts, available_at_ms,
			created_at_ms, updated_at_ms
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'queued', 0, ?, ?, ?, ?)`,
		taskID, principalID, sourceID, accountID, input.IdempotencyKey, requestHash,
		input.TaskType, string(input.Payload), input.MaxAttempts, nowMs, nowMs, nowMs)
	if err != nil {
		return sourceapi.Task{}, false, err
	}
	task := sourceapi.Task{
		TaskID: taskID, SourceID: sourceID, AccountID: accountID, TaskType: input.TaskType,
		Payload: input.Payload, Status: sourceapi.TaskQueued, MaxAttempts: input.MaxAttempts,
		AvailableAtMs: nowMs, CreatedAtMs: nowMs, UpdatedAtMs: nowMs,
	}
	if err := appendStreamEvent(ctx, tx, principalID, sourceID, accountID, "source.task.created", map[string]any{
		"taskId": taskID, "taskType": input.TaskType, "status": sourceapi.TaskQueued,
	}, nowMs); err != nil {
		return sourceapi.Task{}, false, err
	}
	return task, false, nil
}

func (s *Store) ClaimTask(ctx context.Context, principalID, sourceID, accountID string, leaseDurationMs, nowMs int64) (*sourceapi.TaskLease, error) {
	return s.claimTask(ctx, principalID, sourceID, accountID, "", "v1", false, leaseDurationMs, 0, nowMs)
}

func (s *Store) ClaimDiscoveryTask(ctx context.Context, principalID, sourceID, accountID string, leaseDurationMs, nowMs int64) (*sourceapi.TaskLease, error) {
	return s.claimTask(ctx, principalID, sourceID, accountID, "search", "v1", true, leaseDurationMs, 0, nowMs)
}

func (s *Store) ClaimExtensionTask(ctx context.Context, principalID, sourceID, accountID, taskType string, leaseDurationMs, nowMs int64) (*sourceapi.TaskLease, error) {
	if taskType == "" {
		return nil, sourceapi.Error(http.StatusBadRequest, "invalid_task_type", "extension claim requires a task type")
	}
	return s.claimTask(ctx, principalID, sourceID, accountID, taskType, "extension", false, leaseDurationMs, 0, nowMs)
}

func (s *Store) ClaimExtensionTaskForSession(ctx context.Context, principalID, sourceID, accountID, taskType string, leaseDurationMs, sessionEpoch, nowMs int64) (*sourceapi.TaskLease, error) {
	if taskType == "" || sessionEpoch <= 0 {
		return nil, sourceapi.Error(http.StatusBadRequest, "invalid_session_epoch", "extension claim requires a task type and positive session epoch")
	}
	return s.claimTask(ctx, principalID, sourceID, accountID, taskType, "extension", false, leaseDurationMs, sessionEpoch, nowMs)
}

func (s *Store) claimTask(ctx context.Context, principalID, sourceID, accountID, taskType, transport string, discoveryOnly bool, leaseDurationMs, sessionEpoch, nowMs int64) (*sourceapi.TaskLease, error) {
	if leaseDurationMs < minLeaseDurationMs || leaseDurationMs > maxLeaseDurationMs {
		return nil, sourceapi.Error(http.StatusBadRequest, "invalid_lease_duration", "leaseDurationMs must be between 1000 and 300000")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := readAccount(ctx, tx, principalID, sourceID, accountID); err != nil {
		return nil, err
	}
	if transport == "extension" && sessionEpoch > 0 {
		if err := requireCurrentBilibiliSession(ctx, tx, principalID, sourceID, accountID, sessionEpoch); err != nil {
			return nil, err
		}
	}
	if err := expireLeases(ctx, tx, principalID, sourceID, accountID, nowMs); err != nil {
		return nil, err
	}
	var taskID string
	err = tx.QueryRowContext(ctx, `
		SELECT task_id FROM tasks
		WHERE principal_id = ? AND source_id = ? AND account_id = ?
			AND status = 'queued' AND available_at_ms <= ?
			AND (? = '' OR task_type = ?)
			AND (? = 0 OR json_extract(payload_json, '$.pipeline') = 1)
		ORDER BY available_at_ms, created_at_ms, task_id LIMIT 1`,
		principalID, sourceID, accountID, nowMs, taskType, taskType, boolInt(discoveryOnly)).Scan(&taskID)
	if err == sql.ErrNoRows {
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	task, err := scanTask(ctx, tx, principalID, sourceID, accountID, taskID)
	if err != nil {
		return nil, err
	}
	token, err := randomSecret()
	if err != nil {
		return nil, err
	}
	attemptID, err := newID()
	if err != nil {
		return nil, err
	}
	newAttempt := task.Attempts + 1
	expiresAtMs := nowMs + leaseDurationMs
	tokenHash := hashSecret(token)
	if _, err := tx.ExecContext(ctx, `
		UPDATE tasks SET status = 'leased', attempts = ?,
			lease_expires_at_ms = ?, updated_at_ms = ?
		WHERE task_id = ? AND status = 'queued'`,
		newAttempt, expiresAtMs, nowMs, taskID); err != nil {
		return nil, err
	}
	var epoch any
	if transport == "extension" && sessionEpoch > 0 {
		epoch = sessionEpoch
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO task_attempts (task_id, attempt, attempt_id, transport, lease_token_hash, lease_expires_at_ms, started_at_ms, outcome, session_epoch)
		VALUES (?, ?, ?, ?, ?, ?, ?, 'leased', ?)`, taskID, newAttempt, attemptID, transport, tokenHash, expiresAtMs, nowMs, epoch); err != nil {
		return nil, err
	}
	task.Attempts = newAttempt
	task.Status = sourceapi.TaskLeased
	task.UpdatedAtMs = nowMs
	if transport == "extension" {
		token = ""
	}
	lease := &sourceapi.TaskLease{Task: task, Attempt: newAttempt, AttemptID: attemptID, LeaseToken: token, LeaseExpiresAtMs: expiresAtMs}
	if err := appendStreamEvent(ctx, tx, principalID, sourceID, accountID, "source.task.leased", map[string]any{
		"taskId": taskID, "attempt": newAttempt, "leaseExpiresAtMs": expiresAtMs,
	}, nowMs); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return lease, nil
}

func (s *Store) RenewTaskLease(ctx context.Context, principalID, sourceID, accountID, taskID string, input sourceapi.TaskLeaseRenewalInput, nowMs int64) (sourceapi.TaskLeaseRenewal, error) {
	if input.LeaseDurationMs < minLeaseDurationMs || input.LeaseDurationMs > maxLeaseDurationMs {
		return sourceapi.TaskLeaseRenewal{}, sourceapi.Error(http.StatusBadRequest, "invalid_lease_duration", "leaseDurationMs must be between 1000 and 300000")
	}
	if (input.LeaseToken == "") == (input.AttemptID == "") {
		return sourceapi.TaskLeaseRenewal{}, sourceapi.Error(http.StatusBadRequest, "invalid_lease_identity", "provide either leaseToken or attemptId")
	}
	var attempt int
	var expiresAtMs int64
	var query string
	args := []any{taskID, principalID, sourceID, accountID}
	if input.LeaseToken != "" {
		if len(input.LeaseToken) != 64 || strings.TrimSpace(input.LeaseToken) != input.LeaseToken {
			return sourceapi.TaskLeaseRenewal{}, sourceapi.Error(http.StatusBadRequest, "invalid_lease_token", "leaseToken has an invalid format")
		}
		query = `
			SELECT a.attempt, a.lease_expires_at_ms FROM task_attempts a
			JOIN tasks t ON t.task_id = a.task_id
			WHERE a.task_id = ? AND t.principal_id = ? AND t.source_id = ? AND t.account_id = ?
				AND a.transport = 'v1' AND a.lease_token_hash = ? AND a.outcome = 'leased'
				AND t.attempts = a.attempt AND t.status = 'leased'`
		args = append(args, hashSecret(input.LeaseToken))
	} else {
		if strings.TrimSpace(input.AttemptID) != input.AttemptID || len(input.AttemptID) == 0 || len(input.AttemptID) > 128 {
			return sourceapi.TaskLeaseRenewal{}, sourceapi.Error(http.StatusBadRequest, "invalid_attempt_id", "attemptId has an invalid format")
		}
		query = `
			SELECT a.attempt, a.lease_expires_at_ms FROM task_attempts a
			JOIN tasks t ON t.task_id = a.task_id
			WHERE a.task_id = ? AND t.principal_id = ? AND t.source_id = ? AND t.account_id = ?
				AND a.transport = 'extension' AND a.attempt_id = ? AND a.outcome = 'leased'
				AND t.attempts = a.attempt AND t.status = 'leased'`
		args = append(args, input.AttemptID)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return sourceapi.TaskLeaseRenewal{}, err
	}
	defer tx.Rollback()
	if _, err := readAccount(ctx, tx, principalID, sourceID, accountID); err != nil {
		return sourceapi.TaskLeaseRenewal{}, err
	}
	if err := tx.QueryRowContext(ctx, query, args...).Scan(&attempt, &expiresAtMs); err == sql.ErrNoRows {
		return sourceapi.TaskLeaseRenewal{}, resultRejection("stale_lease")
	} else if err != nil {
		return sourceapi.TaskLeaseRenewal{}, err
	}
	if nowMs >= expiresAtMs {
		if err := expireLeases(ctx, tx, principalID, sourceID, accountID, nowMs); err != nil {
			return sourceapi.TaskLeaseRenewal{}, err
		}
		if err := tx.Commit(); err != nil {
			return sourceapi.TaskLeaseRenewal{}, err
		}
		return sourceapi.TaskLeaseRenewal{}, resultRejection("lease_expired")
	}

	newExpiresAtMs := nowMs + input.LeaseDurationMs
	if newExpiresAtMs <= expiresAtMs {
		return sourceapi.TaskLeaseRenewal{TaskID: taskID, Attempt: attempt, LeaseExpiresAtMs: expiresAtMs}, tx.Commit()
	}
	result, err := tx.ExecContext(ctx, `
		UPDATE task_attempts SET lease_expires_at_ms = ?
		WHERE task_id = ? AND attempt = ? AND outcome = 'leased' AND lease_expires_at_ms > ?`,
		newExpiresAtMs, taskID, attempt, nowMs)
	if err != nil {
		return sourceapi.TaskLeaseRenewal{}, err
	}
	if changed, err := result.RowsAffected(); err != nil || changed != 1 {
		if err != nil {
			return sourceapi.TaskLeaseRenewal{}, err
		}
		return sourceapi.TaskLeaseRenewal{}, resultRejection("stale_lease")
	}
	result, err = tx.ExecContext(ctx, `
		UPDATE tasks SET lease_expires_at_ms = ?, updated_at_ms = ?
		WHERE task_id = ? AND principal_id = ? AND source_id = ? AND account_id = ?
			AND status = 'leased' AND attempts = ? AND lease_expires_at_ms > ?`,
		newExpiresAtMs, nowMs, taskID, principalID, sourceID, accountID, attempt, nowMs)
	if err != nil {
		return sourceapi.TaskLeaseRenewal{}, err
	}
	if changed, err := result.RowsAffected(); err != nil || changed != 1 {
		if err != nil {
			return sourceapi.TaskLeaseRenewal{}, err
		}
		return sourceapi.TaskLeaseRenewal{}, resultRejection("stale_lease")
	}
	if err := appendStreamEvent(ctx, tx, principalID, sourceID, accountID, "source.task.lease_renewed", map[string]any{
		"taskId": taskID, "attempt": attempt, "leaseExpiresAtMs": newExpiresAtMs,
	}, nowMs); err != nil {
		return sourceapi.TaskLeaseRenewal{}, err
	}
	if err := tx.Commit(); err != nil {
		return sourceapi.TaskLeaseRenewal{}, err
	}
	return sourceapi.TaskLeaseRenewal{TaskID: taskID, Attempt: attempt, LeaseExpiresAtMs: newExpiresAtMs}, nil
}

func expireLeases(ctx context.Context, tx *sql.Tx, principalID, sourceID, accountID string, nowMs int64) error {
	rows, err := tx.QueryContext(ctx, `
		SELECT task_id, attempts, max_attempts, lease_expires_at_ms
		FROM tasks WHERE principal_id = ? AND source_id = ? AND account_id = ?
			AND status = 'leased' AND lease_expires_at_ms <= ?`,
		principalID, sourceID, accountID, nowMs)
	if err != nil {
		return err
	}
	type expiredTask struct {
		id                    string
		expiresAtMs           int64
		attempts, maxAttempts int
	}
	var expired []expiredTask
	for rows.Next() {
		var task expiredTask
		if err := rows.Scan(&task.id, &task.attempts, &task.maxAttempts, &task.expiresAtMs); err != nil {
			rows.Close()
			return err
		}
		expired = append(expired, task)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, task := range expired {
		if _, err := tx.ExecContext(ctx, `
			UPDATE task_attempts SET outcome = 'expired', completed_at_ms = ?, error_code = 'lease_expired'
			WHERE task_id = ? AND attempt = ? AND outcome = 'leased'`,
			task.expiresAtMs, task.id, task.attempts); err != nil {
			return err
		}
		if task.attempts >= task.maxAttempts {
			if _, err := tx.ExecContext(ctx, `
				UPDATE tasks SET status = 'failed',
					lease_expires_at_ms = NULL, error_code = 'lease_expired',
					error_message = 'task lease expired', error_retryable = 0, updated_at_ms = ?
				WHERE task_id = ?`, nowMs, task.id); err != nil {
				return err
			}
			if err := appendStreamEvent(ctx, tx, principalID, sourceID, accountID, "source.task.failed", map[string]any{
				"taskId": task.id, "attempt": task.attempts, "errorCode": "lease_expired",
			}, nowMs); err != nil {
				return err
			}
			continue
		}
		nextRetryAtMs := task.expiresAtMs + retryDelayMs(task.attempts)
		if _, err := tx.ExecContext(ctx, `
			UPDATE tasks SET status = 'queued', available_at_ms = ?,
				lease_expires_at_ms = NULL, error_code = 'lease_expired',
				error_message = 'task lease expired', error_retryable = 1, updated_at_ms = ?
			WHERE task_id = ?`, nextRetryAtMs, nowMs, task.id); err != nil {
			return err
		}
		if err := appendStreamEvent(ctx, tx, principalID, sourceID, accountID, "source.task.retry_scheduled", map[string]any{
			"taskId": task.id, "attempt": task.attempts, "nextRetryAtMs": nextRetryAtMs, "reason": "lease_expired",
		}, nowMs); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) RecordTaskResult(ctx context.Context, principalID, sourceID, accountID, taskID string, input sourceapi.TaskResultInput, nowMs int64) (sourceapi.TaskResultReceipt, error) {
	return s.recordTaskResult(ctx, principalID, sourceID, accountID, taskID, hashSecret(input.LeaseToken), "", input.TaskOutcome, nil, 0, nowMs)
}

func (s *Store) RecordExtensionTaskResult(ctx context.Context, principalID, sourceID, accountID, attemptID string, outcome sourceapi.TaskOutcome, nowMs int64) (sourceapi.TaskResultReceipt, error) {
	return s.recordTaskResult(ctx, principalID, sourceID, accountID, "", "", attemptID, outcome, nil, 0, nowMs)
}

func (s *Store) RecordExtensionTaskResultForSession(ctx context.Context, principalID, sourceID, accountID, attemptID string, sessionEpoch int64, outcome sourceapi.TaskOutcome, candidates sourceapi.CandidateBatch, nowMs int64) (sourceapi.TaskResultReceipt, error) {
	if sessionEpoch <= 0 {
		return sourceapi.TaskResultReceipt{}, sourceapi.Error(http.StatusBadRequest, "invalid_session_epoch", "extension result requires a positive session epoch")
	}
	items, err := normalizeCandidateItems(candidates.Items)
	if err != nil {
		return sourceapi.TaskResultReceipt{}, err
	}
	candidates.Items = items
	return s.recordTaskResult(ctx, principalID, sourceID, accountID, "", "", attemptID, outcome, &candidates, sessionEpoch, nowMs)
}

func (s *Store) IngestExtensionPartialCandidates(ctx context.Context, principalID, sourceID, accountID, attemptID string, sessionEpoch int64, batch sourceapi.CandidateBatch, nowMs int64) (sourceapi.BatchReceipt, error) {
	if sessionEpoch <= 0 || strings.TrimSpace(attemptID) != attemptID || attemptID == "" {
		return sourceapi.BatchReceipt{}, resultRejection("stale_lease")
	}
	items, err := normalizeCandidateItems(batch.Items)
	if err != nil {
		return sourceapi.BatchReceipt{}, err
	}
	batch.Items = items
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return sourceapi.BatchReceipt{}, err
	}
	defer tx.Rollback()
	if _, err := readAccount(ctx, tx, principalID, sourceID, accountID); err != nil {
		return sourceapi.BatchReceipt{}, err
	}
	if err := requireCurrentBilibiliSession(ctx, tx, principalID, sourceID, accountID, sessionEpoch); err != nil {
		return sourceapi.BatchReceipt{}, err
	}
	var taskID string
	var attempt, expiresAtMs int64
	err = tx.QueryRowContext(ctx, `
		SELECT a.task_id, a.attempt, a.lease_expires_at_ms FROM task_attempts a
		JOIN tasks t ON t.task_id = a.task_id
		WHERE a.attempt_id = ? AND a.transport = 'extension' AND a.session_epoch = ? AND a.outcome = 'leased'
			AND t.principal_id = ? AND t.source_id = ? AND t.account_id = ?
			AND t.status = 'leased' AND t.attempts = a.attempt`,
		attemptID, sessionEpoch, principalID, sourceID, accountID).Scan(&taskID, &attempt, &expiresAtMs)
	if err == sql.ErrNoRows {
		return sourceapi.BatchReceipt{}, resultRejection("stale_lease")
	}
	if err != nil {
		return sourceapi.BatchReceipt{}, err
	}
	if nowMs >= expiresAtMs {
		if err := expireLeases(ctx, tx, principalID, sourceID, accountID, nowMs); err != nil {
			return sourceapi.BatchReceipt{}, err
		}
		if err := tx.Commit(); err != nil {
			return sourceapi.BatchReceipt{}, err
		}
		return sourceapi.BatchReceipt{}, resultRejection("lease_expired")
	}
	if err := checkCapability(ctx, tx, sourceID, "candidate_types_json", batch.Items, func(item sourceapi.CandidateInput) string { return item.Kind }); err != nil {
		return sourceapi.BatchReceipt{}, err
	}
	task, err := scanTask(ctx, tx, principalID, sourceID, accountID, taskID)
	if err != nil {
		return sourceapi.BatchReceipt{}, err
	}
	batch.Items, err = discoveryTaskCandidates(task, batch.Items)
	if err != nil {
		return sourceapi.BatchReceipt{}, err
	}
	receipt, err := upsertCandidatesTx(ctx, tx, principalID, sourceID, accountID, batch.Items, nowMs)
	if err != nil {
		return sourceapi.BatchReceipt{}, err
	}
	newExpiresAtMs := nowMs + 1_000
	if newExpiresAtMs > expiresAtMs {
		if _, err := tx.ExecContext(ctx, `UPDATE task_attempts SET lease_expires_at_ms = ? WHERE task_id = ? AND attempt = ? AND outcome = 'leased' AND lease_expires_at_ms > ?`, newExpiresAtMs, taskID, attempt, nowMs); err != nil {
			return sourceapi.BatchReceipt{}, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE tasks SET lease_expires_at_ms = ?, updated_at_ms = ? WHERE task_id = ? AND status = 'leased' AND attempts = ? AND lease_expires_at_ms > ?`, newExpiresAtMs, nowMs, taskID, attempt, nowMs); err != nil {
			return sourceapi.BatchReceipt{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return sourceapi.BatchReceipt{}, err
	}
	return receipt, nil
}

func (s *Store) ObserveBilibiliSession(ctx context.Context, principalID, sourceID, accountID, mid string, sessionEpoch, nowMs int64) (bool, int64, error) {
	if sourceID != bilibili.SourceID || sessionEpoch <= 0 || nowMs <= 0 {
		return false, 0, sourceapi.Error(http.StatusBadRequest, "invalid_bilibili_session", "Bilibili session requires an account and positive epoch")
	}
	if mid != "0" {
		_, canonicalMID, err := bilibili.StableAccountAlias(mid)
		if err != nil || canonicalMID != mid {
			return false, 0, sourceapi.Error(http.StatusBadRequest, "invalid_bilibili_mid", "Bilibili MID must be a canonical decimal string")
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, 0, err
	}
	defer tx.Rollback()
	account, err := readAccount(ctx, tx, principalID, sourceID, accountID)
	if err != nil {
		return false, 0, err
	}
	var savedEpoch int64
	var savedMID string
	err = tx.QueryRowContext(ctx, `SELECT session_epoch, platform_mid FROM bilibili_browser_sessions WHERE principal_id = ? AND source_id = ? AND account_id = ?`, principalID, sourceID, accountID).Scan(&savedEpoch, &savedMID)
	if err != nil && err != sql.ErrNoRows {
		return false, 0, err
	}
	if mid != "0" && mid != account.PlatformAccountID {
		if err == sql.ErrNoRows {
			return false, 0, tx.Commit()
		}
		return false, savedEpoch, tx.Commit()
	}
	switch {
	case err == sql.ErrNoRows:
		if _, err := tx.ExecContext(ctx, `INSERT INTO bilibili_browser_sessions (principal_id, source_id, account_id, session_epoch, platform_mid, updated_at_ms) VALUES (?, ?, ?, ?, ?, ?)`, principalID, sourceID, accountID, sessionEpoch, mid, nowMs); err != nil {
			return false, 0, err
		}
	case sessionEpoch < savedEpoch:
		return false, savedEpoch, tx.Commit()
	case sessionEpoch == savedEpoch && savedMID != mid:
		return false, savedEpoch, tx.Commit()
	case sessionEpoch > savedEpoch:
		if _, err := tx.ExecContext(ctx, `UPDATE bilibili_browser_sessions SET session_epoch = ?, platform_mid = ?, updated_at_ms = ? WHERE principal_id = ? AND source_id = ? AND account_id = ?`, sessionEpoch, mid, nowMs, principalID, sourceID, accountID); err != nil {
			return false, savedEpoch, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, savedEpoch, err
	}
	return mid == account.PlatformAccountID, sessionEpoch, nil
}

func (s *Store) recordTaskResult(ctx context.Context, principalID, sourceID, accountID, taskID, tokenHash, attemptID string, input sourceapi.TaskOutcome, candidates *sourceapi.CandidateBatch, sessionEpoch, nowMs int64) (sourceapi.TaskResultReceipt, error) {
	payload, err := sourceapi.NormalizeJSONObject(input.Payload)
	if err != nil {
		return sourceapi.TaskResultReceipt{}, sourceapi.Error(http.StatusBadRequest, "invalid_payload", "result payload must be a JSON object without credential fields")
	}
	input.Payload = payload
	var fingerprintValue any = input
	if candidates != nil {
		fingerprintValue = struct {
			Outcome    sourceapi.TaskOutcome    `json:"outcome"`
			Candidates sourceapi.CandidateBatch `json:"candidates"`
		}{Outcome: input, Candidates: *candidates}
	}
	resultHash, err := fingerprint(fingerprintValue)
	if err != nil {
		return sourceapi.TaskResultReceipt{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return sourceapi.TaskResultReceipt{}, err
	}
	defer tx.Rollback()
	if _, err := readAccount(ctx, tx, principalID, sourceID, accountID); err != nil {
		return sourceapi.TaskResultReceipt{}, err
	}
	if attemptID != "" && sessionEpoch > 0 {
		if err := requireCurrentBilibiliSession(ctx, tx, principalID, sourceID, accountID, sessionEpoch); err != nil {
			return sourceapi.TaskResultReceipt{}, err
		}
	}
	var attempt int
	var expiresAtMs int64
	var attemptEpoch int64
	if attemptID != "" {
		err = tx.QueryRowContext(ctx, `
			SELECT a.task_id, a.attempt, a.lease_expires_at_ms, coalesce(a.session_epoch, 0) FROM task_attempts a
			JOIN tasks t ON t.task_id = a.task_id
			WHERE a.attempt_id = ? AND a.transport = 'extension'
				AND t.principal_id = ? AND t.source_id = ? AND t.account_id = ?`,
			attemptID, principalID, sourceID, accountID).Scan(&taskID, &attempt, &expiresAtMs, &attemptEpoch)
	} else {
		err = tx.QueryRowContext(ctx, `
			SELECT a.attempt, a.lease_expires_at_ms FROM task_attempts a
			JOIN tasks t ON t.task_id = a.task_id
			WHERE a.task_id = ? AND a.transport = 'v1' AND a.lease_token_hash = ?
				AND t.principal_id = ? AND t.source_id = ? AND t.account_id = ?`,
			taskID, tokenHash, principalID, sourceID, accountID).Scan(&attempt, &expiresAtMs)
	}
	if err == sql.ErrNoRows {
		return sourceapi.TaskResultReceipt{}, resultRejection("stale_lease")
	}
	if err != nil {
		return sourceapi.TaskResultReceipt{}, err
	}
	if attemptID != "" && ((attemptEpoch > 0 && attemptEpoch != sessionEpoch) || (attemptEpoch == 0 && sessionEpoch > 0)) {
		return sourceapi.TaskResultReceipt{}, resultRejection("stale_lease")
	}
	task, err := scanTask(ctx, tx, principalID, sourceID, accountID, taskID)
	if err != nil {
		return sourceapi.TaskResultReceipt{}, err
	}
	var savedHash, savedReceipt, rejection string
	err = tx.QueryRowContext(ctx, `
		SELECT result_hash, receipt_json, rejection_code FROM task_results
		WHERE task_id = ? AND attempt = ? AND result_id = ?`, taskID, attempt, input.ResultID).
		Scan(&savedHash, &savedReceipt, &rejection)
	if err == nil {
		if savedHash != resultHash {
			return sourceapi.TaskResultReceipt{}, sourceapi.Error(http.StatusConflict, "result_id_conflict", "resultId was already used with a different result")
		}
		if rejection != "" {
			return sourceapi.TaskResultReceipt{}, resultRejection(rejection)
		}
		var saved taskResultReceiptRecord
		if err := json.Unmarshal([]byte(savedReceipt), &saved); err != nil {
			return sourceapi.TaskResultReceipt{}, err
		}
		receipt := saved.TaskResultReceipt
		receipt.CandidateAcceptedCount = saved.CandidateAcceptedCount
		receipt.Replayed = true
		return receipt, nil
	}
	if err != sql.ErrNoRows {
		return sourceapi.TaskResultReceipt{}, err
	}
	if attempt != task.Attempts || task.Status != sourceapi.TaskLeased {
		rejection = "stale_lease"
	} else if nowMs >= expiresAtMs {
		rejection = "lease_expired"
		if err := expireLeases(ctx, tx, principalID, sourceID, accountID, nowMs); err != nil {
			return sourceapi.TaskResultReceipt{}, err
		}
	}
	if rejection != "" {
		if err := saveTaskResult(ctx, tx, taskID, attempt, input.ResultID, resultHash, rejection, sourceapi.TaskResultReceipt{}, 0, nowMs); err != nil {
			return sourceapi.TaskResultReceipt{}, err
		}
		if err := appendStreamEvent(ctx, tx, principalID, sourceID, accountID, "source.task.result_rejected", map[string]any{
			"taskId": taskID, "attempt": attempt, "errorCode": rejection,
		}, nowMs); err != nil {
			return sourceapi.TaskResultReceipt{}, err
		}
		if err := tx.Commit(); err != nil {
			return sourceapi.TaskResultReceipt{}, err
		}
		return sourceapi.TaskResultReceipt{}, resultRejection(rejection)
	}
	candidateAcceptedCount := 0
	if candidates != nil && len(candidates.Items) > 0 {
		if err := checkCapability(ctx, tx, sourceID, "candidate_types_json", candidates.Items, func(item sourceapi.CandidateInput) string { return item.Kind }); err != nil {
			return sourceapi.TaskResultReceipt{}, err
		}
		attributed, err := discoveryTaskCandidates(task, candidates.Items)
		if err != nil {
			return sourceapi.TaskResultReceipt{}, err
		}
		candidateReceipt, err := upsertCandidatesTx(ctx, tx, principalID, sourceID, accountID, attributed, nowMs)
		if err != nil {
			return sourceapi.TaskResultReceipt{}, err
		}
		candidateAcceptedCount = candidateReceipt.AcceptedCount
	}

	resultStatus := sourceapi.TaskSucceeded
	attemptOutcome := "succeeded"
	var nextRetryAtMs int64
	var errorCode, errorMessage string
	var retryable any
	if input.Status == "failed" {
		if input.Error == nil || input.Error.Code == "" {
			return sourceapi.TaskResultReceipt{}, sourceapi.Error(http.StatusBadRequest, "invalid_task_error", "failed result requires error.code and error.retryable")
		}
		resultStatus = sourceapi.TaskFailed
		attemptOutcome = "failed"
		errorCode = input.Error.Code
		errorMessage = input.Error.Message
		retryable = boolInt(input.Error.Retryable)
		if input.Error.Retryable && task.Attempts < task.MaxAttempts {
			resultStatus = sourceapi.TaskQueued
			nextRetryAtMs = nowMs + retryDelayMs(task.Attempts)
		}
	} else if input.Status != "succeeded" {
		return sourceapi.TaskResultReceipt{}, sourceapi.Error(http.StatusBadRequest, "invalid_task_result_status", "status must be succeeded or failed")
	}
	if input.Status == "succeeded" && input.Error != nil {
		return sourceapi.TaskResultReceipt{}, sourceapi.Error(http.StatusBadRequest, "invalid_task_error", "succeeded result must not include error")
	}
	if input.Error != nil && (len(input.Error.Code) > 128 || len(input.Error.Message) > 512) {
		return sourceapi.TaskResultReceipt{}, sourceapi.Error(http.StatusBadRequest, "invalid_task_error", "task error fields exceed their maximum length")
	}
	completedAtMs := nowMs
	if _, err := tx.ExecContext(ctx, `
		UPDATE task_attempts SET outcome = ?, completed_at_ms = ?, error_code = ?, error_message = ?
		WHERE task_id = ? AND attempt = ? AND outcome = 'leased'`,
		attemptOutcome, completedAtMs, nullableString(errorCode), nullableString(errorMessage), taskID, task.Attempts); err != nil {
		return sourceapi.TaskResultReceipt{}, err
	}
	var storedPayload any
	if input.Status == "succeeded" {
		storedPayload = string(input.Payload)
	}
	availableAtMs := nowMs
	if resultStatus == sourceapi.TaskQueued {
		availableAtMs = nextRetryAtMs
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE tasks SET status = ?, available_at_ms = ?,
			lease_expires_at_ms = NULL,
			result_payload_json = ?, error_code = ?, error_message = ?, error_retryable = ?, updated_at_ms = ?
		WHERE task_id = ?`,
		resultStatus, availableAtMs, storedPayload, nullableString(errorCode), nullableString(errorMessage), retryable, nowMs, taskID); err != nil {
		return sourceapi.TaskResultReceipt{}, err
	}
	receipt := sourceapi.TaskResultReceipt{TaskID: taskID, Status: resultStatus, Attempt: task.Attempts, NextRetryAtMs: nextRetryAtMs, CandidateAcceptedCount: candidateAcceptedCount}
	if err := saveTaskResult(ctx, tx, taskID, attempt, input.ResultID, resultHash, "", receipt, candidateAcceptedCount, nowMs); err != nil {
		return sourceapi.TaskResultReceipt{}, err
	}
	streamType := "source.task.completed"
	if resultStatus == sourceapi.TaskQueued {
		streamType = "source.task.retry_scheduled"
	} else if resultStatus == sourceapi.TaskFailed {
		streamType = "source.task.failed"
	}
	eventData := map[string]any{"taskId": taskID, "attempt": task.Attempts, "status": resultStatus, "taskType": task.TaskType}
	if errorCode != "" {
		eventData["errorCode"] = errorCode
	}
	if nextRetryAtMs > 0 {
		eventData["nextRetryAtMs"] = nextRetryAtMs
	}
	if err := appendStreamEvent(ctx, tx, principalID, sourceID, accountID, streamType, eventData, nowMs); err != nil {
		return sourceapi.TaskResultReceipt{}, err
	}
	if err := tx.Commit(); err != nil {
		return sourceapi.TaskResultReceipt{}, err
	}
	return receipt, nil
}

func resultRejection(code string) *sourceapi.APIError {
	if code == "lease_expired" {
		return sourceapi.Error(http.StatusConflict, code, "task result arrived after its lease expired")
	}
	return sourceapi.Error(http.StatusConflict, code, "result does not match the task's current lease")
}

type taskResultReceiptRecord struct {
	sourceapi.TaskResultReceipt
	CandidateAcceptedCount int `json:"candidateAcceptedCount,omitempty"`
}

func saveTaskResult(ctx context.Context, tx *sql.Tx, taskID string, attempt int, resultID, digest, rejection string, receipt sourceapi.TaskResultReceipt, candidateAcceptedCount int, nowMs int64) error {
	encoded, err := json.Marshal(taskResultReceiptRecord{TaskResultReceipt: receipt, CandidateAcceptedCount: candidateAcceptedCount})
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO task_results (task_id, attempt, result_id, result_hash, rejection_code, receipt_json, recorded_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, taskID, attempt, resultID, digest, rejection, string(encoded), nowMs)
	return err
}

func (s *Store) GetTask(ctx context.Context, principalID, sourceID, accountID, taskID string, nowMs int64) (sourceapi.Task, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return sourceapi.Task{}, err
	}
	defer tx.Rollback()
	if _, err := readAccount(ctx, tx, principalID, sourceID, accountID); err != nil {
		return sourceapi.Task{}, err
	}
	if err := expireLeases(ctx, tx, principalID, sourceID, accountID, nowMs); err != nil {
		return sourceapi.Task{}, err
	}
	task, err := scanTask(ctx, tx, principalID, sourceID, accountID, taskID)
	if err != nil {
		return sourceapi.Task{}, err
	}
	return task, tx.Commit()
}

func (s *Store) CancelTask(ctx context.Context, principalID, sourceID, accountID, taskID string, nowMs int64) (sourceapi.Task, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return sourceapi.Task{}, err
	}
	defer tx.Rollback()
	if _, err := readAccount(ctx, tx, principalID, sourceID, accountID); err != nil {
		return sourceapi.Task{}, err
	}
	task, err := scanTask(ctx, tx, principalID, sourceID, accountID, taskID)
	if err != nil {
		return sourceapi.Task{}, err
	}
	switch task.Status {
	case sourceapi.TaskCancelled:
		return task, nil
	case sourceapi.TaskSucceeded, sourceapi.TaskFailed:
		return sourceapi.Task{}, sourceapi.Error(http.StatusConflict, "task_already_finished", "completed task cannot be cancelled")
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE task_attempts SET outcome = 'cancelled', completed_at_ms = ?
		WHERE task_id = ? AND outcome = 'leased'`, nowMs, taskID); err != nil {
		return sourceapi.Task{}, err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE tasks SET status = 'cancelled', lease_expires_at_ms = NULL,
			error_code = NULL, error_message = NULL, error_retryable = NULL, updated_at_ms = ?
		WHERE task_id = ?`, nowMs, taskID); err != nil {
		return sourceapi.Task{}, err
	}
	task.Status = sourceapi.TaskCancelled
	task.UpdatedAtMs = nowMs
	task.Error = nil
	if err := appendStreamEvent(ctx, tx, principalID, sourceID, accountID, "source.task.cancelled", map[string]any{
		"taskId": taskID, "attempt": task.Attempts,
	}, nowMs); err != nil {
		return sourceapi.Task{}, err
	}
	return task, tx.Commit()
}

func scanTask(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, principalID, sourceID, accountID, taskID string) (sourceapi.Task, error) {
	var task sourceapi.Task
	var payload string
	var result, errorCode, errorMessage sql.NullString
	var retryable sql.NullBool
	err := q.QueryRowContext(ctx, `
		SELECT task_id, source_id, account_id, task_type, payload_json, status,
			attempts, max_attempts, available_at_ms, created_at_ms, updated_at_ms,
			result_payload_json, error_code, error_message, error_retryable
		FROM tasks WHERE principal_id = ? AND source_id = ? AND account_id = ? AND task_id = ?`,
		principalID, sourceID, accountID, taskID).Scan(
		&task.TaskID, &task.SourceID, &task.AccountID, &task.TaskType, &payload, &task.Status,
		&task.Attempts, &task.MaxAttempts, &task.AvailableAtMs, &task.CreatedAtMs, &task.UpdatedAtMs,
		&result, &errorCode, &errorMessage, &retryable,
	)
	if err == sql.ErrNoRows {
		return sourceapi.Task{}, sourceapi.Error(http.StatusNotFound, "task_not_found", "task is not available to this account")
	}
	if err != nil {
		return sourceapi.Task{}, err
	}
	task.Payload = json.RawMessage(payload)
	if result.Valid {
		task.Result = json.RawMessage(result.String)
	}
	if errorCode.Valid {
		task.Error = &sourceapi.TaskError{Code: errorCode.String, Message: errorMessage.String, Retryable: retryable.Bool}
	}
	return task, nil
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func requireCurrentBilibiliSession(ctx context.Context, tx *sql.Tx, principalID, sourceID, accountID string, sessionEpoch int64) error {
	var currentEpoch int64
	var mid string
	if err := tx.QueryRowContext(ctx, `SELECT session_epoch, platform_mid FROM bilibili_browser_sessions WHERE principal_id = ? AND source_id = ? AND account_id = ?`, principalID, sourceID, accountID).Scan(&currentEpoch, &mid); err == sql.ErrNoRows {
		return resultRejection("stale_lease")
	} else if err != nil {
		return err
	}
	if currentEpoch != sessionEpoch || mid == "0" {
		return resultRejection("stale_lease")
	}
	account, err := readAccount(ctx, tx, principalID, sourceID, accountID)
	if err != nil {
		return err
	}
	if mid != account.PlatformAccountID {
		return resultRejection("stale_lease")
	}
	return nil
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}
