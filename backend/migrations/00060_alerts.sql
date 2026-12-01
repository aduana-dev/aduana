-- +goose Up

-- RED alert rules. Every app with traffic has three built-in alerts (errors, duration,
-- traffic) whose defaults live in code. A row here changes one of them: for a whole
-- environment when app_id is NULL, or for one app, which wins over the environment's.
CREATE TABLE alert_rules (
    environment_id uuid             NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    app_id         uuid             REFERENCES apps (id) ON DELETE CASCADE,
    kind           text             NOT NULL CHECK (kind IN ('errors', 'duration', 'traffic')),
    enabled        boolean          NOT NULL,
    threshold      double precision NOT NULL, -- errors: percent of requests; duration: p95 in milliseconds; traffic: unused
    window_minutes integer          NOT NULL CHECK (window_minutes BETWEEN 1 AND 60),
    min_requests   integer          NOT NULL CHECK (min_requests >= 0),
    updated_at     timestamptz      NOT NULL DEFAULT now(),
    UNIQUE NULLS NOT DISTINCT (environment_id, app_id, kind)
);
GRANT SELECT, INSERT, UPDATE, DELETE ON alert_rules TO aduana_app;

-- Alerts that opened. One per app and kind is open at a time; it resolves by itself once
-- its condition clears. threshold and window_minutes are the rule's when it opened.
CREATE TABLE alerts (
    id                 uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id         uuid             NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    environment_id     uuid             NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    app_id             uuid             NOT NULL REFERENCES apps (id) ON DELETE CASCADE,
    kind               text             NOT NULL CHECK (kind IN ('errors', 'duration', 'traffic')),
    threshold          double precision NOT NULL,
    window_minutes     integer          NOT NULL,
    value              double precision NOT NULL, -- The latest reading, in the threshold's unit
    peak               double precision NOT NULL, -- The worst reading while open
    opened_at          timestamptz      NOT NULL DEFAULT now(),
    resolved_at        timestamptz,
    acknowledged_at    timestamptz,
    acknowledged_by    uuid             REFERENCES users (id) ON DELETE SET NULL,
    acknowledged_label text             NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX alerts_open ON alerts (app_id, kind) WHERE resolved_at IS NULL;
CREATE INDEX alerts_environment ON alerts (environment_id, opened_at DESC);
GRANT SELECT, INSERT, UPDATE, DELETE ON alerts TO aduana_app;

-- When each observed cluster's alerts are next evaluated. Replicas claim clusters that
-- are due, so one evaluates each at a time. checked_at is the last evaluation that read
-- the cluster's telemetry; error says why the latest one couldn't.
CREATE TABLE alert_checks (
    cluster_id    uuid PRIMARY KEY REFERENCES clusters (id) ON DELETE CASCADE,
    next_check_at timestamptz NOT NULL DEFAULT now(),
    checked_at    timestamptz,
    error         text        NOT NULL DEFAULT ''
);
GRANT SELECT, INSERT, UPDATE, DELETE ON alert_checks TO aduana_app;

-- +goose Down
DROP TABLE alert_checks;
DROP TABLE alerts;
DROP TABLE alert_rules;
