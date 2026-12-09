-- Anonymous log of public searches (internal/searchlog).

-- name: InsertSearchQuery :exec
INSERT INTO search_queries (query) VALUES ($1);

-- name: TopSearchQueries :many
-- Most searched keywords since a time, most frequent first.
SELECT query, count(*) AS count
FROM search_queries
WHERE searched_at >= sqlc.arg(since)
GROUP BY query
ORDER BY count(*) DESC, max(searched_at) DESC
LIMIT sqlc.arg(max_items);

-- name: PurgeSearchQueries :execrows
DELETE FROM search_queries WHERE searched_at < sqlc.arg(before);
