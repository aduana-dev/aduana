-- +goose Up

-- Patterns operators add to mask secrets in apps' logs, on top of the ones built into
-- aduana. Every line aduana shows, stores or sends on goes through them.
CREATE TABLE log_mask_rules (
  id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  name       text NOT NULL,
  pattern    text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  created_by uuid REFERENCES users (id) ON DELETE SET NULL
);
GRANT SELECT, INSERT, UPDATE, DELETE ON log_mask_rules TO aduana_app;

-- Whoever runs clusters looks after what their collectors keep.
UPDATE roles SET permissions = array_append(permissions, 'logs:masking')
WHERE 'cluster:manage' = ANY (permissions) AND NOT 'logs:masking' = ANY (permissions);

-- +goose Down
UPDATE roles SET permissions = array_remove(permissions, 'logs:masking');
DROP TABLE log_mask_rules;
