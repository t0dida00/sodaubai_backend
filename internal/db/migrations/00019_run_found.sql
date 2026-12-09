-- +goose Up
-- How many posts a crawl read (found), next to how many of them were new
-- (items), for the admin's crawl log (internal/monitor). Earlier runs: 0.
ALTER TABLE automation_runs ADD COLUMN found integer NOT NULL DEFAULT 0 CHECK (found >= 0);

-- The admin's activity log reads the audit log newest first.
CREATE INDEX audit_log_created_at_idx ON audit_log (created_at DESC, id DESC);

-- +goose Down
DROP INDEX audit_log_created_at_idx;
ALTER TABLE automation_runs DROP COLUMN found;
