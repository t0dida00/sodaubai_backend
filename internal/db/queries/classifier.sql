-- Queries of the relevance classifier (internal/classifier).

-- name: ListUnclassifiedPosts :many
-- Drafts the classifier has not judged yet, oldest crawl first.
SELECT id, summary, content
FROM posts
WHERE state = 'draft' AND relevance_checked_at IS NULL AND duplicate_of IS NULL
ORDER BY first_crawled_at, seq
LIMIT sqlc.arg(max_items);

-- name: SetPostRelevance :exec
UPDATE posts SET relevance = sqlc.arg(relevance), relevance_checked_at = now() WHERE id = sqlc.arg(id);
