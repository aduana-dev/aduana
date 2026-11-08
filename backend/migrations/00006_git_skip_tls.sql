-- +goose Up

-- For Git servers with self-signed or private certificates. Traffic is still encrypted,
-- but the server's identity isn't checked, so this is recorded in the audit log.
ALTER TABLE git_connections ADD COLUMN skip_tls_verify boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE git_connections DROP COLUMN skip_tls_verify;
