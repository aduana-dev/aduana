-- +goose Up

-- Addresses inside a destination's CIDRs that stay blocked, such as private ranges carved
-- out of 0.0.0.0/0 for internet access. They become the ipBlock's except list.
ALTER TABLE network_destinations ADD COLUMN except_cidrs text[] NOT NULL DEFAULT '{}';

-- +goose Down
ALTER TABLE network_destinations DROP COLUMN except_cidrs;
