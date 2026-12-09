-- Queries of the editorial (admin) side; any post state.

-- name: CountPostsByState :many
-- Posts per state, within the list's filters (NULL: not filtered). title is
-- the folded words to find in the title: search_folded starts with the folded
-- title (post.SearchText puts it first, before " | "). Posts that
-- repeat another post (duplicate_of) are not counted.
SELECT p.state, count(*) AS count
FROM posts p
WHERE p.duplicate_of IS NULL
  AND (sqlc.narg(relevance)::text IS NULL OR p.relevance = sqlc.narg(relevance))
  AND (sqlc.narg(group_id)::text IS NULL OR p.group_id = sqlc.narg(group_id))
  AND (sqlc.narg(origin)::text IS NULL OR p.origin = sqlc.narg(origin))
  AND (sqlc.narg(title)::text IS NULL OR strpos(split_part(p.search_folded, ' | ', 1), sqlc.narg(title)) > 0)
GROUP BY p.state;

-- name: ListPostsByState :many
-- Drafts: most recently crawled first (the posts of one crawl share its time,
-- so within a crawl the newest post comes first). Other states: most recently
-- changed first.
SELECT p.id, p.state, p.posted_at, p.updated_at, p.subject_name, p.subject_kind, p.location,
       p.summary, p.tags, p.categories, p.verify_status,
       p.origin, p.url, p.relevance, p.participants, p.author, p.removal_reason, p.removal_note, g.name AS group_name,
       (SELECT count(*) FROM posts d WHERE d.duplicate_of = p.id)::integer AS duplicates,
       -- A crawled draft's last activity: its crawl, its last state change or
       -- editor action. review.DraftPatience after it, the draft is rejected
       -- (RejectStaleDrafts); NULL for posts that are never rejected that way.
       (CASE WHEN p.state = 'draft' AND p.origin = 'ai' THEN
             greatest(p.first_crawled_at, p.reviewed_at,
                      (SELECT max(a.created_at) FROM audit_log a WHERE a.post_id = p.id))
        END) AS last_activity_at
FROM posts p
JOIN tracked_groups g ON g.id = p.group_id
WHERE p.state = sqlc.arg(state) AND p.duplicate_of IS NULL
  AND (sqlc.narg(relevance)::text IS NULL OR p.relevance = sqlc.narg(relevance))
  AND (sqlc.narg(group_id)::text IS NULL OR p.group_id = sqlc.narg(group_id))
  AND (sqlc.narg(origin)::text IS NULL OR p.origin = sqlc.narg(origin))
  AND (sqlc.narg(title)::text IS NULL OR strpos(split_part(p.search_folded, ' | ', 1), sqlc.narg(title)) > 0)
ORDER BY
    CASE WHEN sqlc.arg(state)::post_state <> 'draft' THEN p.updated_at END DESC,
    CASE WHEN sqlc.arg(state)::post_state = 'draft' THEN p.first_crawled_at END DESC,
    p.posted_at DESC, p.seq
LIMIT sqlc.arg(max_items) OFFSET sqlc.arg(skip);

-- name: GetAdminPost :one
SELECT p.id, p.state, p.posted_at, p.created_at, p.updated_at, p.published_at, p.reviewed_at,
       p.subject_name, p.subject_kind, p.location, p.summary, p.content, p.tags, p.categories,
       p.verify_status, p.ai_summary, p.origin, p.participants, p.author, p.removal_reason, p.removal_note,
       p.url AS source_url, p.external_id,
       p.first_crawled_at, p.last_crawled_at, p.original_exists,
       g.name AS group_name, g.logo AS group_logo,
       e.name AS reviewed_by_name
FROM posts p
JOIN tracked_groups g ON g.id = p.group_id
LEFT JOIN editors e ON e.id = p.reviewed_by
WHERE p.id = $1;

-- name: LockPostState :one
-- Current state of a post, locked until the end of the transaction.
SELECT p.state, g.name AS group_name
FROM posts p
JOIN tracked_groups g ON g.id = p.group_id
WHERE p.id = $1
FOR UPDATE OF p;

-- name: ListAllMedia :many
-- Every media item with its (no longer used) redaction state.
SELECT id, type, src, poster, width, height, redaction, stored_key, stored_poster_key
FROM media
WHERE post_id = $1
ORDER BY position;

-- name: UpdatePostContent :exec
-- The editable fields. The post's text is not one of them: it is published as crawled.
UPDATE posts
SET subject_name = $2, subject_kind = $3, location = $4, summary = $5,
    tags = $6, categories = $7, verify_status = $8,
    search_folded = $9, updated_at = now()
WHERE id = $1;

