-- name: ListGroupsWithPostCounts :many
-- Tracked groups with their number of published posts, largest groups first.
-- Only the groups the crawler follows. The channels standing for a platform
-- rather than a group (Threads, migration 00027; Facebook links, migration
-- 00029) gather the posts read from a single link; nobody follows them, so
-- the public site must not offer them as groups. They are told apart by
-- having no address: there is no one feed to open.
SELECT g.id, g.name, g.url, g.logo, g.logo_stored_key, g.members,
       count(p.id) AS post_count
FROM tracked_groups g
LEFT JOIN posts p ON p.group_id = g.id AND p.state = 'published'
WHERE g.active AND g.platform = 'facebook' AND g.url <> ''
GROUP BY g.id
ORDER BY g.members DESC, g.id;

-- name: LastCrawledAt :one
-- Time of the most recent crawl of any group; no rows if never crawled.
SELECT last_crawled_at
FROM tracked_groups
WHERE last_crawled_at IS NOT NULL
ORDER BY last_crawled_at DESC
LIMIT 1;

-- name: CountPostsByTopic :many
-- Published posts per topic (a post counts for each of its topics).
SELECT c.value::text AS value, count(*) AS posts
FROM posts p
CROSS JOIN LATERAL unnest(p.categories) AS c(value)
WHERE p.state = 'published'
GROUP BY c.value;
