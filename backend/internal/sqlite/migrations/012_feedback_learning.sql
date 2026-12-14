CREATE TABLE feedback_learning (
    principal_id TEXT NOT NULL,
    source_id TEXT NOT NULL,
    account_id TEXT NOT NULL,
    cursor INTEGER NOT NULL DEFAULT 0 CHECK (cursor >= 0),
    last_learned_at_ms INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (principal_id, source_id, account_id),
    FOREIGN KEY (principal_id, source_id, account_id)
        REFERENCES accounts(principal_id, source_id, account_id)
);
