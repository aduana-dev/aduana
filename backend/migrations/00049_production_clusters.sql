-- +goose Up

-- A production cluster runs only the environment called prod, and prod runs only on a
-- production cluster. The API keeps the two in step; rows from before are left as they are.
ALTER TABLE clusters ADD COLUMN production boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE clusters DROP COLUMN production;
