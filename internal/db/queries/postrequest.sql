-- Queries of the posts suggested by the public (internal/postrequest).

-- name: CreatePostRequest :one
INSERT INTO post_requests (url, note, name, email)
VALUES (sqlc.arg(url), sqlc.arg(note), sqlc.arg(name), sqlc.arg(email))
RETURNING id;

-- name: ListPostRequests :many
-- Requests in a status (NULL: every status), newest first, one page.
SELECT r.id, r.url, r.note, r.name, r.email, r.status, r.created_at, r.handled_at,
       r.check_requested_at, r.check_started_at, r.checked_at, r.check_error, r.post_id,
       coalesce(e.name, '')::text AS handled_by_name
FROM post_requests r
LEFT JOIN editors e ON e.id = r.handled_by
WHERE sqlc.narg(status)::text IS NULL OR r.status = sqlc.narg(status)
ORDER BY r.created_at DESC, r.id DESC
LIMIT sqlc.arg(max_items) OFFSET sqlc.arg(skip);

-- name: CountPostRequestsByStatus :many
SELECT status, count(*) AS count FROM post_requests GROUP BY status;

-- name: SetPostRequestStatus :execrows
-- An editor's decision on some requests; open again clears who handled them.
UPDATE post_requests
SET status = sqlc.arg(status),
    handled_by = CASE WHEN sqlc.arg(status)::text = 'open' THEN NULL ELSE sqlc.arg(editor_id)::bigint END,
    handled_at = CASE WHEN sqlc.arg(status)::text = 'open' THEN NULL ELSE now() END
WHERE id = ANY(sqlc.arg(ids)::bigint[]);

-- name: DismissStalePostRequests :execrows
-- Open requests nobody handled, sent before a time: dismissed by the system
-- (no editor).
UPDATE post_requests
SET status = 'dismissed', handled_by = NULL, handled_at = sqlc.arg(now)
WHERE status = 'open' AND created_at < sqlc.arg(before);

-- name: PurgePostRequests :execrows
-- Handled requests are deleted Retention after they were handled.
DELETE FROM post_requests WHERE status <> 'open' AND handled_at < sqlc.arg(before);

-- name: FindOpenPostRequest :one
-- An open request for the same link, if any (a link suggested twice is kept once).
SELECT id FROM post_requests WHERE url = sqlc.arg(url) AND status = 'open' ORDER BY id LIMIT 1;

-- name: CountOpenPostRequests :one
SELECT count(*) FROM post_requests WHERE status = 'open';

-- name: RequestPostRequestCheck :execrows
-- An editor pressed "Check": the read is recorded here, with the account they
-- chose, and a worker takes it from the queue the way a crawl is queued. A
-- request already waiting or being read is left alone, so pressing twice
-- changes nothing.
UPDATE post_requests
SET check_requested_at = now(), check_error = NULL, check_bot_id = sqlc.narg(bot_id)
WHERE id = sqlc.arg(id)
  AND check_requested_at IS NULL
  AND check_started_at IS NULL;

-- name: TakeNextPostRequestCheck :one
-- The oldest check waiting, claimed for this worker. FOR UPDATE SKIP LOCKED so
-- two workers never take the same one.
UPDATE post_requests
SET check_started_at = now(), check_requested_at = NULL
WHERE id = (
    SELECT id FROM post_requests
    WHERE check_requested_at IS NOT NULL AND check_started_at IS NULL
    ORDER BY check_requested_at, id
    FOR UPDATE SKIP LOCKED
    LIMIT 1
)
RETURNING id, url, check_bot_id;

-- name: FinishPostRequestCheck :exec
-- The read ended: post_id is the draft it made, check_error what went wrong.
UPDATE post_requests
SET check_started_at = NULL, checked_at = now(), check_bot_id = NULL,
    post_id = sqlc.narg(post_id), check_error = sqlc.narg(check_error)
WHERE id = sqlc.arg(id);

-- name: ReleaseStartedPostRequestChecks :execrows
-- Checks left half-done by a restart go back into the queue: a worker that
-- stopped mid-read would otherwise leave them claimed for ever.
UPDATE post_requests
SET check_started_at = NULL, check_requested_at = coalesce(check_requested_at, now())
WHERE check_started_at IS NOT NULL;

-- name: CountWaitingPostRequestChecks :one
SELECT count(*) FROM post_requests
WHERE check_requested_at IS NOT NULL OR check_started_at IS NOT NULL;

-- name: GetPostRequest :one
SELECT id, url, status FROM post_requests WHERE id = sqlc.arg(id);

-- name: ClosePostRequestsOfPost :execrows
-- The draft a request's link produced has been published or rejected, so the
-- request itself is settled: it leaves the Open tab without an editor having
-- to close it by hand. Published counts as done, anything else as dismissed.
UPDATE post_requests
SET status = sqlc.arg(status),
    handled_by = sqlc.narg(editor_id),
    handled_at = now()
WHERE post_id = sqlc.arg(post_id) AND status = 'open';

-- name: RequestPostRequestChecks :execrows
-- "Check all": records the read for the requests given, which the caller has
-- already narrowed to the links something can read.
UPDATE post_requests
SET check_requested_at = now(), check_error = NULL, check_bot_id = sqlc.narg(bot_id)
WHERE id = ANY(sqlc.arg(ids)::bigint[])
  AND status = 'open'
  AND check_requested_at IS NULL
  AND check_started_at IS NULL
  AND post_id IS NULL;

-- name: ListCheckablePostRequests :many
-- The open requests with no draft behind them, with their links so the caller
-- can drop the ones nothing can read. Both "Check all" and its count use this.
--
-- A read that failed left no draft, so the request is offered again: a link
-- refused for its address, or one whose page did not load, is exactly what an
-- editor retries after fixing the address or picking another account. Only a
-- read that produced a draft (post_id) is done with.
SELECT id, url FROM post_requests
WHERE status = 'open'
  AND check_requested_at IS NULL
  AND check_started_at IS NULL
  AND post_id IS NULL
ORDER BY created_at, id;
