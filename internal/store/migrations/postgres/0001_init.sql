-- +goose Up
-- Schema version 1. Authoritative DDL for PostgreSQL 13+.
-- Keep in sync with internal/store/models.go; TestSchemaMatchesModels enforces it.
--
-- Conventions:
--   * money columns are INTEGER micro-USD (USD base)
--   * timestamps are TIMESTAMPTZTZ in UTC
--   * JSON columns are TEXT holding a JSON document

CREATE TABLE users (
  id            TEXT    PRIMARY KEY,
  email         TEXT    NOT NULL UNIQUE,
  password_hash TEXT    NOT NULL,
  role          TEXT    NOT NULL DEFAULT 'user',
  status        TEXT    NOT NULL DEFAULT 'active',
  quota_micros  BIGINT NOT NULL DEFAULT 0,
  used_micros   BIGINT NOT NULL DEFAULT 0,
  rpm_limit     BIGINT NOT NULL DEFAULT 0,
  created_at    TIMESTAMPTZ NOT NULL
);

CREATE TABLE gateway_keys (
  id           TEXT    PRIMARY KEY,
  user_id      TEXT    NOT NULL,
  name         TEXT,
  key_prefix   TEXT    NOT NULL,
  key_hash     TEXT    NOT NULL UNIQUE,
  status       TEXT    NOT NULL DEFAULT 'active',
  rpm_limit    BIGINT NOT NULL DEFAULT 0,
  quota_micros BIGINT NOT NULL DEFAULT 0,
  used_micros  BIGINT NOT NULL DEFAULT 0,
  expires_at   TIMESTAMPTZ,
  created_at   TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_gateway_keys_user_id ON gateway_keys(user_id);
CREATE INDEX idx_gateway_keys_key_prefix ON gateway_keys(key_prefix);

-- plugins: adapter files discovered on disk. Discovery only; never routed to.
CREATE TABLE plugins (
  id          TEXT    PRIMARY KEY,
  name        TEXT,
  file        TEXT,
  version     BIGINT NOT NULL DEFAULT 0,
  checksum    TEXT,
  base_url    TEXT,
  has_hooks   BOOLEAN NOT NULL DEFAULT false,
  model_count BIGINT NOT NULL DEFAULT 0,
  models_json TEXT,
  load_error  TEXT,
  loaded_at   TIMESTAMPTZ
);

-- providers: operator-created instances referencing a plugin.
CREATE TABLE providers (
  id           TEXT    PRIMARY KEY,
  display_name TEXT,
  plugin_id    TEXT    NOT NULL,
  enabled      BOOLEAN NOT NULL DEFAULT true,
  weight       BIGINT NOT NULL DEFAULT 100,
  priority     BIGINT NOT NULL DEFAULT 0,
  base_url     TEXT,
  config_json  TEXT,
  created_at   TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_providers_plugin_id ON providers(plugin_id);

CREATE TABLE provider_keys (
  id               TEXT    PRIMARY KEY,
  provider_id      TEXT    NOT NULL,
  label            TEXT,
  secret_enc       BYTEA    NOT NULL,
  weight           BIGINT NOT NULL DEFAULT 100,
  max_concurrency  BIGINT NOT NULL DEFAULT 0,
  rpm_limit        BIGINT NOT NULL DEFAULT 0,
  status           TEXT    NOT NULL DEFAULT 'active',
  cooldown_until   TIMESTAMPTZ,
  last_error       TEXT,
  model_filter_json TEXT,
  created_at       TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_provider_keys_provider ON provider_keys(provider_id, status);

CREATE TABLE provider_key_leases (
  key_id      TEXT NOT NULL,
  instance_id TEXT NOT NULL,
  acquired_at TIMESTAMPTZ NOT NULL,
  expires_at  TIMESTAMPTZ NOT NULL,
  PRIMARY KEY (key_id, instance_id)
);
CREATE INDEX idx_provider_key_leases_expires_at ON provider_key_leases(expires_at);

CREATE TABLE provider_key_oauth (
  key_id           TEXT PRIMARY KEY,
  access_token_enc BYTEA NOT NULL,
  expires_at       TIMESTAMPTZ NOT NULL,
  scope            TEXT
);

-- models: one row per (provider, model). alias, when set, is the client-visible
-- name and hides id.
CREATE TABLE models (
  provider_id    TEXT    NOT NULL,
  id             TEXT    NOT NULL,
  upstream_id    TEXT,
  alias          TEXT,
  kind           TEXT    NOT NULL,
  endpoints_json TEXT,
  caps_json      TEXT,
  pricing_json   TEXT,
  raw_json       TEXT,
  enabled        BOOLEAN NOT NULL DEFAULT true,
  PRIMARY KEY (provider_id, id)
);
CREATE INDEX idx_models_alias ON models(alias);
CREATE INDEX idx_models_kind ON models(kind);

CREATE TABLE price_overrides (
  id          BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  provider_id TEXT    NOT NULL,
  model_id    TEXT    NOT NULL,
  pricing_json TEXT   NOT NULL,
  updated_by  TEXT,
  updated_at  TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_price_overrides_provider_id ON price_overrides(provider_id);
CREATE INDEX idx_price_overrides_model_id ON price_overrides(model_id);

CREATE TABLE fx_rates (
  base        TEXT NOT NULL,
  quote       TEXT NOT NULL,
  captured_at TIMESTAMPTZ NOT NULL,
  rate        DOUBLE PRECISION NOT NULL,
  source      TEXT,
  PRIMARY KEY (base, quote, captured_at)
);

CREATE TABLE settings (
  key        TEXT PRIMARY KEY,
  value_json TEXT,
  updated_at TIMESTAMPTZ NOT NULL
);

CREATE TABLE idempotency_keys (
  key           TEXT PRIMARY KEY,
  user_id       TEXT NOT NULL,
  request_id    BIGINT NOT NULL,
  response_json TEXT NOT NULL,
  status_code   BIGINT NOT NULL DEFAULT 200,
  expires_at    TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_idempotency_keys_user_id ON idempotency_keys(user_id);
CREATE INDEX idx_idempotency_keys_expires_at ON idempotency_keys(expires_at);

CREATE TABLE audit_logs (
  id          BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  actor       TEXT,
  action      TEXT NOT NULL,
  target      TEXT,
  detail_json TEXT,
  created_at  TIMESTAMPTZ NOT NULL
);

CREATE TABLE request_payloads (
  request_id BIGINT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL,
  req_body   BYTEA,
  resp_body  BYTEA,
  truncated  BOOLEAN NOT NULL DEFAULT false,
  PRIMARY KEY (request_id, created_at)
);

CREATE TABLE requests (
  id                 BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  created_at         TIMESTAMPTZ NOT NULL,
  trace_id           TEXT    NOT NULL,
  instance_id        TEXT    NOT NULL,
  user_id            TEXT,
  gateway_key_id     TEXT,
  public_model       TEXT    NOT NULL,
  kind               TEXT    NOT NULL,
  provider_id        TEXT,
  model_id           TEXT,
  provider_key_id    TEXT,
  status             TEXT    NOT NULL,
  http_status        BIGINT NOT NULL DEFAULT 0,
  stream             BOOLEAN NOT NULL DEFAULT false,
  retry_count        BIGINT NOT NULL DEFAULT 0,
  latency_ms         BIGINT NOT NULL DEFAULT 0,
  ttfb_ms            BIGINT NOT NULL DEFAULT 0,
  input_tokens       BIGINT NOT NULL DEFAULT 0,
  output_tokens      BIGINT NOT NULL DEFAULT 0,
  cached_tokens      BIGINT NOT NULL DEFAULT 0,
  cache_write_tokens BIGINT NOT NULL DEFAULT 0,
  images             BIGINT NOT NULL DEFAULT 0,
  seconds            DOUBLE PRECISION    NOT NULL DEFAULT 0,
  chars              BIGINT NOT NULL DEFAULT 0,
  units_json         TEXT,
  usage_estimated    BOOLEAN NOT NULL DEFAULT false,
  cost_micros        BIGINT NOT NULL DEFAULT 0,
  currency           TEXT    NOT NULL DEFAULT 'USD',
  fx_rate            DOUBLE PRECISION,
  pricing_fx_rate    DOUBLE PRECISION,
  billing_state      TEXT    NOT NULL DEFAULT 'settled',
  error_scope        TEXT,
  error_code         TEXT,
  error_msg          TEXT,
  price_snapshot     TEXT,
  finished_at        TIMESTAMPTZ
);
CREATE INDEX idx_requests_created_at ON requests(created_at);
CREATE INDEX idx_requests_trace_id ON requests(trace_id);
CREATE INDEX idx_requests_user_id ON requests(user_id);
CREATE INDEX idx_requests_public_model ON requests(public_model);

CREATE TABLE async_jobs (
  id               TEXT    PRIMARY KEY,
  request_id       BIGINT NOT NULL,
  request_created TIMESTAMPTZ NOT NULL,
  provider_id      TEXT    NOT NULL,
  plugin_id        TEXT,
  model_id         TEXT    NOT NULL,
  provider_key_id  TEXT    NOT NULL,
  job_id           TEXT    NOT NULL,
  status           TEXT    NOT NULL DEFAULT 'queued',
  progress         BIGINT NOT NULL DEFAULT 0,
  seconds          DOUBLE PRECISION    NOT NULL DEFAULT 0,
  size             TEXT,
  result_json      TEXT,
  error_json       TEXT,
  reserved_micros  BIGINT NOT NULL DEFAULT 0,
  settled_micros   BIGINT NOT NULL DEFAULT 0,
  billing_state    TEXT    NOT NULL DEFAULT 'reserve',
  lease_owner      TEXT,
  lease_expires_at TIMESTAMPTZ,
  next_poll_at     TIMESTAMPTZ NOT NULL,
  attempt          BIGINT NOT NULL DEFAULT 0,
  user_id          TEXT,
  created_at       TIMESTAMPTZ NOT NULL,
  finished_at      TIMESTAMPTZ
);
CREATE INDEX idx_async_jobs_request_id ON async_jobs(request_id);
CREATE INDEX idx_async_jobs_status ON async_jobs(status);
CREATE INDEX idx_async_jobs_next_poll_at ON async_jobs(next_poll_at);
CREATE INDEX idx_async_jobs_user_id ON async_jobs(user_id);

CREATE TABLE admin_refresh_tokens (
  id         TEXT PRIMARY KEY,
  user_id    TEXT NOT NULL,
  token_hash TEXT NOT NULL UNIQUE,
  family     TEXT NOT NULL,
  expires_at TIMESTAMPTZ NOT NULL,
  used_at    TIMESTAMPTZ,
  revoked_at TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_admin_refresh_tokens_user_id ON admin_refresh_tokens(user_id);
CREATE INDEX idx_admin_refresh_tokens_family ON admin_refresh_tokens(family);
CREATE INDEX idx_admin_refresh_tokens_expires_at ON admin_refresh_tokens(expires_at);

-- +goose Down
DROP TABLE IF EXISTS admin_refresh_tokens;
DROP TABLE IF EXISTS async_jobs;
DROP TABLE IF EXISTS requests;
DROP TABLE IF EXISTS request_payloads;
DROP TABLE IF EXISTS audit_logs;
DROP TABLE IF EXISTS idempotency_keys;
DROP TABLE IF EXISTS settings;
DROP TABLE IF EXISTS fx_rates;
DROP TABLE IF EXISTS price_overrides;
DROP TABLE IF EXISTS models;
DROP TABLE IF EXISTS provider_key_oauth;
DROP TABLE IF EXISTS provider_key_leases;
DROP TABLE IF EXISTS provider_keys;
DROP TABLE IF EXISTS providers;
DROP TABLE IF EXISTS plugins;
DROP TABLE IF EXISTS gateway_keys;
DROP TABLE IF EXISTS users;
