-- +goose Up
-- The admin list of crawler accounts shows the account on the social network
-- next to the bot's own name, and when the row last changed.
--   account:    the account's name or profile link, for people to recognise it.
--               Never a credential (those stay in the secret named by secret_ref).
--   updated_at: last change by an editor or by the crawler (status, note).
ALTER TABLE bot_accounts
    ADD COLUMN account    text        NOT NULL DEFAULT '',
    ADD COLUMN updated_at timestamptz NOT NULL DEFAULT now();
UPDATE bot_accounts SET updated_at = status_changed_at;

-- +goose Down
ALTER TABLE bot_accounts
    DROP COLUMN account,
    DROP COLUMN updated_at;
