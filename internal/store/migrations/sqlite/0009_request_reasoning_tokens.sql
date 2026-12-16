-- +goose Up
-- Reasoning tokens are reported by reasoning models as a subset of output
-- tokens (OpenAI's completion_tokens_details.reasoning_tokens, Gemini's
-- thoughtsTokenCount, Responses' output_tokens_details.reasoning_tokens). The
-- usage pipeline already parsed and billed them, but the request row had no
-- column, so reports and the request detail could not show what was spent on
-- reasoning. Existing rows default to 0.
ALTER TABLE requests ADD COLUMN reasoning_tokens INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE requests DROP COLUMN reasoning_tokens;
