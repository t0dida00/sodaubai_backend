-- Views of the public post pages (internal/postview).

-- name: RecordPostView :execrows
-- One view of a published post, counted for its day (Vietnam time); 0 rows
-- when the post is not published.
INSERT INTO post_views (post_id, day, views)
SELECT p.id, (sqlc.arg(at)::timestamptz AT TIME ZONE 'Asia/Ho_Chi_Minh')::date, 1
FROM posts p
WHERE p.id = sqlc.arg(post_id)::text AND p.state = 'published'
ON CONFLICT (post_id, day) DO UPDATE SET views = post_views.views + 1;

-- name: HotKeywordsByViews :many
-- Hot keywords: the subjects of the published posts viewed since a day, by
-- their views, most viewed first. A subject naming several ("Lê Thị Nhi, Spa
-- K") counts its first name only. Places are not keywords here.
WITH k AS (
    SELECT id AS post_id, trim(split_part(subject_name, ',', 1)) AS text
    FROM posts
    WHERE state = 'published' AND subject_name IS NOT NULL
)
SELECT k.text::text AS keyword, sum(v.views)::integer AS views
FROM post_views v
JOIN k ON k.post_id = v.post_id
WHERE v.day >= sqlc.arg(since)::date AND k.text <> ''
GROUP BY k.text
ORDER BY sum(v.views) DESC, k.text
LIMIT sqlc.arg(max_items);

-- name: PurgePostViews :execrows
DELETE FROM post_views WHERE day < sqlc.arg(before)::date;
