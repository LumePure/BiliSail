CREATE TABLE candidate_embeddings (
    principal_id TEXT NOT NULL,
    source_id TEXT NOT NULL,
    account_id TEXT NOT NULL,
    candidate_id TEXT NOT NULL,
    model_fingerprint TEXT NOT NULL,
    content_fingerprint TEXT NOT NULL,
    dimensions INTEGER NOT NULL CHECK (dimensions BETWEEN 1 AND 8192),
    vector BLOB NOT NULL,
    updated_at_ms INTEGER NOT NULL,
    PRIMARY KEY (principal_id, source_id, account_id, candidate_id, model_fingerprint),
    FOREIGN KEY (principal_id, source_id, account_id, candidate_id)
        REFERENCES candidates(principal_id, source_id, account_id, candidate_id) ON DELETE CASCADE
);

CREATE INDEX candidate_embeddings_model_idx
    ON candidate_embeddings(principal_id, source_id, account_id, model_fingerprint, candidate_id);

CREATE TABLE profile_embeddings (
    principal_id TEXT NOT NULL,
    source_id TEXT NOT NULL,
    account_id TEXT NOT NULL,
    model_fingerprint TEXT NOT NULL,
    profile_fingerprint TEXT NOT NULL,
    dimensions INTEGER NOT NULL CHECK (dimensions BETWEEN 1 AND 8192),
    vector BLOB NOT NULL,
    updated_at_ms INTEGER NOT NULL,
    PRIMARY KEY (principal_id, source_id, account_id, model_fingerprint, profile_fingerprint),
    FOREIGN KEY (principal_id, source_id, account_id)
        REFERENCES accounts(principal_id, source_id, account_id) ON DELETE CASCADE
);

CREATE TABLE ai_embedding_jobs (
    principal_id TEXT NOT NULL,
    source_id TEXT NOT NULL,
    account_id TEXT NOT NULL,
    model_fingerprint TEXT NOT NULL,
    model TEXT NOT NULL,
    job_id TEXT NOT NULL,
    state TEXT NOT NULL CHECK (state IN ('queued', 'running', 'completed', 'failed')),
    total INTEGER NOT NULL DEFAULT 0 CHECK (total >= 0),
    processed INTEGER NOT NULL DEFAULT 0 CHECK (processed >= 0),
    failed INTEGER NOT NULL DEFAULT 0 CHECK (failed >= 0),
    last_error_code TEXT NOT NULL DEFAULT '',
    started_at_ms INTEGER NOT NULL,
    updated_at_ms INTEGER NOT NULL,
    PRIMARY KEY (principal_id, source_id, account_id, model_fingerprint),
    FOREIGN KEY (principal_id, source_id, account_id)
        REFERENCES accounts(principal_id, source_id, account_id) ON DELETE CASCADE
);

CREATE TABLE ai_chat_conversations (
    principal_id TEXT NOT NULL,
    source_id TEXT NOT NULL,
    account_id TEXT NOT NULL,
    conversation_id TEXT NOT NULL,
    title TEXT NOT NULL DEFAULT '',
    created_at_ms INTEGER NOT NULL,
    updated_at_ms INTEGER NOT NULL,
    next_sequence INTEGER NOT NULL DEFAULT 1 CHECK (next_sequence >= 1),
    PRIMARY KEY (principal_id, source_id, account_id, conversation_id),
    FOREIGN KEY (principal_id, source_id, account_id)
        REFERENCES accounts(principal_id, source_id, account_id) ON DELETE CASCADE
);

CREATE INDEX ai_chat_conversations_page_idx
    ON ai_chat_conversations(principal_id, source_id, account_id, updated_at_ms DESC, conversation_id DESC);

CREATE TABLE ai_chat_messages (
    principal_id TEXT NOT NULL,
    source_id TEXT NOT NULL,
    account_id TEXT NOT NULL,
    conversation_id TEXT NOT NULL,
    sequence INTEGER NOT NULL CHECK (sequence > 0),
    message_id TEXT NOT NULL,
    role TEXT NOT NULL CHECK (role IN ('user', 'assistant')),
    content TEXT NOT NULL,
    related_items_json TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(related_items_json)),
    created_at_ms INTEGER NOT NULL,
    PRIMARY KEY (principal_id, source_id, account_id, conversation_id, sequence),
    UNIQUE (principal_id, source_id, account_id, message_id),
    FOREIGN KEY (principal_id, source_id, account_id, conversation_id)
        REFERENCES ai_chat_conversations(principal_id, source_id, account_id, conversation_id) ON DELETE CASCADE
);

CREATE TABLE ai_chat_requests (
    principal_id TEXT NOT NULL,
    source_id TEXT NOT NULL,
    account_id TEXT NOT NULL,
    request_id TEXT NOT NULL,
    request_fingerprint TEXT NOT NULL,
    conversation_id TEXT NOT NULL,
    result_json TEXT NOT NULL CHECK (json_valid(result_json)),
    created_at_ms INTEGER NOT NULL,
    PRIMARY KEY (principal_id, source_id, account_id, request_id),
    FOREIGN KEY (principal_id, source_id, account_id, conversation_id)
        REFERENCES ai_chat_conversations(principal_id, source_id, account_id, conversation_id) ON DELETE CASCADE
);
