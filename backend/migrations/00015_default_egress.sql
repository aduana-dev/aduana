-- +goose Up

-- Destinations every new app may reach. A new app starts with egress restricted to DNS
-- and these, so a fresh deploy can still talk to the services the platform provides.
ALTER TABLE network_destinations ADD COLUMN default_egress boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE network_destinations DROP COLUMN default_egress;
