-- +goose Up
-- Per-account test key for the admin playground. The purpose column separates
-- it from client keys; secret_enc holds the encrypted plaintext of test keys
-- only, so the playground can call /v1 as the signed-in user.
ALTER TABLE gateway_keys ADD COLUMN purpose TEXT NOT NULL DEFAULT 'api';
ALTER TABLE gateway_keys ADD COLUMN secret_enc BYTEA;

-- +goose Down
ALTER TABLE gateway_keys DROP COLUMN secret_enc;
ALTER TABLE gateway_keys DROP COLUMN purpose;
