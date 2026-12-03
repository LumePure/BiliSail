CREATE TABLE sources (
    source_id TEXT PRIMARY KEY,
    owner_principal_id TEXT NOT NULL,
    source_version TEXT NOT NULL,
    candidate_types_json TEXT NOT NULL CHECK (json_valid(candidate_types_json)),
    event_types_json TEXT NOT NULL CHECK (json_valid(event_types_json)),
    task_types_json TEXT NOT NULL CHECK (json_valid(task_types_json)),
    operations_json TEXT NOT NULL CHECK (json_valid(operations_json)),
    updated_at_ms INTEGER NOT NULL
);

CREATE TABLE accounts (
    principal_id TEXT NOT NULL,
    source_id TEXT NOT NULL REFERENCES sources(source_id) ON DELETE RESTRICT,
    account_id TEXT NOT NULL,
    platform_account_id TEXT NOT NULL,
    display_name TEXT NOT NULL DEFAULT '',
    created_at_ms INTEGER NOT NULL,
    updated_at_ms INTEGER NOT NULL,
    PRIMARY KEY (principal_id, source_id, account_id),
    UNIQUE (principal_id, source_id, platform_account_id)
);

CREATE TABLE candidates (
    principal_id TEXT NOT NULL,
    source_id TEXT NOT NULL,
    account_id TEXT NOT NULL,
    candidate_id TEXT NOT NULL,
    platform_item_id TEXT NOT NULL,
    kind TEXT NOT NULL,
    visibility TEXT NOT NULL CHECK (visibility IN ('public', 'private')),
    url TEXT NOT NULL,
    title TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    published_at_ms INTEGER,
    metadata_json TEXT NOT NULL CHECK (json_valid(metadata_json)),
    received_at_ms INTEGER NOT NULL,
    PRIMARY KEY (principal_id, source_id, account_id, candidate_id),
    FOREIGN KEY (principal_id, source_id, account_id)
        REFERENCES accounts(principal_id, source_id, account_id) ON DELETE RESTRICT
);

CREATE TABLE source_events (
    sequence INTEGER PRIMARY KEY AUTOINCREMENT,
    principal_id TEXT NOT NULL,
    source_id TEXT NOT NULL,
    account_id TEXT NOT NULL,
    platform_event_id TEXT NOT NULL,
    event_id TEXT NOT NULL,
    candidate_id TEXT,
    event_type TEXT NOT NULL,
    occurred_at_ms INTEGER NOT NULL,
    metadata_json TEXT NOT NULL CHECK (json_valid(metadata_json)),
    received_at_ms INTEGER NOT NULL,
    UNIQUE (principal_id, source_id, account_id, platform_event_id),
    FOREIGN KEY (principal_id, source_id, account_id)
        REFERENCES accounts(principal_id, source_id, account_id) ON DELETE RESTRICT,
    FOREIGN KEY (principal_id, source_id, account_id, candidate_id)
        REFERENCES candidates(principal_id, source_id, account_id, candidate_id) ON DELETE RESTRICT
);

CREATE INDEX source_events_page_idx ON source_events (principal_id, source_id, account_id, sequence);

CREATE TABLE idempotency_records (
    principal_id TEXT NOT NULL,
    source_id TEXT NOT NULL,
    account_id TEXT NOT NULL,
    operation TEXT NOT NULL,
    idempotency_key TEXT NOT NULL,
    request_hash TEXT NOT NULL,
    receipt_json TEXT NOT NULL CHECK (json_valid(receipt_json)),
    created_at_ms INTEGER NOT NULL,
    PRIMARY KEY (principal_id, source_id, account_id, operation, idempotency_key)
);

CREATE TABLE tasks (
    task_id TEXT PRIMARY KEY,
    principal_id TEXT NOT NULL,
    source_id TEXT NOT NULL,
    account_id TEXT NOT NULL,
    idempotency_key TEXT NOT NULL,
    request_hash TEXT NOT NULL,
    task_type TEXT NOT NULL,
    payload_json TEXT NOT NULL CHECK (json_valid(payload_json)),
    status TEXT NOT NULL CHECK (status IN ('queued', 'leased', 'succeeded', 'failed', 'cancelled')),
    attempts INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    max_attempts INTEGER NOT NULL CHECK (max_attempts BETWEEN 1 AND 10),
    available_at_ms INTEGER NOT NULL,
    lease_expires_at_ms INTEGER,
    result_payload_json TEXT CHECK (result_payload_json IS NULL OR json_valid(result_payload_json)),
    error_code TEXT,
    error_message TEXT,
    error_retryable INTEGER CHECK (error_retryable IS NULL OR error_retryable IN (0, 1)),
    created_at_ms INTEGER NOT NULL,
    updated_at_ms INTEGER NOT NULL,
    UNIQUE (principal_id, source_id, account_id, idempotency_key),
    FOREIGN KEY (principal_id, source_id, account_id)
        REFERENCES accounts(principal_id, source_id, account_id) ON DELETE RESTRICT
);

CREATE INDEX tasks_claim_idx
    ON tasks (principal_id, source_id, account_id, status, available_at_ms, created_at_ms);

CREATE TABLE task_attempts (
    task_id TEXT NOT NULL REFERENCES tasks(task_id) ON DELETE RESTRICT,
    attempt INTEGER NOT NULL,
    attempt_id TEXT NOT NULL UNIQUE,
    transport TEXT NOT NULL CHECK (transport IN ('v1', 'extension')),
    lease_token_hash TEXT NOT NULL,
    lease_expires_at_ms INTEGER NOT NULL,
    started_at_ms INTEGER NOT NULL,
    completed_at_ms INTEGER,
    outcome TEXT NOT NULL CHECK (outcome IN ('leased', 'succeeded', 'failed', 'expired', 'cancelled')),
    error_code TEXT,
    error_message TEXT,
    PRIMARY KEY (task_id, attempt),
    UNIQUE (task_id, lease_token_hash)
);

CREATE TABLE task_results (
    task_id TEXT NOT NULL,
    attempt INTEGER NOT NULL,
    result_id TEXT NOT NULL,
    result_hash TEXT NOT NULL,
    receipt_json TEXT NOT NULL CHECK (json_valid(receipt_json)),
    rejection_code TEXT NOT NULL DEFAULT '',
    recorded_at_ms INTEGER NOT NULL,
    PRIMARY KEY (task_id, attempt, result_id),
    FOREIGN KEY (task_id, attempt) REFERENCES task_attempts(task_id, attempt)
);

CREATE TABLE stream_events (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    principal_id TEXT NOT NULL,
    source_id TEXT NOT NULL,
    account_id TEXT NOT NULL,
    event_type TEXT NOT NULL,
    data_json TEXT NOT NULL CHECK (json_valid(data_json)),
    created_at_ms INTEGER NOT NULL,
    FOREIGN KEY (principal_id, source_id, account_id)
        REFERENCES accounts(principal_id, source_id, account_id) ON DELETE RESTRICT
);

CREATE INDEX stream_events_cursor_idx
    ON stream_events (principal_id, source_id, account_id, id);
