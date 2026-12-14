package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	rec "github.com/CKopoer/BiliSail/backend/internal/recommendation"
)

func (t learningTx) LoadKeywordPlan(ctx context.Context, scope profile.Scope) (rec.KeywordPlanCache, bool, error) {
	var result rec.KeywordPlanCache
	var raw string
	err := t.tx.QueryRowContext(ctx, `SELECT plan_json FROM keyword_plans
WHERE principal_id=? AND source_id=? AND account_id=?`, scope.Principal, scope.Source, scope.Account).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return result, false, nil
	}
	if err != nil {
		return result, false, err
	}
	err = json.Unmarshal([]byte(raw), &result)
	return result, err == nil, err
}

func (t learningTx) SaveKeywordPlan(ctx context.Context, scope profile.Scope, plan rec.KeywordPlanCache) error {
	raw, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(ctx, `INSERT INTO keyword_plans(principal_id, source_id, account_id, plan_json)
VALUES(?,?,?,?) ON CONFLICT(principal_id, source_id, account_id) DO UPDATE SET plan_json=excluded.plan_json`,
		scope.Principal, scope.Source, scope.Account, string(raw))
	return err
}
