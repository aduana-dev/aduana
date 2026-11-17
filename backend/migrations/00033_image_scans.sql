-- +goose Up

-- Security scanning, phase 2: images apps run without building them are scanned too. The
-- platform queues a scan for each deployed digest that has none, and sends it to the app's
-- cluster. queued: waiting for that cluster's agent. scanning: sent, waiting for the result.
ALTER TABLE scans
  DROP CONSTRAINT scans_status_check,
  ADD CONSTRAINT scans_status_check CHECK (status IN ('queued', 'scanning', 'pending', 'matching', 'succeeded', 'failed')),
  ADD COLUMN image text NOT NULL DEFAULT '', -- What a queued scan pulls: repo@sha256:...
  ADD COLUMN dispatched_at timestamptz;

DROP INDEX scans_open;
CREATE INDEX scans_open ON scans (status) WHERE status IN ('queued', 'scanning', 'pending', 'matching');
CREATE INDEX scans_subject ON scans (subject, created_at);

-- +goose Down
DELETE FROM scans WHERE status IN ('queued', 'scanning');
DROP INDEX scans_subject;
DROP INDEX scans_open;
CREATE INDEX scans_open ON scans (status) WHERE status IN ('pending', 'matching');
ALTER TABLE scans
  DROP COLUMN dispatched_at,
  DROP COLUMN image,
  DROP CONSTRAINT scans_status_check,
  ADD CONSTRAINT scans_status_check CHECK (status IN ('pending', 'matching', 'succeeded', 'failed'));
