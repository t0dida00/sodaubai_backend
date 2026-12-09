-- +goose Up
-- Why an editor took a published post down ("Gỡ bài"), chosen from a fixed
-- list (review.RemovalReasons), with an optional note. NULL while the post is
-- not taken down.
ALTER TABLE posts
    ADD COLUMN removal_reason text CHECK (removal_reason IN ('request', 'false', 'privacy', 'legal', 'duplicate', 'other')),
    ADD COLUMN removal_note   text NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE posts DROP COLUMN removal_reason, DROP COLUMN removal_note;
