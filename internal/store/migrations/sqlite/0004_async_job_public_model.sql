-- +goose Up
-- The client-facing model name, so polling and cancel answer with the same
-- `model` the create response carried. Before this the name only lived on the
-- requests row and had to be looked up through request_id.
ALTER TABLE async_jobs ADD COLUMN public_model TEXT NOT NULL DEFAULT '';

-- Backfill tasks created before the column existed. The request row is the
-- authoritative source, and every job has one.
UPDATE async_jobs
   SET public_model = COALESCE(
       (SELECT public_model FROM requests WHERE requests.id = async_jobs.request_id), '')
 WHERE public_model = '';

-- +goose Down
ALTER TABLE async_jobs DROP COLUMN public_model;
