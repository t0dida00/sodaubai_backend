-- Queries of the crawler worker (internal/crawler, cmd/crawler).

-- name: ListCrawlTargets :many
-- Active Facebook channels with an assigned account: the ones an editor asked
-- for first, then the ones never crawled. only_due keeps the channels that an
-- editor asked for or whose scheduled time has come; group_id, when given,
-- picks one channel whatever its schedule.
--
-- The schedule runs around the clock: each day (Vietnam time) the slots are
-- counted from midnight, one every crawl_interval (00:00, 02:00, ... for the
-- default of two hours). A channel is due when it was not crawled since the
-- latest slot that has passed. "at" is the current time.
SELECT g.id, g.name, g.url, g.last_crawled_at,
       b.id AS bot_id, b.label AS bot_label, b.secret_ref, b.status AS bot_status
FROM tracked_groups g
JOIN bot_accounts b ON b.id = g.bot_account_id
CROSS JOIN LATERAL (
    SELECT sqlc.arg(at)::timestamptz AT TIME ZONE 'Asia/Ho_Chi_Minh' AS at,
           date_trunc('day', sqlc.arg(at)::timestamptz AT TIME ZONE 'Asia/Ho_Chi_Minh') AS day_start
) local
WHERE g.active AND g.platform = 'facebook'
  AND (sqlc.narg(group_id)::text IS NULL OR g.id = sqlc.narg(group_id))
  AND (NOT sqlc.arg(only_due)::boolean
       OR g.crawl_requested_at IS NOT NULL
       OR g.last_crawled_at IS NULL
       OR g.last_crawled_at AT TIME ZONE 'Asia/Ho_Chi_Minh'
          < local.day_start + floor(extract(epoch FROM local.at - local.day_start)
                                    / extract(epoch FROM g.crawl_interval)) * g.crawl_interval)
ORDER BY g.crawl_requested_at NULLS LAST, g.last_crawled_at NULLS FIRST, g.id;

-- name: GetBotByLabel :one
SELECT id, label, secret_ref, status FROM bot_accounts WHERE lower(label) = lower($1);

-- name: InsertCrawledPost :execrows
-- A crawled post becomes a draft; a post already stored (same group and id on
-- the platform) is left as it is, so crawling again never duplicates.
INSERT INTO posts (id, group_id, external_id, url, state, origin, posted_at, summary, content, content_hash,
                   verify_status, ai_summary, search_folded, author)
VALUES (sqlc.arg(id), sqlc.arg(group_id), sqlc.arg(external_id), sqlc.arg(url), 'draft', 'ai', sqlc.arg(posted_at),
        sqlc.arg(summary), sqlc.arg(content), sqlc.arg(content_hash), 'unverified', '', sqlc.arg(search_folded),
        sqlc.arg(author))
ON CONFLICT DO NOTHING;

-- name: FillCrawledAuthor :exec
-- A post stored before its author was known gets it when crawled again.
UPDATE posts SET author = sqlc.arg(author) WHERE id = sqlc.arg(id) AND author = '';

-- name: InsertCrawledMedia :exec
INSERT INTO media (post_id, id, position, type, src, poster, width, height)
VALUES (sqlc.arg(post_id), sqlc.arg(id), sqlc.arg(position), sqlc.arg(type), sqlc.arg(src), sqlc.narg(poster),
        sqlc.arg(width), sqlc.arg(height));

-- name: MarkChannelCrawled :exec
UPDATE tracked_groups SET last_crawled_at = now() WHERE id = $1;

-- name: RequestCrawl :exec
-- Queues a channel for the crawler's next pass; asking twice keeps the first time.
UPDATE tracked_groups SET crawl_requested_at = coalesce(crawl_requested_at, now()) WHERE id = $1;

-- name: ClearCrawlRequest :exec
-- The crawl an editor asked for is over, whatever its outcome: it is not tried again by itself.
UPDATE tracked_groups SET crawl_requested_at = NULL WHERE id = $1;

-- name: CancelAllCrawlRequests :many
-- Empties the crawl queue for the admin's "Cancel all" button, naming the
-- channels that were waiting so the caller can count what it stopped.
UPDATE tracked_groups SET crawl_requested_at = NULL
WHERE crawl_requested_at IS NOT NULL
RETURNING id;

