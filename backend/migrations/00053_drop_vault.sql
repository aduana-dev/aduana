-- +goose Up
-- Vault is no longer a secret store. Refuse to run while any secret still lives there,
-- rather than drop the only pointer to its value.
-- +goose StatementBegin
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM secret_versions WHERE vault_path IS NOT NULL) THEN
    RAISE EXCEPTION 'secret_versions holds secrets stored in Vault: move them to the built-in store before upgrading';
  END IF;
END $$;
-- +goose StatementEnd

ALTER TABLE secret_versions
  DROP COLUMN vault_path,
  DROP COLUMN vault_version,
  ALTER COLUMN ciphertext SET NOT NULL,
  ALTER COLUMN wrapped_dek SET NOT NULL;

-- +goose Down
ALTER TABLE secret_versions
  ALTER COLUMN ciphertext DROP NOT NULL,
  ALTER COLUMN wrapped_dek DROP NOT NULL,
  ADD COLUMN vault_path text,
  ADD COLUMN vault_version integer;
