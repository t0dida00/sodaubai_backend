-- +goose Up
-- A crawl an editor stopped from the admin's "Cancel" button. It is kept apart
-- from 'failed' so the crawl log distinguishes a person stopping a crawl from
-- a crawl that broke by itself.
ALTER TABLE automation_runs DROP CONSTRAINT automation_runs_status_check;
ALTER TABLE automation_runs ADD CONSTRAINT automation_runs_status_check
    CHECK (status IN ('running', 'succeeded', 'failed', 'skipped', 'cancelled'));

-- +goose Down
-- Cancelled runs become failed ones, so the old constraint still holds.
UPDATE automation_runs SET status = 'failed' WHERE status = 'cancelled';
ALTER TABLE automation_runs DROP CONSTRAINT automation_runs_status_check;
ALTER TABLE automation_runs ADD CONSTRAINT automation_runs_status_check
    CHECK (status IN ('running', 'succeeded', 'failed', 'skipped'));
