-- +goose Up
-- Fields filled by the analysis agents (internal/analysis).
ALTER TABLE posts
    -- People, shops, brands and organizations the post is about, as the
    -- Participants agent found them; empty when it found none.
    ADD COLUMN participants text[] NOT NULL DEFAULT '{}',
    -- Set when the post repeats another post's content: the post it repeats.
    -- A duplicate stays a draft but is left out of the admin lists; it goes
    -- when the post it repeats is deleted.
    ADD COLUMN duplicate_of text REFERENCES posts (id) ON DELETE CASCADE,
    -- When the duplicate check looked at the post. NULL: not yet.
    ADD COLUMN dedup_checked_at timestamptz,
    -- When the field agents (topics, location, participants) looked at the
    -- post. NULL: not yet.
    ADD COLUMN analyzed_at timestamptz;

CREATE INDEX posts_duplicate_of_idx ON posts (duplicate_of) WHERE duplicate_of IS NOT NULL;

-- +goose Down
DROP INDEX posts_duplicate_of_idx;
ALTER TABLE posts
    DROP COLUMN participants,
    DROP COLUMN duplicate_of,
    DROP COLUMN dedup_checked_at,
    DROP COLUMN analyzed_at;
