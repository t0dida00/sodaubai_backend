-- +goose Up
-- A post is shown exactly as crawled, so the crawled copy (raw_posts) and the
-- post are one row: posts now carries the group, the original's id and URL,
-- the crawled text and the crawl times. Reaction, comment and share counts are
-- no longer kept. raw_posts.media_urls goes too: media has its own table.
ALTER TABLE posts
    ADD COLUMN group_id         text REFERENCES tracked_groups (id),
    ADD COLUMN external_id      text,
    ADD COLUMN url              text,
    ADD COLUMN content_hash     text,
    ADD COLUMN first_crawled_at timestamptz NOT NULL DEFAULT now(),
    ADD COLUMN last_crawled_at  timestamptz NOT NULL DEFAULT now(),
    ADD COLUMN original_exists  boolean     NOT NULL DEFAULT true;

-- content becomes the crawled text (it used to be a separately stored copy).
UPDATE posts p
SET group_id         = r.group_id,
    external_id      = r.external_id,
    url              = r.url,
    content          = COALESCE(r.content_raw, p.content),
    content_hash     = r.content_hash,
    first_crawled_at = r.first_crawled_at,
    last_crawled_at  = r.last_crawled_at,
    original_exists  = r.original_exists
FROM raw_posts r
WHERE r.id = p.raw_post_id;

ALTER TABLE posts
    ALTER COLUMN group_id     SET NOT NULL,
    ALTER COLUMN external_id  SET NOT NULL,
    ALTER COLUMN url          SET NOT NULL,
    ALTER COLUMN content_hash SET NOT NULL,   -- detects edits on recrawl
    ADD CONSTRAINT posts_group_external_key UNIQUE (group_id, external_id),
    DROP COLUMN raw_post_id;

DROP TABLE raw_posts;

COMMENT ON COLUMN posts.content IS 'The post exactly as crawled; shown publicly without edits';

-- +goose Down
-- The engagement counts and media_urls are not restored (zero / empty).
CREATE TABLE raw_posts (
    id               bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    group_id         text        NOT NULL REFERENCES tracked_groups (id),
    external_id      text        NOT NULL,
    url              text        NOT NULL,
    content_raw      text,
    content_hash     text        NOT NULL,
    media_urls       jsonb       NOT NULL DEFAULT '[]',
    reactions        integer     NOT NULL DEFAULT 0 CHECK (reactions >= 0),
    comments         integer     NOT NULL DEFAULT 0 CHECK (comments >= 0),
    shares           integer     NOT NULL DEFAULT 0 CHECK (shares >= 0),
    posted_at        timestamptz NOT NULL,
    first_crawled_at timestamptz NOT NULL DEFAULT now(),
    last_crawled_at  timestamptz NOT NULL DEFAULT now(),
    original_exists  boolean     NOT NULL DEFAULT true,
    UNIQUE (group_id, external_id)
);

INSERT INTO raw_posts (group_id, external_id, url, content_raw, content_hash, posted_at,
                       first_crawled_at, last_crawled_at, original_exists)
SELECT group_id, external_id, url, content, content_hash, posted_at,
       first_crawled_at, last_crawled_at, original_exists
FROM posts
ORDER BY seq;

ALTER TABLE posts ADD COLUMN raw_post_id bigint UNIQUE REFERENCES raw_posts (id);

UPDATE posts p
SET raw_post_id = r.id
FROM raw_posts r
WHERE r.group_id = p.group_id AND r.external_id = p.external_id;

ALTER TABLE posts
    ALTER COLUMN raw_post_id SET NOT NULL,
    DROP CONSTRAINT posts_group_external_key,
    DROP COLUMN group_id,
    DROP COLUMN external_id,
    DROP COLUMN url,
    DROP COLUMN content_hash,
    DROP COLUMN first_crawled_at,
    DROP COLUMN last_crawled_at,
    DROP COLUMN original_exists;
