-- +goose Up
-- Our own copy of a post's image or video, kept next to the address the
-- source served it at (src), which stops working after a while. stored_key is
-- the file's name in the media store (internal/mediastore), NULL until it was
-- downloaded; stored_poster_key is the same for a video's poster image.
-- store_attempts counts failed downloads (it stops after a few) and
-- store_error says why the last one failed.
ALTER TABLE media
    ADD COLUMN stored_key        text,
    ADD COLUMN stored_poster_key text,
    ADD COLUMN store_attempts    integer NOT NULL DEFAULT 0,
    ADD COLUMN store_error       text;

-- +goose Down
ALTER TABLE media
    DROP COLUMN stored_key,
    DROP COLUMN stored_poster_key,
    DROP COLUMN store_attempts,
    DROP COLUMN store_error;
