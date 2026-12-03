-- +goose Up

-- Built-in alerts on what an app's instances use: how full their volumes are (storage),
-- memory against their limits, and CPU against their requests. Read from the status the
-- agent reports, so they need no request metrics.
ALTER TABLE alert_rules DROP CONSTRAINT alert_rules_kind_check,
  ADD CONSTRAINT alert_rules_kind_check CHECK (kind IN ('errors', 'duration', 'traffic', 'storage', 'memory', 'cpu'));
ALTER TABLE alerts DROP CONSTRAINT alerts_kind_check,
  ADD CONSTRAINT alerts_kind_check CHECK (kind IN ('errors', 'duration', 'traffic', 'custom', 'storage', 'memory', 'cpu'));
ALTER TABLE alert_silences DROP CONSTRAINT alert_silences_kind_check,
  ADD CONSTRAINT alert_silences_kind_check CHECK (kind IN ('errors', 'duration', 'traffic', 'custom', 'storage', 'memory', 'cpu'));

-- Since when an app has been over a usage rule's threshold, at every check since. The
-- alert opens once that has lasted the rule's window; a check under it ends the row.
CREATE TABLE resource_breaches (
    app_id uuid        NOT NULL REFERENCES apps (id) ON DELETE CASCADE,
    kind   text        NOT NULL CHECK (kind IN ('storage', 'memory', 'cpu')),
    since  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (app_id, kind)
);
GRANT SELECT, INSERT, UPDATE, DELETE ON resource_breaches TO aduana_app;

-- +goose Down
DROP TABLE resource_breaches;
DELETE FROM alert_silences WHERE kind IN ('storage', 'memory', 'cpu');
DELETE FROM alerts WHERE kind IN ('storage', 'memory', 'cpu');
DELETE FROM alert_rules WHERE kind IN ('storage', 'memory', 'cpu');
ALTER TABLE alert_silences DROP CONSTRAINT alert_silences_kind_check,
  ADD CONSTRAINT alert_silences_kind_check CHECK (kind IN ('errors', 'duration', 'traffic', 'custom'));
ALTER TABLE alerts DROP CONSTRAINT alerts_kind_check,
  ADD CONSTRAINT alerts_kind_check CHECK (kind IN ('errors', 'duration', 'traffic', 'custom'));
ALTER TABLE alert_rules DROP CONSTRAINT alert_rules_kind_check,
  ADD CONSTRAINT alert_rules_kind_check CHECK (kind IN ('errors', 'duration', 'traffic'));
