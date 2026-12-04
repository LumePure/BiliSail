ALTER TABLE learning_profiles ADD COLUMN replay_cursor INTEGER NOT NULL DEFAULT 0 CHECK (replay_cursor >= 0);
ALTER TABLE learning_profiles ADD COLUMN replay_through INTEGER NOT NULL DEFAULT 0 CHECK (replay_through >= replay_cursor);
UPDATE learning_profiles SET replay_through=source_cursor WHERE source_cursor>0;

ALTER TABLE learning_evidence ADD COLUMN source_occurred_at_ms INTEGER NOT NULL DEFAULT 0;
ALTER TABLE learning_evidence ADD COLUMN source_action_domain INTEGER NOT NULL DEFAULT 0 CHECK (source_action_domain IN (0, 1, 2));
