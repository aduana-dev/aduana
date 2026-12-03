-- +goose Up

-- A rule can be off for a while: from disabled_from until disabled_until, whatever
-- enabled says. Both are set or neither. enabled = false is off until someone turns it on.
ALTER TABLE alert_rules
  ADD COLUMN disabled_from  timestamptz,
  ADD COLUMN disabled_until timestamptz,
  ADD CONSTRAINT alert_rules_disabled_range CHECK ((disabled_from IS NULL) = (disabled_until IS NULL) AND disabled_until > disabled_from);
ALTER TABLE custom_alert_rules
  ADD COLUMN disabled_from  timestamptz,
  ADD COLUMN disabled_until timestamptz,
  ADD CONSTRAINT custom_alert_rules_disabled_range CHECK ((disabled_from IS NULL) = (disabled_until IS NULL) AND disabled_until > disabled_from);

-- One alert turned off for one app, from an open alert: a built-in kind, or a custom rule
-- (rule_id). Without disabled_until it stays off until someone turns it back on.
CREATE TABLE alert_silences (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    environment_id uuid        NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    app_id         uuid        NOT NULL REFERENCES apps (id) ON DELETE CASCADE,
    kind           text        NOT NULL CHECK (kind IN ('errors', 'duration', 'traffic', 'custom')),
    rule_id        uuid        REFERENCES custom_alert_rules (id) ON DELETE CASCADE,
    rule_name      text        NOT NULL DEFAULT '',
    disabled_from  timestamptz NOT NULL DEFAULT now(),
    disabled_until timestamptz CHECK (disabled_until > disabled_from),
    created_by     uuid        REFERENCES users (id) ON DELETE SET NULL,
    created_label  text        NOT NULL DEFAULT '',
    created_at     timestamptz NOT NULL DEFAULT now(),
    CHECK ((kind = 'custom') = (rule_id IS NOT NULL)),
    UNIQUE NULLS NOT DISTINCT (app_id, kind, rule_id)
);
CREATE INDEX alert_silences_environment ON alert_silences (environment_id);
GRANT SELECT, INSERT, UPDATE, DELETE ON alert_silences TO aduana_app;

-- Acknowledging now closes an alert, so those acknowledged while open close too.
UPDATE alerts SET resolved_at = acknowledged_at WHERE resolved_at IS NULL AND acknowledged_at IS NOT NULL;

-- +goose Down
DROP TABLE alert_silences;
ALTER TABLE custom_alert_rules DROP CONSTRAINT custom_alert_rules_disabled_range, DROP COLUMN disabled_from, DROP COLUMN disabled_until;
ALTER TABLE alert_rules DROP CONSTRAINT alert_rules_disabled_range, DROP COLUMN disabled_from, DROP COLUMN disabled_until;
