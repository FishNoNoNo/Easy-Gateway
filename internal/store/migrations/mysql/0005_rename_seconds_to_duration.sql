-- +goose Up
-- Rename the media length column from seconds to duration. `seconds` is the
-- unit; `duration` is the quantity, and every other field in the row (tokens,
-- images, chars) names the quantity too.
--
-- RENAME COLUMN requires MySQL 8.0+ and preserves the data in place.
ALTER TABLE requests RENAME COLUMN seconds TO duration;
ALTER TABLE async_jobs RENAME COLUMN seconds TO duration;

-- +goose Down
ALTER TABLE async_jobs RENAME COLUMN duration TO seconds;
ALTER TABLE requests RENAME COLUMN duration TO seconds;
