-- +goose Up

-- The default egress destinations each environment's last bundle allowed, so a change to
-- the defaults shows up as something to deploy. Empty when no app restricts its egress.
ALTER TABLE environments ADD COLUMN default_egress_applied uuid[] NOT NULL DEFAULT '{}';

-- +goose Down
ALTER TABLE environments DROP COLUMN default_egress_applied;
