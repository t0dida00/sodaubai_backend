-- +goose Up
-- The channel a Facebook post read from a link belongs to when its own group,
-- page or profile is not one of the tracked channels.
--
-- posts.group_id is NOT NULL and points at tracked_groups, so a post an editor
-- checked from a link needs a channel even when nobody follows its source. A
-- post whose source *is* a tracked channel is stored under that channel
-- instead, so it sits with the rest of that channel's posts.
--
-- It is never crawled: it carries no address, and ListCrawlTargets only takes
-- channels that have one and a bot account.
INSERT INTO tracked_groups (id, platform, name, url, active, members)
VALUES ('facebook-links', 'facebook', 'Facebook (links)', '', false, 0)
ON CONFLICT (id) DO NOTHING;

-- +goose Down
-- Only when nothing was stored under it: the posts would lose their channel.
DELETE FROM tracked_groups
WHERE id = 'facebook-links' AND NOT EXISTS (SELECT 1 FROM posts WHERE group_id = 'facebook-links');
