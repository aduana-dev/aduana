-- +goose Up

-- +goose StatementBegin
DO $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'aduana_app') THEN
    RAISE EXCEPTION 'role aduana_app must exist before migrating';
  END IF;
END $$;
-- +goose StatementEnd

CREATE TABLE users (
  id                   uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  email                text NOT NULL,
  display_name         text NOT NULL,
  is_local             boolean NOT NULL DEFAULT false,
  password_hash        text,
  must_change_password boolean NOT NULL DEFAULT false,
  totp_secret          bytea,
  totp_confirmed_at    timestamptz,
  totp_last_step       bigint NOT NULL DEFAULT 0,
  failed_logins        integer NOT NULL DEFAULT 0,
  locked_until         timestamptz,
  oidc_issuer          text,
  oidc_subject         text,
  disabled_at          timestamptz,
  last_login_at        timestamptz,
  created_at           timestamptz NOT NULL DEFAULT now(),
  updated_at           timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT users_identity CHECK (
    (is_local AND password_hash IS NOT NULL AND oidc_subject IS NULL)
    OR (NOT is_local AND password_hash IS NULL AND oidc_subject IS NOT NULL AND oidc_issuer IS NOT NULL)
  )
);
-- The design allows exactly one local account: the first Admin.
CREATE UNIQUE INDEX users_single_local ON users ((true)) WHERE is_local;
CREATE UNIQUE INDEX users_oidc_identity ON users (oidc_issuer, oidc_subject) WHERE NOT is_local;

CREATE TABLE sessions (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id      uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  token_hash   bytea NOT NULL UNIQUE,
  stage        text NOT NULL CHECK (stage IN ('setup', 'mfa', 'full')),
  created_at   timestamptz NOT NULL DEFAULT now(),
  expires_at   timestamptz NOT NULL
);
CREATE INDEX sessions_user ON sessions (user_id);
CREATE INDEX sessions_expiry ON sessions (expires_at);

CREATE TABLE recovery_codes (
  id        uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id   uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  code_hash bytea NOT NULL,
  used_at   timestamptz,
  UNIQUE (user_id, code_hash)
);

CREATE TABLE projects (
  id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  name       text NOT NULL,
  slug       text NOT NULL UNIQUE,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  created_by uuid REFERENCES users (id) ON DELETE SET NULL
);

CREATE TABLE groups (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  name         text NOT NULL,
  is_system    boolean NOT NULL DEFAULT false,
  -- Explicit, so that deleting a group's last scoped project can never
  -- silently widen the group to every project.
  all_projects boolean NOT NULL DEFAULT true,
  created_at   timestamptz NOT NULL DEFAULT now(),
  updated_at   timestamptz NOT NULL DEFAULT now(),
  created_by   uuid REFERENCES users (id) ON DELETE SET NULL
);
CREATE UNIQUE INDEX groups_name ON groups (lower(name));

CREATE TABLE group_permissions (
  group_id   uuid NOT NULL REFERENCES groups (id) ON DELETE CASCADE,
  permission text NOT NULL,
  PRIMARY KEY (group_id, permission)
);

CREATE TABLE group_members (
  group_id uuid NOT NULL REFERENCES groups (id) ON DELETE CASCADE,
  user_id  uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  source   text NOT NULL CHECK (source IN ('manual', 'oidc')),
  PRIMARY KEY (group_id, user_id)
);
CREATE INDEX group_members_user ON group_members (user_id);

CREATE TABLE group_scopes (
  group_id   uuid NOT NULL REFERENCES groups (id) ON DELETE CASCADE,
  project_id uuid NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
  PRIMARY KEY (group_id, project_id)
);

CREATE TABLE oidc_group_mappings (
  id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  claim_value text NOT NULL,
  group_id    uuid NOT NULL REFERENCES groups (id) ON DELETE CASCADE,
  UNIQUE (claim_value, group_id)
);

-- Default groups. Permissions are checked against the catalog in code by a test.
INSERT INTO groups (name, is_system) VALUES ('Developer', true), ('Platform', true), ('Admin', true);

INSERT INTO group_permissions (group_id, permission)
SELECT g.id, p FROM groups g, unnest(ARRAY[
  'project:read', 'app:read', 'app:write', 'app:delete', 'app:deploy', 'app:logs',
  'secret:write', 'domain:custom', 'git:connect'
]) AS p WHERE g.name = 'Developer';

INSERT INTO group_permissions (group_id, permission)
SELECT g.id, p FROM groups g, unnest(ARRAY[
  'project:read', 'project:create', 'project:delete', 'environment:manage',
  'app:read', 'app:write', 'app:delete', 'app:deploy', 'app:approve', 'app:logs', 'app:manifests',
  'secret:write', 'domain:custom', 'git:connect',
  'cluster:read', 'cluster:manage', 'registry:manage', 'audit:read'
]) AS p WHERE g.name = 'Platform';

INSERT INTO group_permissions (group_id, permission)
SELECT g.id, p FROM groups g, unnest(ARRAY[
  'project:read', 'project:create', 'project:delete', 'environment:manage',
  'app:read', 'app:write', 'app:delete', 'app:deploy', 'app:approve', 'app:logs', 'app:manifests',
  'secret:write', 'domain:custom', 'git:connect',
  'cluster:read', 'cluster:manage', 'registry:manage', 'audit:read',
  'user:manage', 'group:manage'
]) AS p WHERE g.name = 'Admin';

-- Audit history. Rows are never changed, so hashes live in audit_seals.
CREATE SEQUENCE audit_events_seq;

