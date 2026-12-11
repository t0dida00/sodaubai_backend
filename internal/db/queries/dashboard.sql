-- Aggregates for the admin dashboard (internal/dashboard).

-- name: CountPublishedSince :one
SELECT count(*) FROM posts WHERE state = 'published' AND posted_at >= sqlc.arg(since);

-- name: CountChannels :one
-- The channels the crawler follows. The channels standing for a platform
-- rather than a group (Threads, migration 00027; Facebook links, migration
-- 00029) are left out: they are never crawled, so counting them would make
-- the dashboard claim sources nobody follows. They carry no address, which
-- is what tells them apart.
SELECT count(*) FILTER (WHERE active) AS active, count(*) AS total
FROM tracked_groups WHERE platform = 'facebook' AND url <> '';

-- name: HotCategories :many
-- Topics of the posts published or awaiting review that were posted since a time.
SELECT c.category::text AS category, count(*) AS count
FROM posts p, unnest(p.categories) AS c(category)
WHERE p.state IN ('published', 'draft') AND p.posted_at >= sqlc.arg(since)
GROUP BY c.category
ORDER BY count(*) DESC, c.category
LIMIT sqlc.arg(max_items);

-- name: HotTags :many
SELECT t.tag::text AS tag, count(*) AS count
FROM posts p, unnest(p.tags) AS t(tag)
WHERE p.state IN ('published', 'draft') AND p.posted_at >= sqlc.arg(since)
GROUP BY t.tag
ORDER BY count(*) DESC, t.tag
LIMIT sqlc.arg(max_items);

-- name: DailyActivity :many
-- One row per day (Vietnam time) for the days up to and including the day of `until`:
-- posts that entered the queue (first crawled that day), posts published that day,
-- anonymous searches made that day, and views of the public post pages that day.
WITH days AS (
    SELECT d::date AS day
    FROM generate_series(
        (sqlc.arg(until)::timestamptz AT TIME ZONE 'Asia/Ho_Chi_Minh')::date - (sqlc.arg(days)::integer - 1),
        (sqlc.arg(until)::timestamptz AT TIME ZONE 'Asia/Ho_Chi_Minh')::date,
        interval '1 day') AS d
)
SELECT days.day::date AS day,
       (SELECT count(*) FROM posts p
        WHERE (p.first_crawled_at AT TIME ZONE 'Asia/Ho_Chi_Minh')::date = days.day)::integer AS new_posts,
       (SELECT count(*) FROM posts p
        WHERE (p.published_at AT TIME ZONE 'Asia/Ho_Chi_Minh')::date = days.day)::integer AS published,
       (SELECT count(*) FROM search_queries s
        WHERE (s.searched_at AT TIME ZONE 'Asia/Ho_Chi_Minh')::date = days.day)::integer AS searches,
       (SELECT coalesce(sum(v.views), 0) FROM post_views v WHERE v.day = days.day)::integer AS views
FROM days
ORDER BY days.day;
