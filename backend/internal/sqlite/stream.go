package sqlite

import (
	"context"
	"encoding/json"

	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

func (s *Store) ListStreamEvents(ctx context.Context, principalID, sourceID, accountID string, afterID int64, limit int) ([]sourceapi.StreamEvent, error) {
	if _, err := readAccount(ctx, s.db, principalID, sourceID, accountID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, source_id, account_id, event_type, data_json, created_at_ms
		FROM stream_events
		WHERE principal_id = ? AND source_id = ? AND account_id = ? AND id > ?
		ORDER BY id LIMIT ?`, principalID, sourceID, accountID, afterID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := make([]sourceapi.StreamEvent, 0, limit)
	for rows.Next() {
		var event sourceapi.StreamEvent
		var data string
		if err := rows.Scan(&event.ID, &event.SourceID, &event.AccountID, &event.EventType, &data, &event.CreatedAtMs); err != nil {
			return nil, err
		}
		event.Data = json.RawMessage(data)
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return events, nil
}

func (s *Store) ListEvents(ctx context.Context, principalID, sourceID, accountID string, afterID int64, limit int) (sourceapi.EventPage, error) {
	if _, err := readAccount(ctx, s.db, principalID, sourceID, accountID); err != nil {
		return sourceapi.EventPage{}, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT sequence, event_id, platform_event_id, coalesce(candidate_id, ''), event_type,
			occurred_at_ms, metadata_json, received_at_ms FROM source_events
		WHERE principal_id = ? AND source_id = ? AND account_id = ? AND sequence > ?
		ORDER BY sequence LIMIT ?`, principalID, sourceID, accountID, afterID, limit)
	if err != nil {
		return sourceapi.EventPage{}, err
	}
	defer rows.Close()
	page := sourceapi.EventPage{Items: make([]sourceapi.Event, 0, limit), NextCursor: afterID}
	for rows.Next() {
		var event sourceapi.Event
		var metadata string
		if err := rows.Scan(&event.Sequence, &event.EventID, &event.PlatformEventID, &event.CandidateID,
			&event.EventType, &event.OccurredAtMs, &metadata, &event.ReceivedAtMs); err != nil {
			return sourceapi.EventPage{}, err
		}
		event.Metadata = json.RawMessage(metadata)
		page.Items = append(page.Items, event)
		page.NextCursor = event.Sequence
	}
	return page, rows.Err()
}
