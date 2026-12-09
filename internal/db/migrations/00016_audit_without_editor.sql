-- +goose Up
-- An action taken by the system itself (a crawled draft rejected because no
-- editor handled it in time) has no editor.
ALTER TABLE audit_log ALTER COLUMN editor_id DROP NOT NULL;

-- +goose Down
DELETE FROM audit_log WHERE editor_id IS NULL;
ALTER TABLE audit_log ALTER COLUMN editor_id SET NOT NULL;
