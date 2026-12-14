package sqlite

import (
	"context"
	"database/sql"
	"errors"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	rec "github.com/CKopoer/BiliSail/backend/internal/recommendation"
)

func (t learningTx) FeedbackLearning(ctx context.Context, scope profile.Scope) (rec.FeedbackLearningState, error) {
	var state rec.FeedbackLearningState
	err := t.tx.QueryRowContext(ctx, `SELECT cursor,last_learned_at_ms FROM feedback_learning
 WHERE principal_id=? AND source_id=? AND account_id=?`, scope.Principal, scope.Source, scope.Account).Scan(&state.Cursor, &state.LastLearnedAtMs)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return state, err
}

func (t learningTx) SaveFeedbackLearning(ctx context.Context, scope profile.Scope, state rec.FeedbackLearningState) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO feedback_learning(principal_id,source_id,account_id,cursor,last_learned_at_ms)
 VALUES(?,?,?,?,?) ON CONFLICT(principal_id,source_id,account_id)
 DO UPDATE SET cursor=excluded.cursor,last_learned_at_ms=excluded.last_learned_at_ms`,
		scope.Principal, scope.Source, scope.Account, state.Cursor, state.LastLearnedAtMs)
	return err
}
