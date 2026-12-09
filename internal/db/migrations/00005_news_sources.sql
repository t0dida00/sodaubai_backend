-- +goose Up

-- News sites ("kênh báo chí") the AI searches for reputable articles about an
-- incident. Crawled originals come from tracked_groups ("kênh nguồn"); the
-- articles found here end up, after review, in verified_links.
CREATE TABLE news_sources (
    id         bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name       text        NOT NULL,
    domain     text        NOT NULL UNIQUE CHECK (domain = lower(domain)), -- host without "www.", e.g. "vnexpress.net"
    active     boolean     NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX news_sources_name_idx ON news_sources (lower(name));

-- +goose Down
DROP TABLE news_sources;
