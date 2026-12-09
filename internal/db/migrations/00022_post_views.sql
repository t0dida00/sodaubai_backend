-- +goose Up
-- Views of the public post pages, per post and day (Vietnam time): only the
-- post and the day, no IP, cookie or user id. The admin's hot keywords rank
-- the subjects of the posts read the most (internal/postview).
-- Deleted with the search log's retention, and with their post.
CREATE TABLE post_views (
    post_id text    NOT NULL REFERENCES posts (id) ON DELETE CASCADE,
    day     date    NOT NULL,
    views   integer NOT NULL DEFAULT 0 CHECK (views >= 0),
    PRIMARY KEY (post_id, day)
);

CREATE INDEX post_views_day_idx ON post_views (day);

-- +goose Down
DROP TABLE post_views;
