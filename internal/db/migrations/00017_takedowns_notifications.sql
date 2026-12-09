-- +goose Up
-- Requests to take a published post down, sent from the post's public page by
-- someone the post names (or their representative). Kept until an editor
-- handles them, then deleted 90 days after (takedown.Retention). No IP or
-- cookie is stored: only what the person typed.
CREATE TABLE takedown_requests (
    id         bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    post_id    text        REFERENCES posts (id) ON DELETE SET NULL,
    post_title text        NOT NULL,                 -- kept if the post is deleted
    name       text        NOT NULL,
    contact    text        NOT NULL,                 -- email or phone, as typed
    relation   text        NOT NULL CHECK (relation IN ('named', 'representative', 'other')),
    reason     text        NOT NULL,
    status     text        NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'done', 'dismissed')),
    note       text        NOT NULL DEFAULT '',      -- the editor's note
    created_at timestamptz NOT NULL DEFAULT now(),
    handled_by bigint      REFERENCES editors (id),
    handled_at timestamptz
);

CREATE INDEX takedown_requests_status_idx ON takedown_requests (status, created_at DESC);

-- Notifications already sent (internal/notify), one row per event key, so an
-- event is announced once.
CREATE TABLE notifications_sent (
    key     text        PRIMARY KEY,
    sent_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE notifications_sent;
DROP TABLE takedown_requests;
