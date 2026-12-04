CREATE TABLE learning_profiles (
    principal_id TEXT NOT NULL,
    source_id TEXT NOT NULL,
    account_id TEXT NOT NULL,
    source_cursor INTEGER NOT NULL CHECK (source_cursor >= 0),
    state_json TEXT NOT NULL CHECK (json_valid(state_json)),
    PRIMARY KEY (principal_id, source_id, account_id),
    FOREIGN KEY (principal_id, source_id, account_id)
        REFERENCES accounts(principal_id, source_id, account_id)
);

CREATE TABLE learning_evidence (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    principal_id TEXT NOT NULL,
    source_id TEXT NOT NULL,
    account_id TEXT NOT NULL,
    evidence_id TEXT NOT NULL,
    source_sequence INTEGER,
    candidate_id TEXT NOT NULL,
    kind TEXT NOT NULL,
    topics_json TEXT NOT NULL CHECK (json_valid(topics_json)),
    occurred_at_ms INTEGER NOT NULL,
    retracted_at_ms INTEGER NOT NULL DEFAULT 0,
    UNIQUE (principal_id, source_id, account_id, evidence_id),
    UNIQUE (principal_id, source_id, account_id, source_sequence),
    FOREIGN KEY (principal_id, source_id, account_id)
        REFERENCES accounts(principal_id, source_id, account_id)
);
CREATE INDEX learning_evidence_page_idx
    ON learning_evidence(principal_id, source_id, account_id, id);

CREATE TABLE recommendation_runs (
    id TEXT PRIMARY KEY,
    principal_id TEXT NOT NULL,
    source_id TEXT NOT NULL,
    account_id TEXT NOT NULL,
    run_json TEXT NOT NULL CHECK (json_valid(run_json)),
    request_key TEXT,
    created_at_ms INTEGER NOT NULL,
    UNIQUE (principal_id, source_id, account_id, request_key),
    FOREIGN KEY (principal_id, source_id, account_id)
        REFERENCES accounts(principal_id, source_id, account_id)
);
CREATE INDEX recommendation_runs_scope_idx
    ON recommendation_runs(principal_id, source_id, account_id, created_at_ms DESC, id DESC);

CREATE TABLE recommendation_entries (
    run_id TEXT NOT NULL REFERENCES recommendation_runs(id),
    rank INTEGER NOT NULL CHECK (rank > 0),
    candidate_source_id TEXT NOT NULL,
    candidate_account_id TEXT NOT NULL,
    candidate_id TEXT NOT NULL,
    entry_json TEXT NOT NULL CHECK (json_valid(entry_json)),
    impressed_at_ms INTEGER NOT NULL DEFAULT 0,
    feedback TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (run_id, rank),
    UNIQUE (run_id, candidate_id)
);
CREATE INDEX recommendation_impressions_idx
    ON recommendation_entries(candidate_source_id, candidate_account_id, impressed_at_ms)
    WHERE impressed_at_ms > 0;
