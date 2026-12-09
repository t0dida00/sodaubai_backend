-- Queries of the post keywords and their clicks (internal/keyword).

-- name: ClearPostKeywords :exec
DELETE FROM post_keywords;

-- name: FillPostKeywords :exec
-- The home page's "Đang hot" keywords: the first kind of each published
-- post's subject ("Shop, Spa" → "Shop"), with the number of posts giving it
-- and the newest of them (the frontend mock's hotKeyword).
INSERT INTO post_keywords (keyword, kind, posts, latest_post_at)
SELECT k.text, 'subject', count(*), max(p.posted_at)
FROM posts p
CROSS JOIN LATERAL (SELECT btrim(split_part(coalesce(p.subject_kind, ''), ',', 1)) AS text) AS k
WHERE p.state = 'published' AND k.text <> ''
GROUP BY k.text;

-- name: ListPostKeywords :many
-- Keywords suggested on the home page. Ranked like the frontend mock
-- (src/server/mock/query.ts keywords): by the number of posts, then by the
-- newest post, then by text in byte order.
SELECT keyword
FROM post_keywords
ORDER BY posts DESC, latest_post_at DESC, keyword COLLATE "C"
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
