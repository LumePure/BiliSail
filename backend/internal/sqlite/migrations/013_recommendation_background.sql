CREATE TABLE recommendation_background (
    principal_id TEXT NOT NULL,
    source_id TEXT NOT NULL,
    account_id TEXT NOT NULL,
    active INTEGER NOT NULL DEFAULT 1,
    status_json TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(status_json)),
    activated_at_ms INTEGER NOT NULL,
    PRIMARY KEY (principal_id, source_id, account_id),
    FOREIGN KEY (principal_id, source_id, account_id)
        REFERENCES accounts(principal_id, source_id, account_id)
);
