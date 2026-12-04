package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

func (s *Store) UpsertCapabilities(ctx context.Context, principalID, sourceID string, capabilities sourceapi.Capabilities, nowMs int64) (sourceapi.Source, error) {
	candidateTypes, err := json.Marshal(nonNil(capabilities.CandidateTypes))
	if err != nil {
		return sourceapi.Source{}, err
	}
	eventTypes, err := json.Marshal(nonNil(capabilities.EventTypes))
	if err != nil {
		return sourceapi.Source{}, err
	}
	taskTypes, err := json.Marshal(nonNil(capabilities.TaskTypes))
	if err != nil {
		return sourceapi.Source{}, err
	}
	operations, err := json.Marshal(nonNil(capabilities.Operations))
	if err != nil {
		return sourceapi.Source{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return sourceapi.Source{}, err
	}
	defer tx.Rollback()

	var owner string
	err = tx.QueryRowContext(ctx, `SELECT owner_principal_id FROM sources WHERE source_id = ?`, sourceID).Scan(&owner)
	if err == nil && owner != principalID {
		return sourceapi.Source{}, sourceapi.Error(http.StatusConflict, "source_owner_conflict", "source is registered by another principal")
	}
	if err != nil && err != sql.ErrNoRows {
		return sourceapi.Source{}, err
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO sources (
			source_id, owner_principal_id, source_version, candidate_types_json,
			event_types_json, task_types_json, operations_json, updated_at_ms
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(source_id) DO UPDATE SET
			source_version = excluded.source_version,
			candidate_types_json = excluded.candidate_types_json,
			event_types_json = excluded.event_types_json,
			task_types_json = excluded.task_types_json,
			operations_json = excluded.operations_json,
			updated_at_ms = excluded.updated_at_ms`,
		sourceID, principalID, capabilities.SourceVersion, string(candidateTypes),
		string(eventTypes), string(taskTypes), string(operations), nowMs,
	)
	if err != nil {
		return sourceapi.Source{}, err
	}
	if err := tx.Commit(); err != nil {
		return sourceapi.Source{}, err
	}
	return sourceapi.Source{SourceID: sourceID, Capabilities: capabilities, UpdatedAtMs: nowMs}, nil
}

func (s *Store) ListSources(ctx context.Context, _ string, allowedSources []string) ([]sourceapi.Source, error) {
	if len(allowedSources) == 0 {
		return []sourceapi.Source{}, nil
	}
	allowed := make(map[string]struct{}, len(allowedSources))
	for _, sourceID := range allowedSources {
		allowed[sourceID] = struct{}{}
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT source_id, source_version, candidate_types_json, event_types_json,
			task_types_json, operations_json, updated_at_ms
		FROM sources ORDER BY source_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	sources := make([]sourceapi.Source, 0, len(allowed))
	for rows.Next() {
		var source sourceapi.Source
		var candidateTypes, eventTypes, taskTypes, operations string
		if err := rows.Scan(&source.SourceID, &source.Capabilities.SourceVersion,
			&candidateTypes, &eventTypes, &taskTypes, &operations, &source.UpdatedAtMs); err != nil {
			return nil, err
		}
		if _, ok := allowed[source.SourceID]; !ok {
			continue
		}
		if err := jsonUnmarshalLists(candidateTypes, eventTypes, taskTypes, operations,
			&source.Capabilities.CandidateTypes, &source.Capabilities.EventTypes,
			&source.Capabilities.TaskTypes, &source.Capabilities.Operations); err != nil {
			return nil, fmt.Errorf("decode source capabilities: %w", err)
		}
		sources = append(sources, source)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return sources, nil
}

func (s *Store) GetCapabilities(ctx context.Context, principalID, sourceID string) (sourceapi.Source, error) {
	if principalID == "" {
		return sourceapi.Source{}, sourceapi.Error(http.StatusUnauthorized, "unauthenticated", "authentication is required")
	}
	return readSource(ctx, s.db, principalID, sourceID)
}

func (s *Store) UpsertAccount(ctx context.Context, principalID, sourceID, accountID, platformAccountID, displayName string, nowMs int64) (sourceapi.Account, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return sourceapi.Account{}, err
	}
	defer tx.Rollback()
	if _, err := readSource(ctx, tx, principalID, sourceID); err != nil {
		return sourceapi.Account{}, err
	}
	var existingPlatformID string
	err = tx.QueryRowContext(ctx, `
		SELECT platform_account_id FROM accounts
		WHERE principal_id = ? AND source_id = ? AND account_id = ?`,
		principalID, sourceID, accountID).Scan(&existingPlatformID)
	if err == nil && existingPlatformID != platformAccountID {
		return sourceapi.Account{}, sourceapi.Error(http.StatusConflict, "account_mapping_conflict", "accountId is already linked to a different platform account")
	}
	if err != nil && err != sql.ErrNoRows {
		return sourceapi.Account{}, err
	}
	if err == sql.ErrNoRows {
		inserted, err := tx.ExecContext(ctx, `
			INSERT INTO accounts (principal_id, source_id, account_id, platform_account_id, display_name, created_at_ms, updated_at_ms)
			VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(principal_id, source_id, platform_account_id) DO NOTHING`,
			principalID, sourceID, accountID, platformAccountID, displayName, nowMs, nowMs)
		if err != nil {
			return sourceapi.Account{}, err
		}
		count, err := inserted.RowsAffected()
		if err != nil {
			return sourceapi.Account{}, err
		}
		if count == 0 {
			return sourceapi.Account{}, sourceapi.Error(http.StatusConflict, "platform_account_already_linked", "platform account is already linked to another accountId")
		}
	} else {
		if _, err := tx.ExecContext(ctx, `
			UPDATE accounts SET display_name = ?, updated_at_ms = ?
			WHERE principal_id = ? AND source_id = ? AND account_id = ?`,
			displayName, nowMs, principalID, sourceID, accountID); err != nil {
			return sourceapi.Account{}, err
		}
	}
	account, err := readAccount(ctx, tx, principalID, sourceID, accountID)
	if err != nil {
		return sourceapi.Account{}, err
	}
	if err := tx.Commit(); err != nil {
		return sourceapi.Account{}, err
	}
	return account, nil
}

func (s *Store) IngestCandidates(ctx context.Context, principalID, sourceID, accountID string, batch sourceapi.CandidateBatch, nowMs int64) (sourceapi.BatchReceipt, error) {
	var err error
	batch.Items, err = normalizeCandidateItems(batch.Items)
	if err != nil {
		return sourceapi.BatchReceipt{}, err
	}
	requestHash, err := fingerprint(batch)
	if err != nil {
		return sourceapi.BatchReceipt{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return sourceapi.BatchReceipt{}, err
	}
	defer tx.Rollback()
	if _, err := readAccount(ctx, tx, principalID, sourceID, accountID); err != nil {
		return sourceapi.BatchReceipt{}, err
	}
	if receipt, found, err := readIdempotentReceipt(ctx, tx, principalID, sourceID, accountID, "candidates", batch.IdempotencyKey, requestHash); err != nil {
		return sourceapi.BatchReceipt{}, err
	} else if found {
		if err := tx.Commit(); err != nil {
			return sourceapi.BatchReceipt{}, err
		}
		receipt.Replayed = true
		return receipt, nil
	}
	if err := checkCapability(ctx, tx, sourceID, "candidate_types_json", batch.Items, func(item sourceapi.CandidateInput) string { return item.Kind }); err != nil {
		return sourceapi.BatchReceipt{}, err
	}

	receiptID, err := newID()
	if err != nil {
		return sourceapi.BatchReceipt{}, err
	}
	receipt := sourceapi.BatchReceipt{ReceiptID: receiptID, ItemIDs: make([]string, 0, len(batch.Items))}
	for _, item := range batch.Items {
		candidateID := sourceID + ":" + item.PlatformItemID
		var exists int
		err := tx.QueryRowContext(ctx, `
			SELECT 1 FROM candidates WHERE principal_id = ? AND source_id = ? AND account_id = ? AND candidate_id = ?`,
			principalID, sourceID, accountID, candidateID).Scan(&exists)
		if err == nil {
			receipt.DuplicateCount++
		} else if err == sql.ErrNoRows {
			receipt.AcceptedCount++
		} else {
			return sourceapi.BatchReceipt{}, err
		}
		var publishedAt any
		if item.PublishedAtMs != nil {
			publishedAt = *item.PublishedAtMs
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO candidates (
				principal_id, source_id, account_id, candidate_id, platform_item_id,
				kind, visibility, url, title, description, published_at_ms, metadata_json, received_at_ms
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(principal_id, source_id, account_id, candidate_id) DO UPDATE SET
				kind = excluded.kind, visibility = excluded.visibility, url = excluded.url, title = excluded.title,
				description = excluded.description, published_at_ms = excluded.published_at_ms,
				metadata_json = excluded.metadata_json, received_at_ms = excluded.received_at_ms`,
			principalID, sourceID, accountID, candidateID, item.PlatformItemID,
			item.Kind, item.Visibility, item.URL, item.Title, item.Description, publishedAt, string(item.Metadata), nowMs)
		if err != nil {
			return sourceapi.BatchReceipt{}, err
		}
		receipt.ItemIDs = append(receipt.ItemIDs, candidateID)
	}
	if err := saveIdempotencyReceipt(ctx, tx, principalID, sourceID, accountID, "candidates", batch.IdempotencyKey, requestHash, receipt, nowMs); err != nil {
		return sourceapi.BatchReceipt{}, err
	}
	if err := appendStreamEvent(ctx, tx, principalID, sourceID, accountID, "source.candidates.accepted", receipt, nowMs); err != nil {
		return sourceapi.BatchReceipt{}, err
	}
	if err := tx.Commit(); err != nil {
		return sourceapi.BatchReceipt{}, err
	}
	return receipt, nil
}

func normalizeCandidateItems(items []sourceapi.CandidateInput) ([]sourceapi.CandidateInput, error) {
	normalized := append([]sourceapi.CandidateInput(nil), items...)
	for i := range normalized {
		switch normalized[i].Visibility {
		case "":
			normalized[i].Visibility = "private"
		case "private", "public":
		default:
			return nil, sourceapi.Error(http.StatusBadRequest, "invalid_visibility", "visibility must be public or private")
		}
		metadata, err := sourceapi.NormalizeJSONObject(normalized[i].Metadata)
		if err != nil {
			return nil, sourceapi.Error(http.StatusBadRequest, "invalid_metadata", "candidate metadata must be a JSON object without credential fields")
		}
		normalized[i].Metadata = metadata
	}
	return normalized, nil
}

func upsertCandidatesTx(ctx context.Context, tx *sql.Tx, principalID, sourceID, accountID string, items []sourceapi.CandidateInput, nowMs int64) (sourceapi.BatchReceipt, error) {
	receipt := sourceapi.BatchReceipt{ItemIDs: make([]string, 0, len(items))}
	for _, item := range items {
		candidateID := sourceID + ":" + item.PlatformItemID
		var exists int
		err := tx.QueryRowContext(ctx, `
			SELECT 1 FROM candidates WHERE principal_id = ? AND source_id = ? AND account_id = ? AND candidate_id = ?`,
			principalID, sourceID, accountID, candidateID).Scan(&exists)
		if err == nil {
			receipt.DuplicateCount++
		} else if err == sql.ErrNoRows {
			receipt.AcceptedCount++
		} else {
			return sourceapi.BatchReceipt{}, err
		}
		var publishedAt any
		if item.PublishedAtMs != nil {
			publishedAt = *item.PublishedAtMs
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO candidates (
				principal_id, source_id, account_id, candidate_id, platform_item_id,
				kind, visibility, url, title, description, published_at_ms, metadata_json, received_at_ms
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(principal_id, source_id, account_id, candidate_id) DO UPDATE SET
				kind = excluded.kind, visibility = excluded.visibility, url = excluded.url, title = excluded.title,
				description = excluded.description, published_at_ms = excluded.published_at_ms,
				metadata_json = excluded.metadata_json, received_at_ms = excluded.received_at_ms`,
			principalID, sourceID, accountID, candidateID, item.PlatformItemID,
			item.Kind, item.Visibility, item.URL, item.Title, item.Description, publishedAt, string(item.Metadata), nowMs)
		if err != nil {
			return sourceapi.BatchReceipt{}, err
		}
		receipt.ItemIDs = append(receipt.ItemIDs, candidateID)
	}
	return receipt, nil
}

func (s *Store) ListCandidates(ctx context.Context, principalID, sourceID, accountID, after string, limit int) (sourceapi.CandidatePage, error) {
	if _, err := readAccount(ctx, s.db, principalID, sourceID, accountID); err != nil {
		return sourceapi.CandidatePage{}, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT candidate_id, platform_item_id, kind, visibility, url, title, description,
			published_at_ms, metadata_json, received_at_ms
		FROM candidates
		WHERE principal_id = ? AND source_id = ? AND account_id = ? AND candidate_id > ?
		ORDER BY candidate_id LIMIT ?`, principalID, sourceID, accountID, after, limit+1)
	if err != nil {
		return sourceapi.CandidatePage{}, err
	}
	defer rows.Close()
	page := sourceapi.CandidatePage{Items: make([]sourceapi.Candidate, 0, limit)}
	for rows.Next() {
		var candidate sourceapi.Candidate
		var publishedAt sql.NullInt64
		var metadata string
		if err := rows.Scan(&candidate.CandidateID, &candidate.PlatformItemID, &candidate.Kind, &candidate.Visibility,
			&candidate.URL, &candidate.Title, &candidate.Description, &publishedAt,
			&metadata, &candidate.ReceivedAtMs); err != nil {
			return sourceapi.CandidatePage{}, err
		}
		if len(page.Items) == limit {
			page.NextCursor = page.Items[len(page.Items)-1].CandidateID
			break
		}
		if publishedAt.Valid {
			value := publishedAt.Int64
			candidate.PublishedAtMs = &value
		}
		candidate.Metadata = json.RawMessage(metadata)
		page.Items = append(page.Items, candidate)
	}
	if err := rows.Err(); err != nil {
		return sourceapi.CandidatePage{}, err
	}
	return page, nil
}

func (s *Store) IngestEvents(ctx context.Context, principalID, sourceID, accountID string, batch sourceapi.EventBatch, nowMs int64) (sourceapi.BatchReceipt, error) {
	return s.ingestEvents(ctx, principalID, sourceID, accountID, batch, 0, nowMs)
}

func (s *Store) IngestExtensionEventsForSession(ctx context.Context, principalID, sourceID, accountID string, sessionEpoch int64, batch sourceapi.EventBatch, nowMs int64) (sourceapi.BatchReceipt, error) {
	if sessionEpoch <= 0 {
		return sourceapi.BatchReceipt{}, sourceapi.Error(http.StatusBadRequest, "invalid_session_epoch", "extension event batch requires a positive session epoch")
	}
	return s.ingestEvents(ctx, principalID, sourceID, accountID, batch, sessionEpoch, nowMs)
}

func (s *Store) ingestEvents(ctx context.Context, principalID, sourceID, accountID string, batch sourceapi.EventBatch, sessionEpoch, nowMs int64) (sourceapi.BatchReceipt, error) {
	batch.Items = append([]sourceapi.EventInput(nil), batch.Items...)
	for i := range batch.Items {
		metadata, err := sourceapi.NormalizeJSONObject(batch.Items[i].Metadata)
		if err != nil {
			return sourceapi.BatchReceipt{}, sourceapi.Error(http.StatusBadRequest, "invalid_metadata", "event metadata must be a JSON object without credential fields")
		}
		batch.Items[i].Metadata = metadata
	}
	requestHash, err := fingerprint(batch)
	if err != nil {
		return sourceapi.BatchReceipt{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return sourceapi.BatchReceipt{}, err
	}
	defer tx.Rollback()
	if _, err := readAccount(ctx, tx, principalID, sourceID, accountID); err != nil {
		return sourceapi.BatchReceipt{}, err
	}
	if sessionEpoch > 0 {
		if err := requireCurrentBilibiliSession(ctx, tx, principalID, sourceID, accountID, sessionEpoch); err != nil {
			return sourceapi.BatchReceipt{}, err
		}
	}
	if receipt, found, err := readIdempotentReceipt(ctx, tx, principalID, sourceID, accountID, "events", batch.IdempotencyKey, requestHash); err != nil {
		return sourceapi.BatchReceipt{}, err
	} else if found {
		if err := tx.Commit(); err != nil {
			return sourceapi.BatchReceipt{}, err
		}
		receipt.Replayed = true
		return receipt, nil
	}
	if err := checkCapability(ctx, tx, sourceID, "event_types_json", batch.Items, func(item sourceapi.EventInput) string { return item.EventType }); err != nil {
		return sourceapi.BatchReceipt{}, err
	}

	receiptID, err := newID()
	if err != nil {
		return sourceapi.BatchReceipt{}, err
	}
	receipt := sourceapi.BatchReceipt{ReceiptID: receiptID, ItemIDs: make([]string, 0, len(batch.Items))}
	for _, item := range batch.Items {
		if item.OccurredAtMs <= 0 {
			return sourceapi.BatchReceipt{}, sourceapi.Error(http.StatusBadRequest, "invalid_timestamp", "occurredAtMs must be a positive Unix timestamp in milliseconds")
		}
		if item.CandidateID != "" {
			var exists int
			err := tx.QueryRowContext(ctx, `
				SELECT 1 FROM candidates WHERE principal_id = ? AND source_id = ? AND account_id = ? AND candidate_id = ?`,
				principalID, sourceID, accountID, item.CandidateID).Scan(&exists)
			if err == sql.ErrNoRows {
				return sourceapi.BatchReceipt{}, sourceapi.Error(http.StatusUnprocessableEntity, "candidate_not_found", "event candidateId is not registered for this account")
			}
			if err != nil {
				return sourceapi.BatchReceipt{}, err
			}
		}
		result, err := tx.ExecContext(ctx, `
			INSERT INTO source_events (
				principal_id, source_id, account_id, platform_event_id, event_id,
				candidate_id, event_type, occurred_at_ms, metadata_json, received_at_ms
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(principal_id, source_id, account_id, platform_event_id) DO NOTHING`,
			principalID, sourceID, accountID, item.PlatformEventID, sourceID+":"+item.PlatformEventID,
			nullableString(item.CandidateID), item.EventType, item.OccurredAtMs, string(item.Metadata), nowMs)
		if err != nil {
			return sourceapi.BatchReceipt{}, err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return sourceapi.BatchReceipt{}, err
		}
		if count == 1 {
			receipt.AcceptedCount++
		} else {
			var candidateID, eventType, metadata string
			var occurredAtMs int64
			if err := tx.QueryRowContext(ctx, `
				SELECT coalesce(candidate_id, ''), event_type, occurred_at_ms, metadata_json FROM source_events
				WHERE principal_id = ? AND source_id = ? AND account_id = ? AND platform_event_id = ?`,
				principalID, sourceID, accountID, item.PlatformEventID).Scan(&candidateID, &eventType, &occurredAtMs, &metadata); err != nil {
				return sourceapi.BatchReceipt{}, err
			}
			if candidateID != item.CandidateID || eventType != item.EventType ||
				occurredAtMs != item.OccurredAtMs || metadata != string(item.Metadata) {
				return sourceapi.BatchReceipt{}, sourceapi.Error(http.StatusConflict, "event_id_conflict", "platformEventId already identifies a different event")
			}
			receipt.DuplicateCount++
		}
		receipt.ItemIDs = append(receipt.ItemIDs, sourceID+":"+item.PlatformEventID)
	}
	if err := saveIdempotencyReceipt(ctx, tx, principalID, sourceID, accountID, "events", batch.IdempotencyKey, requestHash, receipt, nowMs); err != nil {
		return sourceapi.BatchReceipt{}, err
	}
	if err := appendStreamEvent(ctx, tx, principalID, sourceID, accountID, "source.events.accepted", receipt, nowMs); err != nil {
		return sourceapi.BatchReceipt{}, err
	}
	if err := tx.Commit(); err != nil {
		return sourceapi.BatchReceipt{}, err
	}
	return receipt, nil
}

func jsonUnmarshalLists(candidateTypes, eventTypes, taskTypes, operations string, candidates, events, tasks, ops *[]string) error {
	if err := json.Unmarshal([]byte(candidateTypes), candidates); err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(eventTypes), events); err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(taskTypes), tasks); err != nil {
		return err
	}
	return json.Unmarshal([]byte(operations), ops)
}

func nonNil(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

func checkCapability[T any](ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, sourceID, column string, items []T, value func(T) string) error {
	var encoded string
	switch column {
	case "candidate_types_json", "event_types_json", "task_types_json":
		query := `SELECT ` + column + ` FROM sources WHERE source_id = ?`
		if err := q.QueryRowContext(ctx, query, sourceID).Scan(&encoded); err != nil {
			if err == sql.ErrNoRows {
				return sourceapi.Error(http.StatusNotFound, "source_not_found", "source is not registered")
			}
			return err
		}
	default:
		return fmt.Errorf("unsupported capability column %q", column)
	}
	var supported []string
	if err := json.Unmarshal([]byte(encoded), &supported); err != nil {
		return err
	}
	set := make(map[string]struct{}, len(supported))
	for _, item := range supported {
		set[item] = struct{}{}
	}
	for _, item := range items {
		if _, ok := set[value(item)]; !ok {
			return sourceapi.Error(http.StatusUnprocessableEntity, "unsupported_capability", "item type is not declared by this source")
		}
	}
	return nil
}

func readIdempotentReceipt(ctx context.Context, tx *sql.Tx, principalID, sourceID, accountID, operation, key, requestHash string) (sourceapi.BatchReceipt, bool, error) {
	var storedHash, encoded string
	err := tx.QueryRowContext(ctx, `
		SELECT request_hash, receipt_json FROM idempotency_records
		WHERE principal_id = ? AND source_id = ? AND account_id = ? AND operation = ? AND idempotency_key = ?`,
		principalID, sourceID, accountID, operation, key).Scan(&storedHash, &encoded)
	if err == sql.ErrNoRows {
		return sourceapi.BatchReceipt{}, false, nil
	}
	if err != nil {
		return sourceapi.BatchReceipt{}, false, err
	}
	if storedHash != requestHash {
		return sourceapi.BatchReceipt{}, false, sourceapi.Error(http.StatusConflict, "idempotency_conflict", "idempotencyKey was already used with a different request")
	}
	var receipt sourceapi.BatchReceipt
	if err := json.Unmarshal([]byte(encoded), &receipt); err != nil {
		return sourceapi.BatchReceipt{}, false, err
	}
	return receipt, true, nil
}

func saveIdempotencyReceipt(ctx context.Context, tx *sql.Tx, principalID, sourceID, accountID, operation, key, requestHash string, receipt sourceapi.BatchReceipt, nowMs int64) error {
	encoded, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO idempotency_records (principal_id, source_id, account_id, operation, idempotency_key, request_hash, receipt_json, created_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		principalID, sourceID, accountID, operation, key, requestHash, string(encoded), nowMs)
	return err
}

func appendStreamEvent(ctx context.Context, tx *sql.Tx, principalID, sourceID, accountID, eventType string, data any, nowMs int64) error {
	encoded, err := json.Marshal(data)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO stream_events (principal_id, source_id, account_id, event_type, data_json, created_at_ms)
		VALUES (?, ?, ?, ?, ?, ?)`, principalID, sourceID, accountID, eventType, string(encoded), nowMs)
	return err
}
