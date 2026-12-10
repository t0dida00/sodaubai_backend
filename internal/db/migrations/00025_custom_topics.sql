-- +goose Up
-- Topics an editor added themselves, beside the twenty-five built into the
-- code (post.BuiltInCategories). A topic is a value and the Vietnamese label
-- shown for it; the value is derived from the label by the API, so two editors
-- writing the same name end up on one topic rather than two.
CREATE TABLE custom_topics (
    value      text PRIMARY KEY,
    label      text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    created_by text NOT NULL DEFAULT ''
);

-- One topic per name, whatever case or spacing it was typed with.
CREATE UNIQUE INDEX custom_topics_label_key ON custom_topics (lower(btrim(label)));

-- +goose Down
DROP TABLE custom_topics;
