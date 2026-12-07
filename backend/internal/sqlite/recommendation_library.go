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

const savedColumns = "collection,candidate_json,saved_at_ms,removed_at_ms,native_action,native_status,native_at_ms"

func scanSaved(row interface{ Scan(...any) error }) (rec.SavedItem, error) {
	var item rec.SavedItem
	var raw string
	err := row.Scan(&item.Collection, &raw, &item.SavedAtMs, &item.RemovedAtMs, &item.NativeAction, &item.NativeStatus, &item.NativeAtMs)
	if errors.Is(err, sql.ErrNoRows) {
		return item, sourceapi.Error(404, "saved_item_not_found", "this account has not saved the item")
	}
	if err != nil {
		return item, err
	}
	err = json.Unmarshal([]byte(raw), &item.Candidate)
	return item, err
}

func (t learningTx) SavedItems(ctx context.Context, scope profile.Scope, collection string, cursor rec.LibraryCursor, cutoff int64, limit int) ([]rec.SavedItem, error) {
	rows, err := t.tx.QueryContext(ctx, `
 WITH page AS (
   SELECT `+savedColumns+`,
       CASE WHEN ?='removed' THEN removed_at_ms ELSE saved_at_ms END AS at_ms,
       collection||'/'||candidate_id AS item_key
   FROM recommendation_saved WHERE principal_id=? AND source_id=? AND account_id=?
     AND ((collection=? AND removed_at_ms=0) OR (?='removed' AND removed_at_ms>0 AND removed_at_ms>=?))
 )
 SELECT `+savedColumns+` FROM page
 WHERE ?=0 OR (at_ms,item_key)<(?,?)
 ORDER BY at_ms DESC,item_key DESC LIMIT ?`,
		collection, scope.Principal, scope.Source, scope.Account, collection, collection, cutoff,
		cursor.AtMs, cursor.AtMs, cursor.Key, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]rec.SavedItem, 0)
	for rows.Next() {
		item, err := scanSaved(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (t learningTx) ChangeSaved(ctx context.Context, scope profile.Scope, collection, id string, candidate sourceapi.Candidate, change rec.SavedChange, now int64) (rec.SavedItem, error) {
	key := []any{scope.Principal, scope.Source, scope.Account, collection, id}
	const match = " WHERE principal_id=? AND source_id=? AND account_id=? AND collection=? AND candidate_id=?"
	const returning = " RETURNING " + savedColumns
	switch change.Action {
	case "save":
		if candidate.CandidateID == "" {
			// A restored item already owns its snapshot, even after a pool refresh.
			return scanSaved(t.tx.QueryRowContext(ctx, `
 UPDATE recommendation_saved SET saved_at_ms=CASE WHEN removed_at_ms>0 THEN ? ELSE saved_at_ms END, removed_at_ms=0`+
				match+returning, append([]any{now}, key...)...))
		}
		raw, err := json.Marshal(candidate)
		if err != nil {
			return rec.SavedItem{}, err
		}
		return scanSaved(t.tx.QueryRowContext(ctx, `
 INSERT INTO recommendation_saved(principal_id,source_id,account_id,collection,candidate_id,candidate_json,saved_at_ms)
 VALUES(?,?,?,?,?,?,?) ON CONFLICT(principal_id,source_id,account_id,collection,candidate_id)
 DO UPDATE SET saved_at_ms=CASE WHEN removed_at_ms>0 THEN excluded.saved_at_ms ELSE saved_at_ms END,removed_at_ms=0`+returning,
			append(key, string(raw), now)...))
	case "remove":
		return scanSaved(t.tx.QueryRowContext(ctx, `
 UPDATE recommendation_saved SET removed_at_ms=CASE WHEN removed_at_ms=0 THEN ? ELSE removed_at_ms END`+
			match+returning, append([]any{now}, key...)...))
	case "native":
		return scanSaved(t.tx.QueryRowContext(ctx, `
 UPDATE recommendation_saved SET native_action=?,native_status=?,native_at_ms=?`+
			match+returning, append([]any{change.NativeAction, change.NativeStatus, now}, key...)...))
	default:
		return rec.SavedItem{}, sourceapi.Error(400, "invalid_native_status", "unknown library operation")
	}
}

func (t learningTx) MarkOpen(ctx context.Context, scope profile.Scope, run string, rank int, now int64) error {
	result, err := t.tx.ExecContext(ctx, `
 UPDATE recommendation_entries SET opened_at_ms=MAX(opened_at_ms,?)
 WHERE rank=? AND run_id=(SELECT id FROM recommendation_runs WHERE principal_id=? AND source_id=? AND account_id=? AND id=?)`,
		now, rank, scope.Principal, scope.Source, scope.Account, run)
	return found(result, err, "entry_not_found", "recommendation rank was not found")
}

func (t learningTx) LibraryHistory(ctx context.Context, scope profile.Scope, group string, cursor rec.LibraryCursor, cutoff int64, limit int) ([]rec.HistoryItem, error) {
	rows, err := t.tx.QueryContext(ctx, `
 WITH scoped AS (
   SELECT e.*, MAX(e.opened_at_ms) OVER (PARTITION BY e.candidate_id) AS latest_open
   FROM recommendation_entries AS e JOIN recommendation_runs AS r ON r.id=e.run_id
   WHERE r.principal_id=? AND r.source_id=? AND r.account_id=?
       AND e.candidate_source_id=r.source_id AND e.candidate_account_id=r.account_id
       AND (e.opened_at_ms>=? OR e.impressed_at_ms>=? OR e.feedback_at_ms>=?)
 ), filtered AS (
   SELECT *, CASE ?
       WHEN 'opened' THEN opened_at_ms
       WHEN 'shown' THEN impressed_at_ms ELSE feedback_at_ms END AS at_ms
   FROM scoped
   WHERE (?='opened' AND opened_at_ms>=?)
      OR (?='shown' AND impressed_at_ms>=? AND latest_open<?)
      OR (?='dismissed' AND feedback_at_ms>=? AND feedback IN ('dislike','hide'))
 ), latest AS (
   SELECT *, ROW_NUMBER() OVER (PARTITION BY candidate_id ORDER BY at_ms DESC,run_id DESC,rank DESC) AS position
   FROM filtered
 )
 SELECT run_id,entry_json,at_ms,impressed_at_ms,opened_at_ms,feedback
 FROM latest WHERE position=1 AND (?=0 OR (at_ms,candidate_id)<(?,?))
 ORDER BY at_ms DESC,candidate_id DESC LIMIT ?`,
		scope.Principal, scope.Source, scope.Account, cutoff, cutoff, cutoff,
		group, group, cutoff, group, cutoff, cutoff, group, cutoff,
		cursor.AtMs, cursor.AtMs, cursor.Key, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]rec.HistoryItem, 0)
	for rows.Next() {
		var item rec.HistoryItem
		var raw, feedback string
		var impressed, opened int64
		if err := rows.Scan(&item.RunID, &raw, &item.AtMs, &impressed, &opened, &feedback); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &item.Entry); err != nil {
			return nil, err
		}
		item.ImpressedAtMs, item.OpenedAtMs, item.Feedback = impressed, opened, feedback
		items = append(items, item)
	}
	return items, rows.Err()
}
