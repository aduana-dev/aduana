-- +goose Up

-- What an image runs, such as laravel or nginx, guessed from its SBOM so an app can show a
-- fitting icon. Empty when nothing in the image tells; null until the SBOM has been read.
ALTER TABLE sboms ADD COLUMN tech text;

-- +goose Down
ALTER TABLE sboms DROP COLUMN tech;