-- name: SetPostState :exec
-- Publishing keeps the first publication time. A post taken down keeps why
-- (removal_reason, removal_note); any other state clears it.
UPDATE posts
SET state = sqlc.arg(state),
    removal_reason = CASE WHEN sqlc.arg(state)::post_state = 'removed' THEN sqlc.narg(removal_reason)::text END,
    removal_note = CASE WHEN sqlc.arg(state)::post_state = 'removed' THEN sqlc.arg(removal_note)::text ELSE '' END,
    reviewed_by = sqlc.arg(editor_id),
    reviewed_at = now(),
    published_at = CASE WHEN sqlc.arg(state)::post_state = 'published'
                        THEN coalesce(published_at, now()) ELSE published_at END,
    updated_at = now()
WHERE id = sqlc.arg(id);

-- name: DeleteVerifiedLinks :exec
DELETE FROM verified_links WHERE post_id = $1;

-- name: InsertVerifiedLink :exec
INSERT INTO verified_links (post_id, position, title, publisher, url, published_at)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: TouchPost :exec
UPDATE posts SET updated_at = now() WHERE id = $1;

-- name: InsertAudit :exec
-- editor_id NULL records an action of the system itself (SYSTEM_ACTOR in the
-- admin), e.g. a state change made from the editors' Telegram chat.
INSERT INTO audit_log (editor_id, action, post_id, details)
VALUES (sqlc.narg(editor_id)::bigint, sqlc.arg(action), sqlc.narg(post_id), sqlc.arg(details));

-- name: ListPostAudit :many
-- editor_name is '' for an action the system took by itself.
SELECT a.action, a.details, a.created_at, coalesce(e.name, '')::text AS editor_name
FROM audit_log a
LEFT JOIN editors e ON e.id = a.editor_id
WHERE a.post_id = $1
ORDER BY a.created_at DESC, a.id DESC
LIMIT 50;

-- name: CreateManualPost :exec
-- A post typed in by an editor: content is the text they pasted.
INSERT INTO posts (id, group_id, external_id, url, state, origin, created_by, posted_at, location, summary,
                   content, content_hash, tags, categories, verify_status, ai_summary, search_folded)
VALUES (sqlc.arg(id), sqlc.arg(group_id), sqlc.arg(external_id), sqlc.arg(url), 'draft', 'manual',
        sqlc.arg(created_by), sqlc.arg(posted_at), sqlc.arg(location), sqlc.arg(summary),
        sqlc.arg(content), sqlc.arg(content_hash), sqlc.arg(tags), sqlc.arg(categories), 'unverified',
        '', sqlc.arg(search_folded));

-- name: GroupName :one
SELECT name FROM tracked_groups WHERE id = $1;

-- name: PurgeRejectedPosts :execrows
-- Deletes the posts rejected or revoked (removed) before a time, for good.
-- Their media and news links go with them (ON DELETE CASCADE); their audit
-- entries, runs and takedown requests stay, without the post. The time is
-- reviewed_at (the last state change).
DELETE FROM posts
WHERE state IN ('rejected', 'removed') AND coalesce(reviewed_at, updated_at) < sqlc.arg(before);

-- name: RejectStaleDrafts :execrows
-- Crawled drafts nobody handled: crawled before a time, and no editor action
-- on them since (no edit, no news link, no state change). They become
-- rejected, by the system (no editor), with an audit entry saying so; from
-- there they are deleted like any rejected post. Drafts typed in by an editor
-- (origin manual) are never rejected this way.
WITH stale AS (
    UPDATE posts p
    SET state = 'rejected', reviewed_by = NULL, reviewed_at = sqlc.arg(now), updated_at = sqlc.arg(now)
    WHERE p.state = 'draft' AND p.origin = 'ai'
      AND p.first_crawled_at < sqlc.arg(before)
      AND (p.reviewed_at IS NULL OR p.reviewed_at < sqlc.arg(before))
      AND NOT EXISTS (SELECT 1 FROM audit_log a WHERE a.post_id = p.id AND a.created_at >= sqlc.arg(before))
    RETURNING p.id
)
INSERT INTO audit_log (editor_id, action, post_id, details, created_at)
SELECT NULL, 'state', id, '{"from": "draft", "to": "rejected", "auto": true}'::jsonb, sqlc.arg(now)
FROM stale;

-- name: CountExpiringDrafts :many
-- Crawled drafts that RejectStaleDrafts will reject before a deadline, by
-- label: their last activity (crawl, state change or editor action) is older
-- than cutoff = deadline - review.DraftPatience. Same rule as
-- RejectStaleDrafts and last_activity_at above.
SELECT p.relevance, count(*) AS posts
FROM posts p
WHERE p.state = 'draft' AND p.origin = 'ai' AND p.duplicate_of IS NULL
  AND greatest(p.first_crawled_at, p.reviewed_at,
               (SELECT max(a.created_at) FROM audit_log a WHERE a.post_id = p.id)) < sqlc.arg(cutoff)
GROUP BY p.relevance;
