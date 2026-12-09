-- Queries of the post keywords and their clicks (internal/keyword).

-- name: ClearPostKeywords :exec
DELETE FROM post_keywords;

-- name: FillPostKeywords :exec
-- The subjects and places of the published posts, with the number of posts
-- naming each and the newest of them. A text that is both a subject and a
-- place counts once per post and is a subject.
INSERT INTO post_keywords (keyword, kind, posts, latest_post_at)
SELECT k.text, CASE WHEN min(k.kind) = 0 THEN 'subject' ELSE 'location' END,
       count(DISTINCT p.id), max(p.posted_at)
FROM posts p
CROSS JOIN LATERAL (VALUES (0, p.subject_name), (1, NULLIF(p.location, ''))) AS k(kind, text)
WHERE p.state = 'published' AND k.text IS NOT NULL AND k.text <> ''
GROUP BY k.text;

-- name: ListPostKeywords :many
-- Keywords suggested on the home page. Ranked like the frontend mock
-- (src/server/mock/query.ts keywords): by the number of posts, then by the
-- newest post, then subjects before places, then by text in byte order.
SELECT keyword
FROM post_keywords
ORDER BY posts DESC, latest_post_at DESC, (kind = 'location'), keyword COLLATE "C"
LIMIT sqlc.arg(max_items);

-- name: RecordKeywordClick :execrows
-- One click on a suggested keyword, counted for today (Vietnam time). Only a
-- keyword that is in post_keywords is counted (0 rows otherwise).
INSERT INTO keyword_clicks (keyword, day, clicks)
SELECT k.keyword, (sqlc.arg(at)::timestamptz AT TIME ZONE 'Asia/Ho_Chi_Minh')::date, 1
FROM post_keywords k
WHERE k.keyword = sqlc.arg(clicked)::text
ON CONFLICT (keyword, day) DO UPDATE SET clicks = keyword_clicks.clicks + 1;

-- name: TopKeywordClicks :many
-- Keywords clicked the most since a day, most clicked first.
SELECT keyword, sum(clicks)::integer AS clicks
FROM keyword_clicks
WHERE day >= sqlc.arg(since)::date
GROUP BY keyword
ORDER BY sum(clicks) DESC, keyword
LIMIT sqlc.arg(max_items);

-- name: PurgeKeywordClicks :execrows
DELETE FROM keyword_clicks WHERE day < sqlc.arg(before)::date;
