-- Queries used only by the seed command (internal/seed).

-- name: SeedGroup :exec
INSERT INTO tracked_groups (id, name, url, logo, members, last_crawled_at)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: SeedPost :exec
INSERT INTO posts (id, group_id, external_id, url, state, posted_at, subject_name, subject_kind,
                   location, summary, content, content_hash, tags, categories, verify_status,
                   ai_summary, search_folded, published_at,
                   first_crawled_at, last_crawled_at, original_exists, author)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22);

-- name: SeedMedia :exec
INSERT INTO media (post_id, id, position, type, src, poster, width, height, redaction)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9);

-- name: SeedVerifiedLink :exec
INSERT INTO verified_links (post_id, position, title, publisher, url, published_at)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: SeedBot :exec
INSERT INTO bot_accounts (label, secret_ref, status, status_message, last_used_at, account)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: SeedWorker :exec
INSERT INTO worker_heartbeats (worker_id, kind, version, started_at, last_seen_at)
VALUES ($1, $2, $3, $4, $5);

-- name: SeedRun :exec
INSERT INTO automation_runs (kind, status, group_id, post_id, bot_account_id, items, message, started_at, finished_at)
VALUES (sqlc.arg(kind), sqlc.arg(status), sqlc.narg(group_id), sqlc.narg(post_id),
        (SELECT id FROM bot_accounts WHERE label = sqlc.narg(bot_label)),
        sqlc.arg(items), sqlc.narg(message), sqlc.arg(started_at), sqlc.narg(finished_at));

-- name: SeedSearch :exec
-- count copies of a keyword, spread over the hours before searched_at.
INSERT INTO search_queries (query, searched_at)
SELECT sqlc.arg(query), sqlc.arg(searched_at)::timestamptz - make_interval(hours => n % 72)
FROM generate_series(1, sqlc.arg(count)::integer) AS n;

-- name: SeedChannelBot :exec
UPDATE tracked_groups g
SET bot_account_id = (SELECT b.id FROM bot_accounts b WHERE b.label = sqlc.arg(bot_label))
WHERE g.id = sqlc.arg(group_id);
