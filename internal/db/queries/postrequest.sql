-- Queries of the posts suggested by the public (internal/postrequest).

-- name: CreatePostRequest :one
INSERT INTO post_requests (url, note, name, email)
VALUES (sqlc.arg(url), sqlc.arg(note), sqlc.arg(name), sqlc.arg(email))
RETURNING id;

-- name: ListPostRequests :many
-- Requests in a status (NULL: every status), newest first, one page.
SELECT r.id, r.url, r.note, r.name, r.email, r.status, r.created_at, r.handled_at,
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
