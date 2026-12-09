-- +goose Up
-- Our own copy of a channel's avatar. logo keeps the address at the platform
-- (read by the crawler), which stops working after a while; logo_stored_key
-- is the copy in the media store, used when the platform's address fails.
-- Same columns as media: attempts and the last error, so a file that cannot
-- be fetched is left alone after a few tries.
ALTER TABLE tracked_groups
    ADD COLUMN logo_stored_key  text,
    ADD COLUMN logo_attempts    integer NOT NULL DEFAULT 0,
    ADD COLUMN logo_error       text;

-- +goose Down
ALTER TABLE tracked_groups
    DROP COLUMN logo_stored_key,
    DROP COLUMN logo_attempts,
    DROP COLUMN logo_error;
