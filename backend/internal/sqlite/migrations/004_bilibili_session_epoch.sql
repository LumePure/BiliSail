ALTER TABLE task_attempts ADD COLUMN session_epoch INTEGER;

CREATE TABLE bilibili_browser_sessions (
    principal_id TEXT NOT NULL,
    source_id TEXT NOT NULL,
    account_id TEXT NOT NULL,
    session_epoch INTEGER NOT NULL CHECK (session_epoch > 0),
    platform_mid TEXT NOT NULL,
    updated_at_ms INTEGER NOT NULL,
    PRIMARY KEY (principal_id, source_id, account_id),
    FOREIGN KEY (principal_id, source_id, account_id)
        REFERENCES accounts(principal_id, source_id, account_id) ON DELETE RESTRICT
);
