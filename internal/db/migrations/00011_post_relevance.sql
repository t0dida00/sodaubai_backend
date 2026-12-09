-- +goose Up
-- Whether a post is what the site is about (drama or breaking news), as judged
-- by the classifier: 'relevant', 'irrelevant', or 'unknown' while it has not
-- been judged (no classifier yet, or it could not tell).
ALTER TABLE posts
    ADD COLUMN relevance text NOT NULL DEFAULT 'unknown'
        CHECK (relevance IN ('relevant', 'irrelevant', 'unknown'));

-- +goose Down
ALTER TABLE posts DROP COLUMN relevance;
