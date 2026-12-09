-- +goose Up
-- The AI confidence score is no longer kept or shown anywhere (see dramarada
-- CLAUDE.md, "Ingestion pipeline"); its threshold setting goes with it.
ALTER TABLE posts DROP COLUMN ai_confidence;
DELETE FROM settings WHERE key = 'minDramaConfidence';

-- +goose Down
ALTER TABLE posts ADD COLUMN ai_confidence double precision NOT NULL DEFAULT 0
    CHECK (ai_confidence BETWEEN 0 AND 1);
