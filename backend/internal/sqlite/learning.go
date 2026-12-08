package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	rec "github.com/CKopoer/BiliSail/backend/internal/recommendation"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

type learningTx struct{ tx *sql.Tx }

func (s *Store) LearningTx(ctx context.Context, fn func(rec.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(learningTx{tx}); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) SourceCandidate(ctx context.Context, scope profile.Scope, id string) (sourceapi.Candidate, error) {
	var c sourceapi.Candidate
	var metadata string
	err := s.db.QueryRowContext(ctx, `
 SELECT candidate_id, platform_item_id, kind, visibility, url, title, description,
        published_at_ms, metadata_json, received_at_ms
 FROM candidates WHERE principal_id=? AND source_id=? AND account_id=? AND candidate_id=?`,
		scope.Principal, scope.Source, scope.Account, id).Scan(&c.CandidateID, &c.PlatformItemID, &c.Kind,
		&c.Visibility, &c.URL, &c.Title, &c.Description, &c.PublishedAtMs, &metadata, &c.ReceivedAtMs)
	if errors.Is(err, sql.ErrNoRows) {
		return c, sourceapi.Error(404, "candidate_not_found", "candidate was not found in this account")
	}
	c.Metadata = json.RawMessage(metadata)
	return c, err
}

// BilibiliFollowing lists dated records from the account's follow inventory.
// Their timestamps describe when the follow started, not when it was imported.
func (s *Store) BilibiliFollowing(ctx context.Context, scope profile.Scope, includePrivate bool) ([]sourceapi.Candidate, error) {
	rows, err := s.db.QueryContext(ctx, `
 SELECT title, description, metadata_json FROM candidates
 WHERE principal_id=? AND source_id='bilibili' AND account_id=? AND kind='creator'
   AND json_type(metadata_json, '$.followedAtMs') = 'integer'
   AND (? OR visibility = 'public')
 ORDER BY json_extract(metadata_json, '$.followedAtMs') DESC, candidate_id
 LIMIT 50`, scope.Principal, scope.Account, includePrivate)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []sourceapi.Candidate
	for rows.Next() {
		var item sourceapi.Candidate
		var raw string
		if err := rows.Scan(&item.Title, &item.Description, &raw); err != nil {
			return nil, err
		}
		item.Metadata = json.RawMessage(raw)
		items = append(items, item)
	}
	return items, rows.Err()
}

func (t learningTx) LoadProfile(ctx context.Context, s profile.Scope) (profile.State, int64, error) {
	var state profile.State
	var cursor int64
	var raw string
	err := t.tx.QueryRowContext(ctx, `
 SELECT state_json, source_cursor FROM learning_profiles
 WHERE principal_id=? AND source_id=? AND account_id=?`,
		s.Principal, s.Source, s.Account).Scan(&raw, &cursor)
	if errors.Is(err, sql.ErrNoRows) {
		return state, 0, nil
	}
	if err != nil {
		return state, 0, err
	}
	err = json.Unmarshal([]byte(raw), &state)
	return state, cursor, err
}
func (t learningTx) SaveProfile(ctx context.Context, s profile.Scope, state profile.State, cursor int64) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(ctx, `
 INSERT INTO learning_profiles(principal_id,source_id,account_id,source_cursor,state_json)
 VALUES(?,?,?,?,?) ON CONFLICT(principal_id,source_id,account_id)
 DO UPDATE SET source_cursor=excluded.source_cursor,state_json=excluded.state_json`,
		s.Principal, s.Source, s.Account, cursor, string(raw))
	return err
}

func (t learningTx) SourceReplay(ctx context.Context, s profile.Scope) (after, through int64, err error) {
	err = t.tx.QueryRowContext(ctx, `
 SELECT replay_cursor,replay_through FROM learning_profiles
 WHERE principal_id=? AND source_id=? AND account_id=?`, s.Principal, s.Source, s.Account).Scan(&after, &through)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return after, through, err
}

func (t learningTx) SaveSourceReplay(ctx context.Context, s profile.Scope, after int64) error {
	_, err := t.tx.ExecContext(ctx, `
 UPDATE learning_profiles SET replay_cursor=? WHERE principal_id=? AND source_id=? AND account_id=?`,
		after, s.Principal, s.Source, s.Account)
	return err
}

