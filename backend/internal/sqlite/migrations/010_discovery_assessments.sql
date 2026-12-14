CREATE TABLE discovery_assessments (
    principal_id TEXT NOT NULL,
    source_id TEXT NOT NULL,
    account_id TEXT NOT NULL,
    candidate_id TEXT NOT NULL,
    model_key TEXT NOT NULL,
    content_key TEXT NOT NULL,
    assessment_json TEXT NOT NULL CHECK (json_valid(assessment_json)),
    PRIMARY KEY (principal_id, source_id, account_id, candidate_id),
    FOREIGN KEY (principal_id, source_id, account_id, candidate_id)
        REFERENCES candidates(principal_id, source_id, account_id, candidate_id) ON DELETE CASCADE
);
