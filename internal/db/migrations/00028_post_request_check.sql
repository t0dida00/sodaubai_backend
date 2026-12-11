-- +goose Up
-- "Check" on a post request runs in the background, the way a crawl does.
--
-- Reading a post takes about half a minute: the browser opens the page, waits
-- for it to load and reads it. Holding the editor's request open for that long
-- froze the row, and anything that interrupted the request (a reload, a closed
-- tab) lost the work. The press now only records that a check is wanted; a
-- worker takes it from here and the admin follows it as it follows a crawl.
--
-- checked_at is when the last check ended, check_error what it said when it
-- failed, and post_id the draft a successful check made.
ALTER TABLE post_requests
    ADD COLUMN check_requested_at timestamptz,
    ADD COLUMN check_started_at   timestamptz,
    ADD COLUMN checked_at         timestamptz,
    ADD COLUMN check_error        text,
    ADD COLUMN post_id            text REFERENCES posts(id) ON DELETE SET NULL;

-- The worker takes the oldest request waiting, so one press is never starved
-- by later ones.
CREATE INDEX post_requests_check_queue_idx ON post_requests (check_requested_at)
    WHERE check_requested_at IS NOT NULL;

-- +goose Down
DROP INDEX IF EXISTS post_requests_check_queue_idx;
ALTER TABLE post_requests
    DROP COLUMN check_requested_at,
    DROP COLUMN check_started_at,
    DROP COLUMN checked_at,
    DROP COLUMN check_error,
    DROP COLUMN post_id;
