-- +goose Up

-- Social media groups the system follows.
CREATE TABLE tracked_groups (
    id              text        PRIMARY KEY,             -- slug, e.g. "review-sai-gon"
    platform        text        NOT NULL DEFAULT 'facebook',
    external_id     text,                                -- id on the platform, used by the crawler
    name            text        NOT NULL UNIQUE,
    url             text        NOT NULL,
    logo            text,                                -- NULL → the UI draws initials
    members         integer     NOT NULL DEFAULT 0 CHECK (members >= 0),
    active          boolean     NOT NULL DEFAULT true,
    crawl_interval  interval    NOT NULL DEFAULT '1 hour',
    last_crawled_at timestamptz,
    created_at      timestamptz NOT NULL DEFAULT now()
);

-- Posts as crawled, before analysis. Restricted: content_raw may contain
-- private names and is never exposed by the public API. No author identity
-- is stored.
CREATE TABLE raw_posts (
    id               bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    group_id         text        NOT NULL REFERENCES tracked_groups (id),
    external_id      text        NOT NULL,
    url              text        NOT NULL,
    content_raw      text,                               -- NULL once purged by the retention job
    content_hash     text        NOT NULL,               -- detects edits on recrawl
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

CREATE TYPE post_state AS ENUM ('draft', 'published', 'rejected', 'removed');

-- Analyzed posts. Only state = 'published' is visible to the public API.
CREATE TABLE posts (
    id            text             PRIMARY KEY,
    -- Insertion order; breaks ties between equal posted_at values.
    seq           bigint           GENERATED ALWAYS AS IDENTITY UNIQUE,
    raw_post_id   bigint           NOT NULL UNIQUE REFERENCES raw_posts (id),
    state         post_state       NOT NULL DEFAULT 'draft',
    posted_at     timestamptz      NOT NULL,             -- copy of raw_posts.posted_at, for filtering
    subject_name  text,                                  -- both NULL → an incident, not tied to a shop/brand
    subject_kind  text,
    location      text             NOT NULL DEFAULT '',
    summary       text             NOT NULL,
    content       text             NOT NULL,             -- private names redacted
    tags          text[]           NOT NULL DEFAULT '{}',
    categories    text[]           NOT NULL DEFAULT '{}',
    verify_status text             NOT NULL CHECK (verify_status IN ('verified', 'unverified', 'responded')),
    severity      text             NOT NULL CHECK (severity IN ('high', 'medium', 'low')),
    score         double precision NOT NULL CHECK (score BETWEEN 0 AND 1),
    ai_summary    text             NOT NULL,
    ai_confidence double precision NOT NULL CHECK (ai_confidence BETWEEN 0 AND 1),
    -- Diacritic-folded searchable text (textmatch.Fold), prefilter for keyword search.
    search_folded text             NOT NULL,
    published_at  timestamptz,
    created_at    timestamptz      NOT NULL DEFAULT now(),
    updated_at    timestamptz      NOT NULL DEFAULT now(),
    CHECK ((subject_name IS NULL) = (subject_kind IS NULL))
);

CREATE INDEX posts_published_posted_at_idx ON posts (posted_at DESC) WHERE state = 'published';
CREATE INDEX posts_categories_idx ON posts USING gin (categories);

-- Images/videos of a post. Only redaction = 'blurred' (faces and license
-- plates blurred) is served.
CREATE TABLE media (
    post_id   text    NOT NULL REFERENCES posts (id) ON DELETE CASCADE,
    id        text    NOT NULL,                          -- e.g. "img1", unique per post
    position  integer NOT NULL,
    type      text    NOT NULL CHECK (type IN ('image', 'video')),
    src       text    NOT NULL,
    poster    text,
    width     integer NOT NULL CHECK (width > 0),
    height    integer NOT NULL CHECK (height > 0),
    redaction text    NOT NULL DEFAULT 'pending' CHECK (redaction IN ('pending', 'blurred', 'failed')),
    PRIMARY KEY (post_id, id)
);

-- Reputable news articles that verified an incident, added by editors.
CREATE TABLE verified_links (
    id           bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    post_id      text        NOT NULL REFERENCES posts (id) ON DELETE CASCADE,
    position     integer     NOT NULL,
    title        text        NOT NULL,
    publisher    text        NOT NULL,
    url          text        NOT NULL,
    published_at timestamptz NOT NULL
);

CREATE INDEX verified_links_post_idx ON verified_links (post_id, position);

-- +goose Down
DROP TABLE verified_links;
DROP TABLE media;
DROP TABLE posts;
DROP TYPE post_state;
DROP TABLE raw_posts;
DROP TABLE tracked_groups;
