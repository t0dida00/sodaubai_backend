-- +goose Up

-- People who review drafts in the admin UI.
CREATE TABLE editors (
    id            bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    email         text        NOT NULL UNIQUE CHECK (email = lower(email)),
    name          text        NOT NULL,
    password_hash text        NOT NULL,                   -- bcrypt
    active        boolean     NOT NULL DEFAULT true,
    created_at    timestamptz NOT NULL DEFAULT now()
);

-- Login sessions. Only a SHA-256 hash of the token is stored, so a database
-- leak does not leak usable tokens.
CREATE TABLE sessions (
    token_hash bytea       PRIMARY KEY,
    editor_id  bigint      NOT NULL REFERENCES editors (id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL
);

CREATE INDEX sessions_editor_idx ON sessions (editor_id);

-- Who last changed a post's state, and when.
ALTER TABLE posts
    ADD COLUMN reviewed_by bigint REFERENCES editors (id),
    ADD COLUMN reviewed_at timestamptz;

CREATE INDEX posts_state_idx ON posts (state, updated_at DESC);

-- Every editorial action, for accountability.
CREATE TABLE audit_log (
    id         bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    editor_id  bigint      NOT NULL REFERENCES editors (id),
    action     text        NOT NULL,                      -- "update" (fields), "state" (from/to) or "links" (count); see review.Service
    post_id    text        REFERENCES posts (id) ON DELETE SET NULL,
    details    jsonb       NOT NULL DEFAULT '{}',
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX audit_log_post_idx ON audit_log (post_id, created_at DESC);

-- +goose Down
DROP TABLE audit_log;
DROP INDEX posts_state_idx;
ALTER TABLE posts DROP COLUMN reviewed_at, DROP COLUMN reviewed_by;
DROP TABLE sessions;
DROP TABLE editors;
