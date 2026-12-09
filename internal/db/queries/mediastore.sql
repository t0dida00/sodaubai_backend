-- Queries of the media store (internal/mediastore).

-- name: ListMediaToStore :many
-- Media of published posts not copied yet, oldest posts first: only a post
-- that went public gets our own copy (drafts and rejected posts never do).
-- Media that failed max_attempts times is left alone.
SELECT m.post_id, m.id, m.type, m.src, m.poster
FROM media m
JOIN posts p ON p.id = m.post_id
WHERE p.state = 'published'
  AND m.stored_key IS NULL
  AND m.store_attempts < sqlc.arg(max_attempts)::int
  AND m.src LIKE 'https://%'
ORDER BY p.first_crawled_at, m.post_id, m.position
LIMIT sqlc.arg(max_items);

-- name: SetMediaStored :exec
UPDATE media
SET stored_key = sqlc.arg(stored_key), stored_poster_key = sqlc.narg(stored_poster_key), store_error = NULL
WHERE post_id = sqlc.arg(post_id) AND id = sqlc.arg(id);

-- name: FailMediaStore :exec
UPDATE media
SET store_attempts = store_attempts + 1, store_error = sqlc.arg(store_error)
WHERE post_id = sqlc.arg(post_id) AND id = sqlc.arg(id);

-- name: IsStoredMediaServable :one
-- Whether a stored file may be served: media of a post that was not taken
-- down ("Gỡ bài" also takes its stored media offline), or a channel's avatar
-- (public like the channel itself, on /meta).
SELECT (EXISTS (
    SELECT 1
    FROM media m
    JOIN posts p ON p.id = m.post_id
    WHERE (m.stored_key = sqlc.arg(key)::text OR m.stored_poster_key = sqlc.arg(key)::text)
      AND p.state <> 'removed'
) OR EXISTS (
    SELECT 1 FROM tracked_groups g WHERE g.logo_stored_key = sqlc.arg(key)::text
))::boolean;

-- name: ListStoredMediaKeys :many
-- Every file the database still points at; the rest of the store is swept.
SELECT stored_key AS key FROM media WHERE stored_key IS NOT NULL
UNION
SELECT stored_poster_key FROM media WHERE stored_poster_key IS NOT NULL;

-- name: ListChannelLogosToStore :many
-- Channel avatars not copied yet; the ones that failed max_attempts times are
-- left alone.
SELECT id, logo
FROM tracked_groups
WHERE logo IS NOT NULL AND logo LIKE 'https://%'
  AND logo_stored_key IS NULL
  AND logo_attempts < sqlc.arg(max_attempts)::int
ORDER BY id
LIMIT sqlc.arg(max_items);

-- name: SetChannelLogoStored :exec
UPDATE tracked_groups SET logo_stored_key = sqlc.arg(stored_key), logo_error = NULL WHERE id = sqlc.arg(id);

-- name: FailChannelLogoStore :exec
UPDATE tracked_groups SET logo_attempts = logo_attempts + 1, logo_error = sqlc.arg(logo_error) WHERE id = sqlc.arg(id);

-- name: ListStoredChannelLogoKeys :many
SELECT logo_stored_key AS key FROM tracked_groups WHERE logo_stored_key IS NOT NULL;
