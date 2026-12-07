-- +goose Up
-- The client-facing model name, so polling and cancel answer with the same
-- `model` the create response carried. Before this the name only lived on the
-- requests row and had to be looked up through request_id.
ALTER TABLE async_jobs ADD COLUMN public_model VARCHAR(128) NOT NULL DEFAULT '';

-- Backfill tasks created before the column existed. The request row is the
-- authoritative source, and every job has one.
UPDATE async_jobs j
  JOIN requests r ON r.id = j.request_id
   SET j.public_model = r.public_model
 WHERE j.public_model = '';

-- +goose Down
ALTER TABLE async_jobs DROP COLUMN public_model;
