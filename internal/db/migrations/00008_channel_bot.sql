-- +goose Up
-- The crawler account that reads a channel. Optional: a channel without one is
-- not crawled automatically (manual posts only). A channel has one fixed
-- account, so the crawler never switches accounts to get around a block.
ALTER TABLE tracked_groups
    ADD COLUMN bot_account_id bigint REFERENCES bot_accounts (id) ON DELETE SET NULL;

-- +goose Down
ALTER TABLE tracked_groups DROP COLUMN bot_account_id;
