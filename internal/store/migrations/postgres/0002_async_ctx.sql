-- +goose Up
-- Freeze the adapter ctx at creation so poll/cancel/content restore it.
ALTER TABLE async_jobs ADD COLUMN ctx_snapshot TEXT;

-- +goose Down
ALTER TABLE async_jobs DROP COLUMN ctx_snapshot;
