-- +goose Up
-- The request log can be narrowed to one gateway key, so the admin UI can
-- answer "what did this key call" without scanning the whole table. Until now
-- only user_id was indexed, and a key filter would have fallen back to a full
-- scan on every page of the list.
CREATE INDEX idx_requests_gateway_key_id ON requests(gateway_key_id);

-- +goose Down
DROP INDEX idx_requests_gateway_key_id ON requests;
