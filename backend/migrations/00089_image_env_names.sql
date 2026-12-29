-- +goose Up

-- The names of the environment variables an image's configuration sets, never their values,
-- as the scan that listed its packages read them. They tell what an image runs when its
-- packages don't: a .NET app published as a single file lists none, but its base image sets
-- DOTNET_RUNNING_IN_CONTAINER. Null when the scan didn't read them: an agent before 0.24.0
-- made it, or the agent couldn't read the image's registry.
ALTER TABLE sboms ADD COLUMN env_names text[];

-- +goose Down
ALTER TABLE sboms DROP COLUMN env_names;
