-- +goose Up
-- Rename the media length column from seconds to duration. `seconds` is the
-- unit; `duration` is the quantity, and every other field in the row (tokens,
-- images, chars) names the quantity too.
--
-- The rename preserves data: RENAME COLUMN moves the values, unlike
-- ADD+UPDATE+DROP which would need a backfill and could lose rows written
-- between the two statements.
ALTER TABLE requests RENAME COLUMN seconds TO duration;
ALTER TABLE async_jobs RENAME COLUMN seconds TO duration;

-- +goose Down
ALTER TABLE async_jobs RENAME COLUMN duration TO seconds;
ALTER TABLE requests RENAME COLUMN duration TO seconds;