-- name: MarkBotUsed :exec
UPDATE bot_accounts SET last_used_at = now() WHERE id = $1;

-- name: StopBot :exec
-- The crawler stops using an account (checkpoint or error) until an editor
-- has dealt with it and activates it again.
UPDATE bot_accounts
SET status = sqlc.arg(status), status_message = sqlc.arg(message), status_changed_at = now(), updated_at = now()
WHERE id = sqlc.arg(id);

-- name: ListReportedPosts :many
-- The new posts of a crawl, for its report: title, original address, label,
-- and whether the classifier has judged them yet.
SELECT id, summary, url, relevance, state::text AS state, (relevance_checked_at IS NOT NULL)::boolean AS checked
FROM posts
WHERE id = ANY(sqlc.arg(ids)::text[])
ORDER BY posted_at DESC, seq;

-- name: SetChannelLogo :exec
-- The avatar the crawler read from the channel's page. A new address clears
-- the stored copy, so the media store fetches the new one.
UPDATE tracked_groups
SET logo = sqlc.arg(logo),
    logo_stored_key = CASE WHEN logo IS DISTINCT FROM sqlc.arg(logo)::text THEN NULL ELSE logo_stored_key END,
    logo_attempts = CASE WHEN logo IS DISTINCT FROM sqlc.arg(logo)::text THEN 0 ELSE logo_attempts END,
    logo_error = CASE WHEN logo IS DISTINCT FROM sqlc.arg(logo)::text THEN NULL ELSE logo_error END
WHERE id = sqlc.arg(id);

-- name: InsertThreadsPost :execrows
-- A post read from a Threads link becomes a draft, under the channel standing
-- for the platform ('threads'). Its origin is 'manual': an editor asked for it
-- from a post request, rather than the crawler finding it on a schedule.
-- A post already stored (same link) is left as it is, so checking the same
-- request twice never duplicates.
INSERT INTO posts (id, group_id, external_id, url, state, origin, posted_at, summary, content, content_hash,
                   verify_status, ai_summary, search_folded, author)
VALUES (sqlc.arg(id), 'threads', sqlc.arg(external_id), sqlc.arg(url), 'draft', 'manual', sqlc.arg(posted_at),
        sqlc.arg(summary), sqlc.arg(content), sqlc.arg(content_hash), 'unverified', '', sqlc.arg(search_folded),
        sqlc.arg(author))
ON CONFLICT DO NOTHING;

-- name: GetThreadsPostTitle :one
-- The title of a post already stored, so reading the same link twice gives the
-- first draft back instead of refusing or duplicating.
SELECT summary FROM posts WHERE id = sqlc.arg(id);

-- name: InsertFacebookPost :execrows
-- A post read from one Facebook link becomes a draft, under its own channel
-- when that is tracked and under 'facebook-links' when it is not. Its origin
-- is 'manual': an editor asked for it from a post request, rather than the
-- crawler finding it on a schedule. A post already stored is left as it is.
INSERT INTO posts (id, group_id, external_id, url, state, origin, posted_at, summary, content, content_hash,
                   verify_status, ai_summary, search_folded, author)
VALUES (sqlc.arg(id), sqlc.arg(group_id), sqlc.arg(external_id), sqlc.arg(url), 'draft', 'manual',
        sqlc.arg(posted_at), sqlc.arg(summary), sqlc.arg(content), sqlc.arg(content_hash), 'unverified', '',
        sqlc.arg(search_folded), sqlc.arg(author))
ON CONFLICT DO NOTHING;

-- name: FindChannelByOwner :one
-- The tracked channel whose address names this group, page or profile, so a
-- checked link is filed under the channel it belongs to when there is one.
--
-- The owner comes from a link anyone may suggest, so the "%" and "_" in it are
-- escaped: left as they are, they are ILIKE's own wildcards, and an owner of
-- "%" would match the first tracked channel and file the post under it.
SELECT id FROM tracked_groups
WHERE platform = 'facebook' AND url <> ''
  AND url ILIKE '%/' || replace(replace(replace(sqlc.arg(owner)::text, '\', '\\'), '%', '\%'), '_', '\_') || '%'
ORDER BY id
LIMIT 1;

-- name: GetBotForCheck :one
-- One crawler account by id, for a read an editor pointed at a bot.
SELECT id, label, secret_ref, status FROM bot_accounts WHERE id = sqlc.arg(id);
