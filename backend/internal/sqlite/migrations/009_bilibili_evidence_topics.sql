CREATE INDEX learning_bilibili_missing_topics_idx
    ON learning_evidence(principal_id, account_id, candidate_id)
    WHERE source_id = 'bilibili' AND source_sequence IS NOT NULL
      AND retracted_at_ms = 0 AND coalesce(json_array_length(topics_json), 0) = 0;
