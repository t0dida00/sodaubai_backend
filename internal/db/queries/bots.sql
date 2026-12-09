-- Crawler accounts (internal/bot). No credentials are stored, only a secret reference.

-- name: ListBots :many
SELECT id, label, platform, secret_ref, status, status_message, status_changed_at, last_used_at, created_at, account, updated_at
FROM bot_accounts
ORDER BY CASE status WHEN 'checkpoint' THEN 0 WHEN 'error' THEN 1 WHEN 'active' THEN 2 ELSE 3 END, label;

-- name: GetBot :one
SELECT id, label, platform, secret_ref, status, status_message, status_changed_at, last_used_at, created_at, account, updated_at
FROM bot_accounts
WHERE id = $1;

-- name: CreateBot :one
INSERT INTO bot_accounts (label, platform, secret_ref, account)
VALUES ($1, $2, $3, $4)
RETURNING id;

-- name: UpdateBot :execrows
-- Changing the status clears the crawler's note and restarts status_changed_at.
UPDATE bot_accounts
SET label = sqlc.arg(label), secret_ref = sqlc.arg(secret_ref), account = sqlc.arg(account), updated_at = now(),
    status_message    = CASE WHEN status = sqlc.arg(status) THEN status_message ELSE NULL END,
    status_changed_at = CASE WHEN status = sqlc.arg(status) THEN status_changed_at ELSE now() END,
    status = sqlc.arg(status)
WHERE id = sqlc.arg(id);

-- name: BotLabelTaken :one
SELECT EXISTS (SELECT 1 FROM bot_accounts WHERE lower(label) = lower(sqlc.arg(label)) AND id <> sqlc.arg(id));

-- name: CountBotsByStatus :many
SELECT status, count(*) AS count FROM bot_accounts GROUP BY status;

-- name: BotIDsByLabel :many
-- Every crawler account by its name, for matching names typed in a CSV import.
SELECT id, label FROM bot_accounts;
