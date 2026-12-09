-- Queries of the takedown requests (internal/takedown).

-- name: GetPublishedTitle :one
SELECT summary FROM posts WHERE id = sqlc.arg(id) AND state = 'published';

-- name: CreateTakedown :one
INSERT INTO takedown_requests (post_id, post_title, name, contact, relation, reason)
VALUES (sqlc.arg(post_id), sqlc.arg(post_title), sqlc.arg(name), sqlc.arg(contact), sqlc.arg(relation), sqlc.arg(reason))
RETURNING id;

-- name: ListTakedowns :many
-- Requests in a status (NULL: every status), newest first, with the post's
-- current state ('' when the post was deleted).
SELECT t.id, t.post_id, t.post_title, t.name, t.contact, t.relation, t.reason, t.status, t.note,
       t.created_at, t.handled_at, coalesce(e.name, '')::text AS handled_by_name,
       coalesce(p.state::text, '')::text AS post_state
FROM takedown_requests t
LEFT JOIN posts p ON p.id = t.post_id
LEFT JOIN editors e ON e.id = t.handled_by
WHERE sqlc.narg(status)::text IS NULL OR t.status = sqlc.narg(status)
ORDER BY t.created_at DESC, t.id DESC
LIMIT 200;

-- name: CountTakedownsByStatus :many
SELECT status, count(*) AS count FROM takedown_requests GROUP BY status;

-- name: SetTakedownStatus :one
-- Returns the post the request is about (NULL when deleted).
UPDATE takedown_requests
SET status = sqlc.arg(status), note = sqlc.arg(note),
    handled_by = CASE WHEN sqlc.arg(status)::text = 'open' THEN NULL ELSE sqlc.arg(editor_id)::bigint END,
    handled_at = CASE WHEN sqlc.arg(status)::text = 'open' THEN NULL ELSE now() END
WHERE id = sqlc.arg(id)
RETURNING post_id;

-- name: PurgeTakedowns :execrows
-- Handled requests are deleted Retention after they were handled.
DELETE FROM takedown_requests WHERE status <> 'open' AND handled_at < sqlc.arg(before);
