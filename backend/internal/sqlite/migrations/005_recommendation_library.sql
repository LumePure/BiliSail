CREATE TABLE recommendation_saved (
    principal_id TEXT NOT NULL,
    source_id TEXT NOT NULL,
    account_id TEXT NOT NULL,
    collection TEXT NOT NULL CHECK (collection IN ('favorite','watch-later')),
    candidate_id TEXT NOT NULL,
    candidate_json TEXT NOT NULL CHECK (json_valid(candidate_json)),
    saved_at_ms INTEGER NOT NULL,
    removed_at_ms INTEGER NOT NULL DEFAULT 0,
    native_action TEXT NOT NULL DEFAULT '' CHECK (native_action IN ('','add','remove')),
    native_status TEXT NOT NULL DEFAULT '' CHECK (native_status IN ('','succeeded','failed','unknown')),
    native_at_ms INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (principal_id,source_id,account_id,collection,candidate_id),
    FOREIGN KEY (principal_id,source_id,account_id)
        REFERENCES accounts(principal_id,source_id,account_id)
);
CREATE INDEX recommendation_saved_time ON recommendation_saved(
    principal_id,source_id,account_id,collection,removed_at_ms,saved_at_ms DESC
);

ALTER TABLE recommendation_entries ADD COLUMN opened_at_ms INTEGER NOT NULL DEFAULT 0;
ALTER TABLE recommendation_entries ADD COLUMN feedback_at_ms INTEGER NOT NULL DEFAULT 0;
UPDATE recommendation_entries AS e SET
    opened_at_ms = COALESCE((
        SELECT MAX(f.occurred_at_ms) FROM learning_evidence AS f
        JOIN recommendation_runs AS r ON r.id=e.run_id AND r.principal_id=f.principal_id
        WHERE f.source_id=e.candidate_source_id AND f.account_id=e.candidate_account_id
            AND f.kind='click' AND f.evidence_id GLOB ('rec/feedback/'||e.run_id||'/'||e.rank||'/*')
    ), 0),
    feedback_at_ms = CASE WHEN e.feedback <> '' THEN COALESCE((
        SELECT MAX(f.occurred_at_ms) FROM learning_evidence AS f
        JOIN recommendation_runs AS r ON r.id=e.run_id AND r.principal_id=f.principal_id
        WHERE f.source_id=e.candidate_source_id AND f.account_id=e.candidate_account_id
            AND f.retracted_at_ms=0 AND f.kind=e.feedback
            AND f.evidence_id GLOB ('rec/feedback/'||e.run_id||'/'||e.rank||'/*')
    ), 0) ELSE 0 END;
