-- Topics an editor added beside the ones built into the code (internal/topic).

-- name: ListCustomTopics :many
-- Every topic an editor added, oldest first so the list keeps a stable order.
SELECT value, label FROM custom_topics ORDER BY created_at, value;

-- name: CreateCustomTopic :one
-- Adds a topic, or returns the one already stored under that value. The unique
-- index on the folded label catches a second name that only differs in case or
-- spacing; ON CONFLICT covers the value, which is derived from the label.
INSERT INTO custom_topics (value, label, created_by)
VALUES (sqlc.arg(value), sqlc.arg(label), sqlc.arg(created_by))
ON CONFLICT (value) DO UPDATE SET value = custom_topics.value
RETURNING value, label;

-- name: GetCustomTopicByLabel :one
-- The topic stored under this name, whatever case or spacing it was typed with.
SELECT value, label FROM custom_topics WHERE lower(btrim(label)) = lower(btrim(sqlc.arg(label)));
