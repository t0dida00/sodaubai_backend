-- +goose Up
-- Posts the public suggests ("Đề xuất vụ việc"): a link to a post somewhere,
-- an optional note, and an optional name and email to be reached at. Open
-- ones are dismissed by the system after 24 hours (postrequest.Patience);
-- handled ones are deleted 90 days after (postrequest.Retention). No IP or
-- cookie is stored: only what was typed.
CREATE TABLE post_requests (
    id         bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    url        text        NOT NULL,
    note       text        NOT NULL DEFAULT '',
    name       text        NOT NULL DEFAULT '',
    email      text        NOT NULL DEFAULT '',
    status     text        NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'done', 'dismissed')),
    created_at timestamptz NOT NULL DEFAULT now(),
    handled_by bigint      REFERENCES editors (id),
    handled_at timestamptz
);

CREATE INDEX post_requests_status_idx ON post_requests (status, created_at DESC);

-- +goose Down
DROP TABLE post_requests;
