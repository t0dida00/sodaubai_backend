-- +goose Up
-- The schedule now runs around the clock, so an hourly channel would be read
-- 24 times a day. Two hours gives twelve passes a day, which is the pace the
-- crawler is meant to keep. Channels already tracked move with the default:
-- they were set to one hour only because that was the default when they were
-- added, not because an editor chose it.
ALTER TABLE tracked_groups ALTER COLUMN crawl_interval SET DEFAULT '2 hours';
UPDATE tracked_groups SET crawl_interval = '2 hours' WHERE crawl_interval = '1 hour';

-- +goose Down
ALTER TABLE tracked_groups ALTER COLUMN crawl_interval SET DEFAULT '1 hour';
UPDATE tracked_groups SET crawl_interval = '1 hour' WHERE crawl_interval = '2 hours';