func (t learningTx) AppendEvent(ctx context.Context, s profile.Scope, e profile.Evidence) error {
	topics, err := json.Marshal(e.Topics)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(ctx, `
 INSERT INTO learning_evidence(principal_id,source_id,account_id,evidence_id,source_sequence,candidate_id,kind,topics_json,occurred_at_ms,
                               source_occurred_at_ms,source_action_domain)
 VALUES(?,?,?,?,?,?,?,?,?,?,?)
 ON CONFLICT(principal_id,source_id,account_id,source_sequence) DO UPDATE SET
   candidate_id=excluded.candidate_id,
   topics_json=CASE WHEN learning_evidence.candidate_id='' AND excluded.candidate_id<>''
                      AND coalesce(json_array_length(learning_evidence.topics_json),0)=0
                   THEN excluded.topics_json ELSE learning_evidence.topics_json END,
   source_occurred_at_ms=excluded.source_occurred_at_ms,
   source_action_domain=excluded.source_action_domain`,
		s.Principal, s.Source, s.Account, e.ID, e.Sequence, e.CandidateID, e.Kind, string(topics), e.AtMs,
		e.SourceOccurredAtMs, e.SourceActionDomain)
	return err
}
func (t learningTx) RetractEvent(ctx context.Context, s profile.Scope, seq, now int64) error {
	result, err := t.tx.ExecContext(ctx, `
 UPDATE learning_evidence SET retracted_at_ms=CASE WHEN retracted_at_ms=0 THEN ? ELSE retracted_at_ms END
 WHERE principal_id=? AND source_id=? AND account_id=? AND source_sequence=?`,
		now, s.Principal, s.Source, s.Account, seq)
	return found(result, err, "evidence_not_found", "source evidence was not found")
}
func (t learningTx) Evidence(ctx context.Context, s profile.Scope, after int64, limit int) ([]profile.Evidence, error) {
	// This ledger cursor is independent of the source-event cursor.
	rows, err := t.tx.QueryContext(ctx, `
 SELECT id,evidence_id,coalesce(source_sequence,0),candidate_id,kind,topics_json,occurred_at_ms,retracted_at_ms,
        source_occurred_at_ms,source_action_domain
 FROM learning_evidence WHERE principal_id=? AND source_id=? AND account_id=? AND id>?
 ORDER BY id LIMIT ?`, s.Principal, s.Source, s.Account, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]profile.Evidence, 0)
	for rows.Next() {
		var e profile.Evidence
		var topics string
		if err := rows.Scan(&e.LedgerID, &e.ID, &e.Sequence, &e.CandidateID, &e.Kind, &topics, &e.AtMs, &e.RetractedAtMs,
			&e.SourceOccurredAtMs, &e.SourceActionDomain); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(topics), &e.Topics); err != nil {
			return nil, err
		}
		items = append(items, e)
	}
	return items, rows.Err()
}

