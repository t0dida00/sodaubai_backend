-- Queries of the notifications (internal/notify).

-- name: ClaimNotification :execrows
-- Records an event as announced; 0 rows when it already was.
INSERT INTO notifications_sent (key) VALUES (sqlc.arg(key)) ON CONFLICT DO NOTHING;

-- name: ReleaseNotification :exec
-- Forgets an event whose message could not be sent, so it is tried again.
DELETE FROM notifications_sent WHERE key = sqlc.arg(key);

-- name: PurgeNotifications :exec
DELETE FROM notifications_sent WHERE sent_at < sqlc.arg(before);

-- name: ListFailingChannels :many
-- Active channels whose last crawls failed at least min_failures times in a
-- row (since their last successful crawl). streak_id is the first failure of
-- that run of failures: one notification per run of failures.
SELECT g.id, g.name, f.streak_id::bigint AS streak_id, f.failures::integer AS failures
FROM tracked_groups g
CROSS JOIN LATERAL (
    SELECT min(r.id) AS streak_id, count(*) AS failures
    FROM automation_runs r
    WHERE r.kind = 'crawl' AND r.group_id = g.id AND r.status = 'failed'
      AND r.id > coalesce((SELECT max(s.id) FROM automation_runs s
                           WHERE s.kind = 'crawl' AND s.group_id = g.id AND s.status = 'succeeded'), 0)
) f
WHERE g.active AND f.failures >= sqlc.arg(min_failures)::integer
ORDER BY g.id;
