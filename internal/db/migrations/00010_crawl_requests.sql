-- +goose Up
-- An editor asked for this channel to be crawled now ("Quét ngay"): the
-- crawler takes it on its next pass, whatever the channel's schedule, and
-- clears the mark when that crawl is over. NULL: nothing asked.
ALTER TABLE tracked_groups ADD COLUMN crawl_requested_at timestamptz;

-- +goose Down
ALTER TABLE tracked_groups DROP COLUMN crawl_requested_at;