CREATE TABLE audit_events (
  id          uuid NOT NULL DEFAULT gen_random_uuid(),
  seq         bigint NOT NULL DEFAULT nextval('audit_events_seq'),
  occurred_at timestamptz NOT NULL DEFAULT clock_timestamp(),
  actor_type  text NOT NULL CHECK (actor_type IN ('user', 'agent', 'system', 'anonymous')),
  actor_id    uuid,
  actor_label text NOT NULL,
  action      text NOT NULL,
  target_type text NOT NULL,
  target_id   text NOT NULL,
  project_id  uuid,
  outcome     text NOT NULL CHECK (outcome IN ('success', 'denied', 'failed')),
  changes     jsonb NOT NULL DEFAULT '{}',
  request_id  text NOT NULL DEFAULT '',
  ip          text NOT NULL DEFAULT '',
  user_agent  text NOT NULL DEFAULT '',
  PRIMARY KEY (occurred_at, id)
) PARTITION BY RANGE (occurred_at);

CREATE TABLE audit_events_default PARTITION OF audit_events DEFAULT;
CREATE INDEX audit_events_seq_idx ON audit_events (seq DESC);
CREATE INDEX audit_events_action ON audit_events (action, occurred_at DESC);
CREATE INDEX audit_events_actor ON audit_events (actor_id, occurred_at DESC);
CREATE INDEX audit_events_project ON audit_events (project_id, occurred_at DESC);

CREATE TABLE audit_seals (
  seal_no           bigserial PRIMARY KEY,
  event_id          uuid NOT NULL UNIQUE,
  event_occurred_at timestamptz NOT NULL,
  prev_hash         bytea NOT NULL,
  hash              bytea NOT NULL,
  sealed_at         timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX audit_seals_occurred ON audit_seals (event_occurred_at);

-- +goose StatementBegin
CREATE FUNCTION audit_reject_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  RAISE EXCEPTION 'audit history is append-only';
END $$;

CREATE FUNCTION audit_seal_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF TG_OP = 'UPDATE' THEN
    RAISE EXCEPTION 'audit seals are append-only';
  END IF;
  -- A seal may only go once retention has dropped its event.
  IF EXISTS (SELECT 1 FROM audit_events e
             WHERE e.id = OLD.event_id AND e.occurred_at = OLD.event_occurred_at) THEN
    RAISE EXCEPTION 'audit seal still has a live event';
  END IF;
  RETURN OLD;
END $$;

CREATE FUNCTION audit_ensure_partitions(months_ahead integer) RETURNS void LANGUAGE plpgsql AS $$
DECLARE
  m date := date_trunc('month', now() AT TIME ZONE 'UTC')::date;
  name text;
BEGIN
  FOR i IN 0..months_ahead LOOP
    name := 'audit_events_' || to_char(m, 'YYYY_MM');
    IF to_regclass(name) IS NULL THEN
      EXECUTE format(
        'CREATE TABLE %I PARTITION OF audit_events FOR VALUES FROM (%L) TO (%L)',
        name, m::timestamp AT TIME ZONE 'UTC', (m + interval '1 month')::timestamp AT TIME ZONE 'UTC');
      EXECUTE format('GRANT SELECT, INSERT ON %I TO aduana_app', name);
    END IF;
    m := (m + interval '1 month')::date;
  END LOOP;
END $$;

-- Drops whole months that are past retention, then the seals left without events.
CREATE FUNCTION audit_drop_expired(retention_months integer) RETURNS integer LANGUAGE plpgsql AS $$
DECLARE
  cutoff date := (date_trunc('month', now() AT TIME ZONE 'UTC') - make_interval(months => retention_months))::date;
  part record;
  dropped integer := 0;
BEGIN
  FOR part IN
    SELECT c.relname FROM pg_inherits i
    JOIN pg_class c ON c.oid = i.inhrelid
    WHERE i.inhparent = 'audit_events'::regclass
      AND c.relname ~ '^audit_events_[0-9]{4}_[0-9]{2}$'
      AND to_date(substring(c.relname from 14), 'YYYY_MM') < cutoff
  LOOP
    EXECUTE format('DROP TABLE %I', part.relname);
    dropped := dropped + 1;
  END LOOP;
  DELETE FROM audit_seals s
  WHERE s.event_occurred_at < cutoff::timestamp AT TIME ZONE 'UTC'
    AND NOT EXISTS (SELECT 1 FROM audit_events e WHERE e.id = s.event_id AND e.occurred_at = s.event_occurred_at);
  RETURN dropped;
END $$;
-- +goose StatementEnd

CREATE TRIGGER audit_events_immutable BEFORE UPDATE OR DELETE ON audit_events
  FOR EACH ROW EXECUTE FUNCTION audit_reject_change();
CREATE TRIGGER audit_events_no_truncate BEFORE TRUNCATE ON audit_events
  FOR EACH STATEMENT EXECUTE FUNCTION audit_reject_change();
CREATE TRIGGER audit_seals_guard BEFORE UPDATE OR DELETE ON audit_seals
  FOR EACH ROW EXECUTE FUNCTION audit_seal_guard();

SELECT audit_ensure_partitions(2);

GRANT SELECT, INSERT, UPDATE, DELETE ON
  users, sessions, recovery_codes, projects, groups, group_permissions,
  group_members, group_scopes, oidc_group_mappings TO aduana_app;
GRANT SELECT, INSERT ON audit_events, audit_events_default, audit_seals TO aduana_app;
GRANT USAGE ON SEQUENCE audit_events_seq, audit_seals_seal_no_seq TO aduana_app;

-- +goose Down
DROP TABLE audit_seals, audit_events, oidc_group_mappings, group_scopes, group_members,
  group_permissions, groups, projects, recovery_codes, sessions, users;
DROP SEQUENCE audit_events_seq;
DROP FUNCTION audit_drop_expired(integer), audit_ensure_partitions(integer), audit_seal_guard(), audit_reject_change();
