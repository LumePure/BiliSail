-- Older conversations may have been generated with private candidates.
ALTER TABLE ai_chat_messages ADD COLUMN external_context INTEGER NOT NULL DEFAULT 0 CHECK (external_context IN (0, 1));
