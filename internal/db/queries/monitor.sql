-- The admin's Monitor (internal/monitor): crawl log and activity log. Read only.

-- name: ListCrawlLogs :many
-- Crawls newest first, with their channel and account (NULL when deleted).
-- A run still "running" that started before stale_before was cut short (the
-- crawler stopped mid-crawl): it reads as "interrupted". The filters are NULL
-- when not used.
SELECT a.id,
       (CASE WHEN a.status = 'running' AND a.started_at < sqlc.arg(stale_before) THEN 'interrupted' ELSE a.status END)::text AS status,
       a.started_at, a.finished_at, a.found, a.items, a.message,
       g.id AS group_id, g.name AS group_name, g.url AS group_url,
       b.id AS bot_id, b.label AS bot_label
FROM automation_runs a
LEFT JOIN tracked_groups g ON g.id = a.group_id
LEFT JOIN bot_accounts b ON b.id = a.bot_account_id
WHERE a.kind = 'crawl'
  AND (sqlc.narg(status)::text IS NULL
       OR (CASE WHEN a.status = 'running' AND a.started_at < sqlc.arg(stale_before) THEN 'interrupted' ELSE a.status END) = sqlc.narg(status))
  AND (sqlc.narg(group_id)::text IS NULL OR a.group_id = sqlc.narg(group_id))
  -- Date range (from_at inclusive, before_at exclusive; NULL: open)
  AND (sqlc.narg(from_at)::timestamptz IS NULL OR a.started_at >= sqlc.narg(from_at))
  AND (sqlc.narg(before_at)::timestamptz IS NULL OR a.started_at < sqlc.narg(before_at))
ORDER BY a.started_at DESC, a.id DESC
LIMIT sqlc.arg(max_items) OFFSET sqlc.arg(skip);

-- name: CountCrawlLogs :one
SELECT count(*)
FROM automation_runs a
WHERE a.kind = 'crawl'
  AND (sqlc.narg(status)::text IS NULL
       OR (CASE WHEN a.status = 'running' AND a.started_at < sqlc.arg(stale_before) THEN 'interrupted' ELSE a.status END) = sqlc.narg(status))
  AND (sqlc.narg(group_id)::text IS NULL OR a.group_id = sqlc.narg(group_id))
  -- Date range (from_at inclusive, before_at exclusive; NULL: open)
  AND (sqlc.narg(from_at)::timestamptz IS NULL OR a.started_at >= sqlc.narg(from_at))
  AND (sqlc.narg(before_at)::timestamptz IS NULL OR a.started_at < sqlc.narg(before_at));

-- name: ListChannelLastCrawls :many
-- Every Facebook channel with its account and its most recent crawl (NULLs
-- when never crawled), active channels first.
WITH latest AS (
    SELECT DISTINCT ON (a.group_id) a.group_id,
           (CASE WHEN a.status = 'running' AND a.started_at < sqlc.arg(stale_before) THEN 'interrupted' ELSE a.status END)::text AS status,
           a.started_at, a.found, a.items, a.message
    FROM automation_runs a
    WHERE a.kind = 'crawl' AND a.group_id IS NOT NULL
    ORDER BY a.group_id, a.started_at DESC, a.id DESC
)
SELECT g.id, g.name, g.url, g.active, g.last_crawled_at,
       b.id AS bot_id, b.label AS bot_label, b.status AS bot_status,
       r.status AS last_status, r.started_at AS last_started_at, r.found AS last_found, r.items AS last_new,
       r.message AS last_message
FROM tracked_groups g
LEFT JOIN bot_accounts b ON b.id = g.bot_account_id
LEFT JOIN latest r ON r.group_id = g.id
WHERE g.platform = 'facebook'
ORDER BY g.active DESC, g.name;

