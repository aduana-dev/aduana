-- +goose Up

-- Alert rules people write themselves, beside the three built-in ones: a measure of the
-- requests an app served, narrowed by route, method or status, compared with a threshold
-- over a window. A rule with no app_id applies to each app of its environment.
CREATE TABLE custom_alert_rules (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    environment_id uuid             NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    app_id         uuid             REFERENCES apps (id) ON DELETE CASCADE,
    name           text             NOT NULL CHECK (length(name) BETWEEN 1 AND 80),
    enabled        boolean          NOT NULL DEFAULT true,
    measure        text             NOT NULL CHECK (measure IN ('rate', 'error_rate', 'p50', 'p95', 'p99')),
    comparison     text             NOT NULL CHECK (comparison IN ('above', 'below')),
    threshold      double precision NOT NULL, -- rate: requests a minute; error_rate: percent; p50 to p99: milliseconds
    window_minutes integer          NOT NULL CHECK (window_minutes BETWEEN 1 AND 60),
    min_requests   integer          NOT NULL CHECK (min_requests >= 0),
    route          text             NOT NULL DEFAULT '', -- Empty matches any
    method         text             NOT NULL DEFAULT '',
    status         text             NOT NULL DEFAULT '', -- 503, or a class such as 5xx
    created_at     timestamptz      NOT NULL DEFAULT now(),
    updated_at     timestamptz      NOT NULL DEFAULT now()
);
CREATE INDEX custom_alert_rules_environment ON custom_alert_rules (environment_id);
GRANT SELECT, INSERT, UPDATE, DELETE ON custom_alert_rules TO aduana_app;

-- An alert from a custom rule has kind custom and names its rule. The rule's name, measure
-- and comparison are copied, so the alert still reads right after the rule changes or goes.
ALTER TABLE alerts DROP CONSTRAINT alerts_kind_check;
ALTER TABLE alerts
  ADD CONSTRAINT alerts_kind_check CHECK (kind IN ('errors', 'duration', 'traffic', 'custom')),
  ADD COLUMN rule_id    uuid REFERENCES custom_alert_rules (id) ON DELETE SET NULL,
  ADD COLUMN rule_name  text NOT NULL DEFAULT '',
  ADD COLUMN measure    text NOT NULL DEFAULT '',
  ADD COLUMN comparison text NOT NULL DEFAULT '';
-- One open alert per app and built-in kind, and per app and custom rule.
DROP INDEX alerts_open;
CREATE UNIQUE INDEX alerts_open ON alerts (app_id, kind) WHERE resolved_at IS NULL AND kind <> 'custom';
CREATE UNIQUE INDEX alerts_open_custom ON alerts (app_id, rule_id) WHERE resolved_at IS NULL AND kind = 'custom';

-- +goose Down
DELETE FROM alerts WHERE kind = 'custom';
DROP INDEX alerts_open_custom;
DROP INDEX alerts_open;
CREATE UNIQUE INDEX alerts_open ON alerts (app_id, kind) WHERE resolved_at IS NULL;
ALTER TABLE alerts
  DROP COLUMN rule_id,
  DROP COLUMN rule_name,
  DROP COLUMN measure,
  DROP COLUMN comparison,
  DROP CONSTRAINT alerts_kind_check,
  ADD CONSTRAINT alerts_kind_check CHECK (kind IN ('errors', 'duration', 'traffic'));
DROP TABLE custom_alert_rules;
