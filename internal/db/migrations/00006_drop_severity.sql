-- +goose Up
-- Posts no longer carry a severity ("mức độ") or its score: they are not kept,
-- shown or used for ordering anywhere (drafts are listed newest first).
ALTER TABLE posts DROP COLUMN severity, DROP COLUMN score;

-- +goose Down
ALTER TABLE posts
    ADD COLUMN severity text NOT NULL DEFAULT 'medium' CHECK (severity IN ('high', 'medium', 'low')),
    ADD COLUMN score double precision NOT NULL DEFAULT 0.5 CHECK (score BETWEEN 0 AND 1);
