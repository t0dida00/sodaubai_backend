-- Background processes and their runs (internal/automation). The Record*/Start*/Finish*
-- queries are for the workers; the admin UI only reads.

-- name: ListWorkers :many
SELECT worker_id, kind, version, started_at, last_seen_at
FROM worker_heartbeats
ORDER BY kind, worker_id;

-- name: RecordHeartbeat :exec
INSERT INTO worker_heartbeats (worker_id, kind, version)
VALUES ($1, $2, $3)
ON CONFLICT (worker_id) DO UPDATE SET last_seen_at = now(), version = excluded.version;

-- name: StartRun :one
INSERT INTO automation_runs (kind, status, group_id, post_id, bot_account_id)
VALUES (sqlc.arg(kind), 'running', sqlc.narg(group_id), sqlc.narg(post_id), sqlc.narg(bot_account_id))
RETURNING id;

-- name: FinishRun :exec
-- found: what the run read (posts in the feed, for a crawl); items: what it stored.
UPDATE automation_runs
SET status = sqlc.arg(status), found = sqlc.arg(found), items = sqlc.arg(items), message = sqlc.narg(message), finished_at = now()
WHERE id = sqlc.arg(id);

-- name: ListRecentRuns :many
SELECT a.id, a.kind, a.status, a.post_id, a.items, a.message, a.started_at, a.finished_at,
       g.name AS group_name, b.label AS bot_label
FROM automation_runs a
LEFT JOIN tracked_groups g ON g.id = a.group_id
LEFT JOIN bot_accounts b ON b.id = a.bot_account_id
ORDER BY a.started_at DESC, a.id DESC
LIMIT sqlc.arg(max_items);

-- name: RunStatsSince :many
-- Finished runs since a time, by kind and status, with the items they handled.
SELECT kind, status, count(*) AS runs, coalesce(sum(items), 0)::bigint AS items
FROM automation_runs
WHERE started_at >= sqlc.arg(since)
GROUP BY kind, status;
