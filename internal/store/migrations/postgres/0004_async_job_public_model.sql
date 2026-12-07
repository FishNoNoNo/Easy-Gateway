-- +goose Up
-- The client-facing model name, so polling and cancel answer with the same
-- `model` the create response carried. Before this the name only lived on the
-- requests row and had to be looked up through request_id.
ALTER TABLE async_jobs ADD COLUMN public_model TEXT NOT NULL DEFAULT '';

-- Backfill tasks created before the column existed. The request row is the
-- authoritative source, and every job has one.
UPDATE async_jobs j
   SET public_model = r.public_model
  FROM requests r
 WHERE r.id = j.request_id AND j.public_model = '';

-- +goose Down
ALTER TABLE async_jobs DROP COLUMN public_model;
