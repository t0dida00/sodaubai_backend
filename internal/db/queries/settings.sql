-- Operational settings (internal/setting).

-- name: ListSettings :many
SELECT key, value, updated_at FROM settings;

-- name: UpsertSetting :exec
INSERT INTO settings (key, value, updated_by, updated_at)
VALUES ($1, $2, $3, now())
ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_by = excluded.updated_by, updated_at = now()
WHERE settings.value IS DISTINCT FROM excluded.value;

-- name: DeleteSetting :exec
DELETE FROM settings WHERE key = $1;
