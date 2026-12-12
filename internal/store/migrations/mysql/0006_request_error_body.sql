-- +goose Up
-- Keep the upstream response body of a failed attempt, verbatim. error_msg is
-- the gateway's extracted message; when an upstream answered in a shape the
-- extractor did not recognise, error_msg is empty and the record said nothing
-- about what came back. error_body closes that gap: it is the raw bytes, never
-- parsed, so any upstream shape is readable after the fact.
ALTER TABLE requests ADD COLUMN error_body LONGTEXT;

-- +goose Down
ALTER TABLE requests DROP COLUMN error_body;
