-- News sites the AI searches for reputable articles ("kênh báo chí", internal/newssource).

-- name: ListNewsSources :many
-- Every source, active first, with the number of verified links on its domain
-- (or a subdomain of it).
SELECT s.id, s.name, s.domain, s.active, s.created_at,
       (SELECT count(*) FROM verified_links l
        CROSS JOIN LATERAL (SELECT lower(substring(l.url FROM '^https?://([^/:?#]+)')) AS host) h
        WHERE h.host = s.domain OR h.host LIKE '%.' || s.domain)::integer AS link_count
FROM news_sources s
ORDER BY s.active DESC, lower(s.name), s.id;

-- name: CreateNewsSource :one
INSERT INTO news_sources (name, domain, active)
VALUES (sqlc.arg(name), sqlc.arg(domain), sqlc.arg(active))
RETURNING id;

-- name: UpdateNewsSource :execrows
UPDATE news_sources
SET name = sqlc.arg(name), domain = sqlc.arg(domain), active = sqlc.arg(active)
WHERE id = sqlc.arg(id);

-- name: NewsSourceExists :one
SELECT EXISTS (SELECT 1 FROM news_sources WHERE id = $1);

-- name: NewsSourceNameTaken :one
-- Whether another source already has this name.
SELECT EXISTS (SELECT 1 FROM news_sources WHERE lower(name) = lower(sqlc.arg(name)) AND id <> sqlc.arg(id));

-- name: NewsSourceDomainTaken :one
-- Whether another source already has this domain.
SELECT EXISTS (SELECT 1 FROM news_sources WHERE domain = sqlc.arg(domain) AND id <> sqlc.arg(id));