-- name: ListActivity :many
-- Actions of the editors and of the system (editor_name ''), newest first, in
-- a category: posts (create, update, state, links), takedowns (a takedown
-- request handled), settings (settings, channels, accounts, news sites); NULL
-- for all. target names the channel, account or news site an action was on;
-- post_title and post_state are '' when the post was deleted. kind is what the
-- action did, the "status" a log is filtered by: created, edited, or the state
-- a post was moved to (published, rejected, removed, draft); the status a
-- takedown request was given (done, dismissed, open); settings, channel, bot,
-- news_source. NULL kind: all.
SELECT a.id, a.created_at, a.action, a.details, a.post_id,
       (CASE WHEN a.action = 'create' THEN 'created'
             WHEN a.action IN ('update', 'links') THEN 'edited'
             WHEN a.action = 'state' THEN coalesce(a.details ->> 'to', '')
             WHEN a.action = 'takedown' THEN coalesce(a.details ->> 'status', '')
             WHEN a.action = 'settings' THEN 'settings'
             ELSE split_part(a.action, '.', 1) END)::text AS kind,
       (CASE WHEN a.action IN ('create', 'update', 'state', 'links') THEN 'posts'
             WHEN a.action = 'takedown' THEN 'takedowns'
             ELSE 'settings' END)::text AS category,
       coalesce(e.name, '')::text AS editor_name,
       coalesce(p.summary, '')::text AS post_title,
       coalesce(p.state::text, '')::text AS post_state,
       coalesce(g.name, b.label, n.name, '')::text AS target
FROM audit_log a
LEFT JOIN editors e ON e.id = a.editor_id
LEFT JOIN posts p ON p.id = a.post_id
LEFT JOIN tracked_groups g ON a.action LIKE 'channel.%' AND g.id = a.details ->> 'channel'
LEFT JOIN bot_accounts b ON a.action LIKE 'bot.%' AND b.id = (a.details ->> 'bot')::bigint
LEFT JOIN news_sources n ON a.action LIKE 'news_source.%' AND n.id = (a.details ->> 'source')::bigint
WHERE (sqlc.narg(category)::text IS NULL
       OR (CASE WHEN a.action IN ('create', 'update', 'state', 'links') THEN 'posts'
            WHEN a.action = 'takedown' THEN 'takedowns'
            ELSE 'settings' END) = sqlc.narg(category))
  AND (sqlc.narg(kind)::text IS NULL OR (CASE WHEN a.action = 'create' THEN 'created'
             WHEN a.action IN ('update', 'links') THEN 'edited'
             WHEN a.action = 'state' THEN coalesce(a.details ->> 'to', '')
             WHEN a.action = 'takedown' THEN coalesce(a.details ->> 'status', '')
             WHEN a.action = 'settings' THEN 'settings'
             ELSE split_part(a.action, '.', 1) END) = sqlc.narg(kind))
  -- Date range (from_at inclusive, before_at exclusive; NULL: open)
  AND (sqlc.narg(from_at)::timestamptz IS NULL OR a.created_at >= sqlc.narg(from_at))
  AND (sqlc.narg(before_at)::timestamptz IS NULL OR a.created_at < sqlc.narg(before_at))
ORDER BY a.created_at DESC, a.id DESC
LIMIT sqlc.arg(max_items) OFFSET sqlc.arg(skip);

-- name: CountActivityByCategory :many
SELECT (CASE WHEN action IN ('create', 'update', 'state', 'links') THEN 'posts'
             WHEN action = 'takedown' THEN 'takedowns'
             ELSE 'settings' END)::text AS category,
       count(*) AS count
FROM audit_log
GROUP BY 1;

-- name: CountActivity :one
-- Actions in a category and of a kind (NULL: all) within a date range (NULL
-- bounds: open), with the same rules as ListActivity.
SELECT count(*)::integer
FROM audit_log a
WHERE (sqlc.narg(category)::text IS NULL
       OR (CASE WHEN a.action IN ('create', 'update', 'state', 'links') THEN 'posts'
            WHEN a.action = 'takedown' THEN 'takedowns'
            ELSE 'settings' END) = sqlc.narg(category))
  AND (sqlc.narg(kind)::text IS NULL OR (CASE WHEN a.action = 'create' THEN 'created'
             WHEN a.action IN ('update', 'links') THEN 'edited'
             WHEN a.action = 'state' THEN coalesce(a.details ->> 'to', '')
             WHEN a.action = 'takedown' THEN coalesce(a.details ->> 'status', '')
             WHEN a.action = 'settings' THEN 'settings'
             ELSE split_part(a.action, '.', 1) END) = sqlc.narg(kind))
  AND (sqlc.narg(from_at)::timestamptz IS NULL OR a.created_at >= sqlc.narg(from_at))
  AND (sqlc.narg(before_at)::timestamptz IS NULL OR a.created_at < sqlc.narg(before_at));
