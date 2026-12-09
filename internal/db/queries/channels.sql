-- Admin side of tracked groups ("kênh lấy tin", internal/channel).

-- name: ListChannels :many
-- Every group, active first then largest, with its post counts by state and
-- the crawler account assigned to it (if any).
SELECT g.id, g.platform, g.external_id, g.name, g.url, g.logo, g.logo_stored_key, g.members, g.active,
       (extract(epoch FROM g.crawl_interval) / 60)::integer AS crawl_interval_minutes,
       g.last_crawled_at, g.created_at, (g.crawl_requested_at IS NOT NULL)::boolean AS crawl_requested,
       b.id AS bot_id, b.label AS bot_label, b.status AS bot_status,
       count(p.id) FILTER (WHERE p.state = 'draft')     AS draft_count,
       count(p.id) FILTER (WHERE p.state = 'published') AS published_count,
       count(p.id)                                      AS post_count
FROM tracked_groups g
LEFT JOIN posts p ON p.group_id = g.id
LEFT JOIN bot_accounts b ON b.id = g.bot_account_id
GROUP BY g.id, b.id
ORDER BY g.active DESC, g.members DESC, g.id;

-- name: ChannelExists :one
SELECT EXISTS (SELECT 1 FROM tracked_groups WHERE id = sqlc.arg(id) OR lower(name) = lower(sqlc.arg(name)));

-- name: CreateChannel :exec
INSERT INTO tracked_groups (id, external_id, name, url, members, bot_account_id, crawl_interval)
VALUES (sqlc.arg(id), sqlc.narg(external_id), sqlc.arg(name), sqlc.arg(url), sqlc.arg(members),
        sqlc.narg(bot_account_id),
        make_interval(mins => sqlc.arg(crawl_interval_minutes)::integer));

-- name: UpdateChannel :execrows
UPDATE tracked_groups
SET external_id = sqlc.narg(external_id), name = sqlc.arg(name), url = sqlc.arg(url),
    members = sqlc.arg(members), active = sqlc.arg(active), bot_account_id = sqlc.narg(bot_account_id),
    crawl_interval = make_interval(mins => sqlc.arg(crawl_interval_minutes)::integer)
WHERE id = sqlc.arg(id);

-- name: ChannelNameTaken :one
-- Whether another group already has this name.
SELECT EXISTS (SELECT 1 FROM tracked_groups WHERE lower(name) = lower(sqlc.arg(name)) AND id <> sqlc.arg(id));

-- name: BotExists :one
SELECT EXISTS (SELECT 1 FROM bot_accounts WHERE id = $1);

-- name: ListLatestCrawlRuns :many
-- The most recent crawl of each channel, running or finished.
SELECT DISTINCT ON (group_id) group_id::text AS group_id, status, items, message, started_at, finished_at
FROM automation_runs
WHERE kind = 'crawl' AND group_id IS NOT NULL
ORDER BY group_id, started_at DESC, id DESC;
