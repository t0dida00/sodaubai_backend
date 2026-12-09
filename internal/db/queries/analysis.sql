-- Queries of the analysis agents (internal/analysis).

-- name: ListDedupPending :many
-- Drafts the duplicate check has not looked at, oldest post first: of two
-- posts with the same content the earlier one is kept.
SELECT id, content, content_hash, posted_at
FROM posts
WHERE state = 'draft' AND dedup_checked_at IS NULL
ORDER BY posted_at, seq
LIMIT sqlc.arg(max_items);

-- name: ListDedupPool :many
-- Posts a new post may repeat: ones posted since a time (DedupWindow before
-- the oldest post to check) that are not duplicates themselves, and that are
-- published or were already checked. The service then compares a post only
-- with those written within DedupWindow of it.
SELECT id, content, content_hash, posted_at
FROM posts
WHERE duplicate_of IS NULL
  AND (dedup_checked_at IS NOT NULL OR state <> 'draft')
  AND posted_at >= sqlc.arg(since)
ORDER BY posted_at, seq;

-- name: MarkDedupChecked :exec
-- A post that repeats another one (duplicate_of given) is removed: rejected at
-- once, by the system, so it is deleted like any rejected post
-- (review.RejectedRetention later). Its row stays until then, which keeps the
-- crawler from storing the same post again while it is still in the feed.
UPDATE posts
SET dedup_checked_at = now(),
    duplicate_of = sqlc.narg(duplicate_of),
    state = CASE WHEN sqlc.narg(duplicate_of)::text IS NULL THEN state ELSE 'rejected'::post_state END,
    reviewed_at = CASE WHEN sqlc.narg(duplicate_of)::text IS NULL THEN reviewed_at ELSE now() END,
    updated_at = CASE WHEN sqlc.narg(duplicate_of)::text IS NULL THEN updated_at ELSE now() END
WHERE id = sqlc.arg(id);

-- name: ListAnalysisPending :many
-- Unique drafts the field agents have not looked at.
SELECT p.id, p.summary, p.content, p.location, p.categories, p.tags, p.subject_name, p.subject_kind,
       p.posted_at, g.name AS group_name
FROM posts p
JOIN tracked_groups g ON g.id = p.group_id
WHERE p.state = 'draft' AND p.dedup_checked_at IS NOT NULL AND p.duplicate_of IS NULL AND p.analyzed_at IS NULL
ORDER BY p.posted_at, p.seq
LIMIT sqlc.arg(max_items);

-- name: SetPostAnalysis :exec
UPDATE posts
SET location = sqlc.arg(location), categories = sqlc.arg(categories), tags = sqlc.arg(tags),
    participants = sqlc.arg(participants), search_folded = sqlc.arg(search_folded), analyzed_at = now()
WHERE id = sqlc.arg(id);

-- name: ListEntityPool :many
-- Posts a newly analyzed post may repeat by who and where: analyzed, not
-- duplicates themselves, with participants and a location, written since a
-- time (how close they must be is checked in Go: DedupWindow).
SELECT id, content, participants, location, posted_at
FROM posts
WHERE duplicate_of IS NULL AND analyzed_at IS NOT NULL
  AND cardinality(participants) > 0 AND location <> ''
  AND posted_at >= sqlc.arg(since)
ORDER BY posted_at, seq;

-- name: MarkEntityDuplicate :execrows
-- A draft found, once analyzed, to repeat another post (same people, same
-- place, same story) is removed like any duplicate: rejected at once by the
-- system. Only a draft still untouched by the duplicate check is changed.
UPDATE posts
SET duplicate_of = sqlc.arg(duplicate_of), state = 'rejected', reviewed_at = now(), updated_at = now()
WHERE id = sqlc.arg(id) AND state = 'draft' AND duplicate_of IS NULL;
