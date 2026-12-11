-- name: ListPublishedPosts :many
-- Candidates for the public list: time range and category filters plus a
-- folded-substring prefilter per keyword. The exact Vietnamese matching rules
-- (diacritics, whole word, phrase ranking) are applied in Go afterwards.
--
-- The time range and the order both go by when the post went up on the site
-- (published_at), not by when it was written on the platform (decided
-- 2026-12-11): a post an editor has just published belongs at the top, and the
-- visitor's "7 ngày qua" must not hide what was published today because the
-- original is older. coalesce keeps posts published before the column existed.
SELECT p.id, p.posted_at, coalesce(p.published_at, p.posted_at) AS published_at,
       p.subject_name, p.subject_kind, p.location, p.summary,
       p.tags, p.categories, p.verify_status,
       p.url AS source_url, g.name AS group_name, g.logo AS group_logo
FROM posts p
JOIN tracked_groups g ON g.id = p.group_id
WHERE p.state = 'published'
  AND (sqlc.narg(posted_from)::timestamptz IS NULL OR coalesce(p.published_at, p.posted_at) >= sqlc.narg(posted_from))
  AND (sqlc.narg(posted_before)::timestamptz IS NULL OR coalesce(p.published_at, p.posted_at) < sqlc.narg(posted_before))
  AND (sqlc.arg(category)::text = 'all' OR sqlc.arg(category)::text = ANY (p.categories))
  AND p.search_folded LIKE ALL (sqlc.arg(patterns)::text[])
ORDER BY coalesce(p.published_at, p.posted_at), p.seq;

-- name: CountPublishedPosts :one
-- Number of published posts in a time range (before category/keywords); the
-- range goes by when they went up, as ListPublishedPosts does.
SELECT count(*)
FROM posts p
WHERE p.state = 'published'
  AND (sqlc.narg(posted_from)::timestamptz IS NULL OR coalesce(p.published_at, p.posted_at) >= sqlc.narg(posted_from))
  AND (sqlc.narg(posted_before)::timestamptz IS NULL OR coalesce(p.published_at, p.posted_at) < sqlc.narg(posted_before));

-- name: GetPublishedPost :one
-- content is the post exactly as crawled; author is the poster's name as the
-- crawler read it ('' when unknown).
SELECT p.id, p.posted_at, coalesce(p.published_at, p.posted_at) AS published_at,
       p.subject_name, p.subject_kind, p.location, p.summary,
       p.tags, p.categories, p.verify_status,
       p.content, p.author, p.ai_summary,
       p.url AS source_url, p.external_id,
       p.first_crawled_at, p.last_crawled_at, p.original_exists,
       g.name AS group_name, g.logo AS group_logo
FROM posts p
JOIN tracked_groups g ON g.id = p.group_id
WHERE p.state = 'published' AND p.id = $1;

-- name: ListServableMedia :many
-- Every media item of a post, as crawled: nothing is blurred or held back.
-- stored_key / stored_poster_key name our own copies, when they exist.
SELECT id, type, src, poster, width, height, stored_key, stored_poster_key
FROM media
WHERE post_id = $1
ORDER BY position;

-- name: ListVerifiedLinks :many
SELECT title, publisher, url, published_at
FROM verified_links
WHERE post_id = $1
ORDER BY position;

-- name: ListPublishedPostIDs :many
-- Newest first by when they went up, as the public list is ordered.
SELECT id
FROM posts
WHERE state = 'published'
ORDER BY coalesce(published_at, posted_at) DESC, seq;

-- name: ListRelatedPosts :many
-- Published posts sharing the most tags with @tags first (newest first on
-- ties), then the newest remaining posts; never the post itself.
SELECT p.id, p.posted_at, coalesce(p.published_at, p.posted_at) AS published_at,
       p.subject_name, p.subject_kind, p.location, p.summary,
       p.tags, p.categories, p.verify_status,
       p.url AS source_url, g.name AS group_name, g.logo AS group_logo
FROM posts p
JOIN tracked_groups g ON g.id = p.group_id
WHERE p.state = 'published' AND p.id <> sqlc.arg(id)
ORDER BY cardinality(ARRAY(SELECT unnest(p.tags) INTERSECT SELECT unnest(sqlc.arg(tags)::text[]))) DESC,
         coalesce(p.published_at, p.posted_at) DESC, p.seq
LIMIT sqlc.arg(max_items);
