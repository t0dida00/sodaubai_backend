-- name: CreateEditor :one
INSERT INTO editors (email, name, password_hash)
VALUES ($1, $2, $3)
RETURNING id;

-- name: SetEditorPassword :execrows
UPDATE editors SET password_hash = $2 WHERE email = $1;

-- name: GetEditorByEmail :one
SELECT id, email, name, password_hash
FROM editors
WHERE email = $1 AND active;

-- name: CreateSession :exec
INSERT INTO sessions (token_hash, editor_id, expires_at)
VALUES ($1, $2, $3);

-- name: GetSessionEditor :one
-- The editor owning a valid (unexpired) session of an active account.
SELECT e.id, e.email, e.name, s.expires_at
FROM sessions s
JOIN editors e ON e.id = s.editor_id
WHERE s.token_hash = $1 AND s.expires_at > sqlc.arg(now) AND e.active;

-- name: DeleteSession :exec
DELETE FROM sessions WHERE token_hash = $1;

-- name: DeleteExpiredSessions :exec
DELETE FROM sessions WHERE expires_at <= sqlc.arg(now);

-- name: DeleteEditorSessions :exec
-- Ends every session of an editor (after a password change).
DELETE FROM sessions WHERE editor_id = (SELECT id FROM editors WHERE email = $1);
