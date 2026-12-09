-- +goose Up
-- Keywords taken from the published posts: the subjects and places they are
-- about, with how many posts name each. Rebuilt whenever a published post
-- changes (internal/keyword); the home page suggests the top ones.
CREATE TABLE post_keywords (
    keyword        text        PRIMARY KEY,
    kind           text        NOT NULL CHECK (kind IN ('subject', 'location')), -- subject wins when both
    posts          integer     NOT NULL CHECK (posts > 0),
    latest_post_at timestamptz NOT NULL,
    updated_at     timestamptz NOT NULL DEFAULT now()
);

-- Clicks on a suggested keyword, per keyword and day (Vietnam time). Only the
-- keyword and the day: no IP, cookie or user id. Deleted with the search log's
-- retention.
CREATE TABLE keyword_clicks (
    keyword text    NOT NULL,
    day     date    NOT NULL,
    clicks  integer NOT NULL DEFAULT 0 CHECK (clicks >= 0),
    PRIMARY KEY (keyword, day)
);

-- +goose Down
DROP TABLE keyword_clicks;
DROP TABLE post_keywords;
