-- +goose Up
-- The name of the person or page that wrote the post, as the platform shows
-- it on the post ('' when unknown, and on manual posts). Only the name:
-- no avatar, no profile address. Shown to editors, not on the public site.
ALTER TABLE posts ADD COLUMN author text NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE posts DROP COLUMN author;
