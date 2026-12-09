-- +goose Up

-- Posts typed in by an editor instead of found by the crawler and the analyzer.
ALTER TABLE posts
    ADD COLUMN origin     text   NOT NULL DEFAULT 'ai' CHECK (origin IN ('ai', 'manual')),
    ADD COLUMN created_by bigint REFERENCES editors (id);

-- Keywords searched on the public site, for "most searched" stats. Anonymous on
-- purpose: no IP, cookie or user agent. Purged after the retention period
-- (setting searchLogRetentionDays).
CREATE TABLE search_queries (
    id          bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    query       text        NOT NULL,                     -- trimmed, single-spaced, lower case, NFC
    searched_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX search_queries_searched_at_idx ON search_queries (searched_at);

CREATE TYPE bot_status AS ENUM ('active', 'paused', 'checkpoint', 'error');

-- Social network accounts the crawler logs in with. Credentials are NOT stored
-- here: secret_ref names the secret holding the session on the crawler host.
-- Editors can only pause/activate an account; the crawler sets checkpoint/error
-- and stops using the account until an editor has dealt with it.
CREATE TABLE bot_accounts (
    id                bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    label             text        NOT NULL UNIQUE,
    platform          text        NOT NULL DEFAULT 'facebook',
    secret_ref        text        NOT NULL,
    status            bot_status  NOT NULL DEFAULT 'paused',
    status_message    text,                               -- last checkpoint/error note from the crawler
    status_changed_at timestamptz NOT NULL DEFAULT now(),
    last_used_at      timestamptz,
    created_at        timestamptz NOT NULL DEFAULT now()
);

-- Liveness of the background processes (crawler, analyzer, media worker).
CREATE TABLE worker_heartbeats (
    worker_id    text        PRIMARY KEY,                 -- e.g. host name + process id
    kind         text        NOT NULL CHECK (kind IN ('crawler', 'analyzer', 'media')),
    version      text        NOT NULL DEFAULT '',
    started_at   timestamptz NOT NULL DEFAULT now(),
    last_seen_at timestamptz NOT NULL DEFAULT now()
);

-- One unit of automated work: crawling a group, analyzing a post, blurring media.
CREATE TABLE automation_runs (
    id             bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    kind           text        NOT NULL CHECK (kind IN ('crawl', 'analyze', 'media')),
    status         text        NOT NULL CHECK (status IN ('running', 'succeeded', 'failed', 'skipped')),
    group_id       text        REFERENCES tracked_groups (id) ON DELETE SET NULL,
    post_id        text        REFERENCES posts (id) ON DELETE SET NULL,
    bot_account_id bigint      REFERENCES bot_accounts (id) ON DELETE SET NULL,
    items          integer     NOT NULL DEFAULT 0 CHECK (items >= 0), -- posts fetched / drafts created / media blurred
    message        text,                                  -- error or skip reason
    started_at     timestamptz NOT NULL DEFAULT now(),
    finished_at    timestamptz
);

CREATE INDEX automation_runs_started_at_idx ON automation_runs (started_at DESC);

-- Operational settings edited in the admin UI; one JSON value per key, with
-- defaults in Go (internal/setting) for keys not stored yet.
CREATE TABLE settings (
    key        text        PRIMARY KEY,
    value      jsonb       NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now(),
    updated_by bigint      REFERENCES editors (id)
);

-- +goose Down
DROP TABLE settings;
DROP TABLE automation_runs;
DROP TABLE worker_heartbeats;
DROP TABLE bot_accounts;
DROP TYPE bot_status;
DROP TABLE search_queries;
ALTER TABLE posts DROP COLUMN created_by, DROP COLUMN origin;
