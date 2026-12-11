-- +goose Up
-- The channel every Threads post belongs to.
--
-- A post on Threads stands on its own: there are no groups there, so a post
-- analysed from a link has no channel of its own to belong to. posts.group_id
-- is NOT NULL and points at tracked_groups, so these posts are gathered under
-- one channel standing for the platform itself.
--
-- It is never crawled: ListCrawlTargets only takes channels whose platform is
-- 'facebook', and this one has no bot account, so the schedule passes it by.
-- It carries no address, since there is no one feed to open.
INSERT INTO tracked_groups (id, platform, name, url, active, members)
VALUES ('threads', 'threads', 'Threads', '', true, 0)
ON CONFLICT (id) DO NOTHING;

-- +goose Down
-- Only when nothing was stored under it: the posts would lose their channel.
DELETE FROM tracked_groups
WHERE id = 'threads' AND NOT EXISTS (SELECT 1 FROM posts WHERE group_id = 'threads');
