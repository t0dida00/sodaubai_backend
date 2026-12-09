-- +goose Up
-- When the classifier judged the post. NULL: not judged yet, so the classifier
-- takes it on its next pass. A judged post keeps its verdict, including
-- 'unknown' when the classifier could not tell: it is not asked again.
ALTER TABLE posts ADD COLUMN relevance_checked_at timestamptz;

-- +goose Down
ALTER TABLE posts DROP COLUMN relevance_checked_at;
