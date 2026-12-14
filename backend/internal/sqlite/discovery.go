package sqlite

import (
	"context"
	"encoding/json"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	rec "github.com/CKopoer/BiliSail/backend/internal/recommendation"
)

func (t learningTx) DiscoveryAssessments(ctx context.Context, scope profile.Scope, modelKey string) (map[string]rec.CachedDiscoveryAssessment, error) {
	rows, err := t.tx.QueryContext(ctx, `
SELECT candidate_id, content_key, assessment_json FROM discovery_assessments
WHERE principal_id=? AND source_id=? AND account_id=? AND model_key=?`,
		scope.Principal, scope.Source, scope.Account, modelKey)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]rec.CachedDiscoveryAssessment)
	for rows.Next() {
		var id string
		var raw []byte
		var entry rec.CachedDiscoveryAssessment
		if err := rows.Scan(&id, &entry.ContentKey, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &entry.Assessment); err != nil {
			return nil, err
		}
		result[id] = entry
	}
	return result, rows.Err()
}

func (t learningTx) SaveDiscoveryAssessments(ctx context.Context, scope profile.Scope, modelKey string, entries map[string]rec.CachedDiscoveryAssessment) error {
	stmt, err := t.tx.PrepareContext(ctx, `
INSERT INTO discovery_assessments (principal_id, source_id, account_id, candidate_id, model_key, content_key, assessment_json)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (principal_id, source_id, account_id, candidate_id) DO UPDATE SET
 model_key = excluded.model_key, content_key = excluded.content_key, assessment_json = excluded.assessment_json`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for id, entry := range entries {
		raw, err := json.Marshal(entry.Assessment)
		if err != nil {
			return err
		}
		if _, err := stmt.ExecContext(ctx, scope.Principal, scope.Source, scope.Account, id, modelKey, entry.ContentKey, string(raw)); err != nil {
			return err
		}
	}
	return nil
}