func (t learningTx) RecentImpressions(ctx context.Context, s profile.Scope, except string, since int64) (map[string]bool, error) {
	rows, err := t.tx.QueryContext(ctx, `
 SELECT DISTINCT e.candidate_id FROM recommendation_entries e JOIN recommendation_runs r ON e.run_id=r.id
 WHERE r.principal_id=? AND e.candidate_source_id=? AND e.candidate_account_id=?
   AND e.impressed_at_ms>0 AND e.impressed_at_ms>=? AND r.id<>?`, s.Principal, s.Source, s.Account, since, except)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := make(map[string]bool)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids[id] = true
	}
	return ids, rows.Err()
}
func (t learningTx) InsertRun(ctx context.Context, s profile.Scope, key string, run rec.Run, entries []rec.Entry) error {
	raw, err := json.Marshal(run)
	if err != nil {
		return err
	}
	if _, err = t.tx.ExecContext(ctx, `
 INSERT INTO recommendation_runs(id,principal_id,source_id,account_id,created_at_ms,run_json,request_key)
 VALUES(?,?,?,?,?,?,nullif(?,''))`, run.ID, s.Principal, s.Source, s.Account, run.CreatedAtMs, string(raw), key); err != nil {
		return err
	}
	stmt, err := t.tx.PrepareContext(ctx, `
 INSERT INTO recommendation_entries(run_id,rank,candidate_source_id,candidate_account_id,candidate_id,entry_json)
 VALUES(?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, e := range entries {
		raw, err := json.Marshal(e)
		if err != nil {
			return err
		}
		if _, err = stmt.ExecContext(ctx, run.ID, e.Rank, e.Account.Source, e.Account.Account, e.Candidate.CandidateID, string(raw)); err != nil {
			return err
		}
	}
	return nil
}
func (t learningTx) RunForRequest(ctx context.Context, s profile.Scope, key string) (rec.Run, bool, error) {
	var run rec.Run
	if key == "" {
		return run, false, nil
	}
	var raw string
	err := t.tx.QueryRowContext(ctx, `
	SELECT run_json FROM recommendation_runs WHERE principal_id=? AND source_id=? AND account_id=? AND request_key=?`,
		s.Principal, s.Source, s.Account, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return run, false, nil
	}
	if err != nil {
		return run, false, err
	}
	err = json.Unmarshal([]byte(raw), &run)
	return run, true, err
}
func (t learningTx) RecommendationRun(ctx context.Context, s profile.Scope, id string) (rec.Run, error) {
	var run rec.Run
	var raw string
	err := t.tx.QueryRowContext(ctx, `
 SELECT run_json FROM recommendation_runs WHERE principal_id=? AND source_id=? AND account_id=? AND id=?`,
		s.Principal, s.Source, s.Account, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return run, sourceapi.Error(404, "run_not_found", "recommendation run was not found")
	}
	if err != nil {
		return run, err
	}
	err = json.Unmarshal([]byte(raw), &run)
	return run, err
}
func (t learningTx) RecommendationRuns(ctx context.Context, s profile.Scope, before string, limit int) ([]rec.Run, error) {
	var created int64
	if before != "" {
		run, err := t.RecommendationRun(ctx, s, before)
		if err != nil {
			return nil, err
		}
		created = run.CreatedAtMs
	}
	rows, err := t.tx.QueryContext(ctx, `
 SELECT run_json FROM recommendation_runs WHERE principal_id=? AND source_id=? AND account_id=?
   AND (?='' OR (created_at_ms,id)<(?,?))
 ORDER BY created_at_ms DESC,id DESC LIMIT ?`,
		s.Principal, s.Source, s.Account, before, created, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]rec.Run, 0)
	for rows.Next() {
		var raw string
		var run rec.Run
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &run); err != nil {
			return nil, err
		}
		items = append(items, run)
	}
	return items, rows.Err()
}
func (t learningTx) Entries(ctx context.Context, s profile.Scope, run string, after, limit int) ([]rec.Entry, error) {
	rows, err := t.tx.QueryContext(ctx, `
 SELECT e.entry_json,e.impressed_at_ms,e.opened_at_ms,e.feedback FROM recommendation_entries e
 JOIN recommendation_runs r ON e.run_id=r.id
 WHERE r.principal_id=? AND r.source_id=? AND r.account_id=? AND r.id=? AND e.rank>?
 ORDER BY e.rank LIMIT ?`, s.Principal, s.Source, s.Account, run, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]rec.Entry, 0)
	for rows.Next() {
		var raw, feedback string
		var at, opened int64
		var e rec.Entry
		if err := rows.Scan(&raw, &at, &opened, &feedback); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &e); err != nil {
			return nil, err
		}
		e.ImpressedAtMs, e.OpenedAtMs, e.Feedback = at, opened, feedback
		items = append(items, e)
	}
	return items, rows.Err()
}
func (t learningTx) Impress(ctx context.Context, s profile.Scope, run string, rank int, now int64) error {
	result, err := t.tx.ExecContext(ctx, `
 UPDATE recommendation_entries SET impressed_at_ms=CASE WHEN impressed_at_ms=0 THEN ? ELSE impressed_at_ms END
 WHERE rank=? AND run_id=(SELECT id FROM recommendation_runs WHERE principal_id=? AND source_id=? AND account_id=? AND id=?)`,
		now, rank, s.Principal, s.Source, s.Account, run)
	return found(result, err, "entry_not_found", "recommendation rank was not found")
}
func (t learningTx) RecordFeedback(ctx context.Context, s profile.Scope, run string, rank int, e profile.Evidence) error {
	candidateScope := s
	var old string
	err := t.tx.QueryRowContext(ctx, `
 SELECT e.candidate_source_id,e.candidate_account_id,e.feedback FROM recommendation_entries e
 JOIN recommendation_runs r ON r.id=e.run_id
 WHERE r.principal_id=? AND r.source_id=? AND r.account_id=? AND r.id=? AND e.rank=?`,
		s.Principal, s.Source, s.Account, run, rank).Scan(&candidateScope.Source, &candidateScope.Account, &old)
	if err != nil {
		return err
	}
	if old == e.Kind {
		return nil
	}
	if old != "" {
		_, err = t.tx.ExecContext(ctx, `
  UPDATE learning_evidence SET retracted_at_ms=?
  WHERE principal_id=? AND source_id=? AND account_id=? AND evidence_id LIKE ? AND retracted_at_ms=0`,
			e.AtMs, candidateScope.Principal, candidateScope.Source, candidateScope.Account, fmt.Sprintf("rec/feedback/%s/%d/%%", run, rank))
		if err != nil {
			return err
		}
	}
	if e.Kind != "" {
		revision, err := newID()
		if err != nil {
			return err
		}
		topics, err := json.Marshal(e.Topics)
		if err != nil {
			return err
		}
		_, err = t.tx.ExecContext(ctx, `
  INSERT INTO learning_evidence(principal_id,source_id,account_id,evidence_id,candidate_id,kind,topics_json,occurred_at_ms)
  VALUES(?,?,?,?,?,?,?,?)`, candidateScope.Principal, candidateScope.Source, candidateScope.Account,
			fmt.Sprintf("rec/feedback/%s/%d/%s", run, rank, revision), e.CandidateID, e.Kind, string(topics), e.AtMs)
		if err != nil {
			return err
		}
	}
	_, err = t.tx.ExecContext(ctx, `
 UPDATE recommendation_entries SET feedback=?, feedback_at_ms=?,
 opened_at_ms=CASE WHEN ?='click' THEN MAX(opened_at_ms,?) ELSE opened_at_ms END
 WHERE run_id=? AND rank=?`, e.Kind, e.AtMs, e.Kind, e.AtMs, run, rank)
	return err
}

func found(result sql.Result, err error, code, message string) error {
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count == 0 {
		return sourceapi.Error(404, code, message)
	}
	return err
}
