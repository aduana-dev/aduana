-- +goose Up

-- How a blue/green app runs: which slot serves, the revision in each slot, and where its
-- rollout is. Apps with any other strategy have no row, except while they move off slots.
--
-- phase:
--   entering   the first blue/green deploy: the old Deployment serves beside the active
--              slot until the slot is healthy
--   idle       the active slot serves; the other slot is stopped
--   deploying  the candidate starts in the other slot
--   ready      the candidate is healthy and waits to be promoted
--   failed     the candidate stayed unhealthy; it waits to be fixed or aborted
--   promoted   the candidate serves; the previous revision keeps running until scale_down_at
--   leaving    the app left blue/green: its new Deployment serves beside the active slot
--              until it is healthy
CREATE TABLE app_rollouts (
  app_id         uuid PRIMARY KEY REFERENCES apps (id) ON DELETE CASCADE,
  active_slot    text NOT NULL CHECK (active_slot IN ('blue', 'green')),
  live_revision  integer NOT NULL,  -- What the active slot runs
  other_revision integer,           -- What the other slot runs or last ran; NULL if never used
  phase          text NOT NULL CHECK (phase IN ('entering', 'idle', 'deploying', 'ready', 'failed', 'promoted', 'leaving')),
  phase_since    timestamptz NOT NULL DEFAULT now(),
  scale_down_at  timestamptz,
  -- Status of the workload that doesn't serve, in the same shape the UI reads.
  other_status   jsonb,
  message        text NOT NULL DEFAULT ''
);

GRANT SELECT, INSERT, UPDATE, DELETE ON app_rollouts TO aduana_app;

-- +goose Down
DROP TABLE app_rollouts;
