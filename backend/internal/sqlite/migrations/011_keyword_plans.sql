CREATE TABLE keyword_plans (
    principal_id TEXT NOT NULL,
    source_id TEXT NOT NULL,
    account_id TEXT NOT NULL,
    plan_json TEXT NOT NULL CHECK (json_valid(plan_json)),
    PRIMARY KEY (principal_id, source_id, account_id),
    FOREIGN KEY (principal_id, source_id, account_id)
        REFERENCES accounts(principal_id, source_id, account_id) ON DELETE CASCADE
);
