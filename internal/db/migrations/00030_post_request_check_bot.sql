-- +goose Up
-- The crawler account an editor chose to read a request's link with.
--
-- A Facebook post is visible to some accounts and not others (a closed group,
-- a blocked profile), so the editor picks the session that can see it. The
-- choice travels with the queued check: the worker reads the link minutes
-- later, by which time nothing else remembers what was chosen.
--
-- NULL means no choice was made, which is how a Threads link is checked: any
-- active account will do there, so the reader picks one itself.
ALTER TABLE post_requests
  ADD COLUMN check_bot_id bigint REFERENCES bot_accounts(id) ON DELETE SET NULL;

-- +goose Down
ALTER TABLE post_requests DROP COLUMN check_bot_id;
