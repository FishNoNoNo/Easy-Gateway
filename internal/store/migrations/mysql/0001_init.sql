-- +goose Up
-- Schema version 1. Authoritative DDL for MySQL 8.0+.
-- Keep in sync with internal/store/models.go; TestMigrationsMatchModels enforces it.
--
-- Conventions:
--   * money columns are INTEGER micro-USD (USD base)
--   * timestamps are DATETIME(6) in UTC
--   * JSON columns are LONGTEXT holding a JSON document
--   * string columns are VARCHAR(n) matching the model's size tag: MySQL
--     rejects TEXT in a PRIMARY KEY/UNIQUE/INDEX without a prefix length and
--     rejects DEFAULT on TEXT/BLOB columns.

CREATE TABLE users (
  id            VARCHAR(64)  PRIMARY KEY,
  email         VARCHAR(255) NOT NULL UNIQUE,
  password_hash VARCHAR(255) NOT NULL,
  role          VARCHAR(16)  NOT NULL DEFAULT 'user',
  status        VARCHAR(16)  NOT NULL DEFAULT 'active',
  quota_micros  BIGINT NOT NULL DEFAULT 0,
  used_micros   BIGINT NOT NULL DEFAULT 0,
  rpm_limit     BIGINT NOT NULL DEFAULT 0,
  created_at    DATETIME(6) NOT NULL
);

CREATE TABLE gateway_keys (
  id           VARCHAR(64)  PRIMARY KEY,
  user_id      VARCHAR(64)  NOT NULL,
  name         VARCHAR(128),
  key_prefix   VARCHAR(32)  NOT NULL,
  key_hash     VARCHAR(128) NOT NULL UNIQUE,
  status       VARCHAR(16)  NOT NULL DEFAULT 'active',
  rpm_limit    BIGINT NOT NULL DEFAULT 0,
  quota_micros BIGINT NOT NULL DEFAULT 0,
  used_micros  BIGINT NOT NULL DEFAULT 0,
  expires_at   DATETIME(6),
  created_at   DATETIME(6) NOT NULL
);
CREATE INDEX idx_gateway_keys_user_id ON gateway_keys(user_id);
CREATE INDEX idx_gateway_keys_key_prefix ON gateway_keys(key_prefix);

-- plugins: adapter files discovered on disk. Discovery only; never routed to.
CREATE TABLE plugins (
  id          VARCHAR(64)  PRIMARY KEY,
  name        VARCHAR(128),
  file        VARCHAR(255),
  version     BIGINT NOT NULL DEFAULT 0,
  checksum    VARCHAR(64),
  base_url    VARCHAR(255),
  has_hooks   TINYINT(1) NOT NULL DEFAULT 0,
  model_count BIGINT NOT NULL DEFAULT 0,
  models_json LONGTEXT,
  load_error  LONGTEXT,
  loaded_at   DATETIME(6)
);

-- providers: operator-created instances referencing a plugin.
CREATE TABLE providers (
  id           VARCHAR(64)  PRIMARY KEY,
  display_name VARCHAR(128),
  plugin_id    VARCHAR(64)  NOT NULL,
  enabled      TINYINT(1) NOT NULL DEFAULT 1,
  weight       BIGINT NOT NULL DEFAULT 100,
  priority     BIGINT NOT NULL DEFAULT 0,
  base_url     VARCHAR(255),
  config_json  LONGTEXT,
  created_at   DATETIME(6) NOT NULL
);
CREATE INDEX idx_providers_plugin_id ON providers(plugin_id);

CREATE TABLE provider_keys (
  id                VARCHAR(64)  PRIMARY KEY,
  provider_id       VARCHAR(64)  NOT NULL,
  label             VARCHAR(128),
  secret_enc        LONGBLOB     NOT NULL,
  weight            BIGINT NOT NULL DEFAULT 100,
  max_concurrency   BIGINT NOT NULL DEFAULT 0,
  rpm_limit         BIGINT NOT NULL DEFAULT 0,
  status            VARCHAR(16)  NOT NULL DEFAULT 'active',
  cooldown_until    DATETIME(6),
  last_error        LONGTEXT,
  model_filter_json LONGTEXT,
  created_at        DATETIME(6) NOT NULL
);
CREATE INDEX idx_provider_keys_provider ON provider_keys(provider_id, status);

CREATE TABLE provider_key_leases (
  key_id      VARCHAR(64)  NOT NULL,
  instance_id VARCHAR(128) NOT NULL,
  acquired_at DATETIME(6) NOT NULL,
  expires_at  DATETIME(6) NOT NULL,
  PRIMARY KEY (key_id, instance_id)
);
CREATE INDEX idx_provider_key_leases_expires_at ON provider_key_leases(expires_at);

CREATE TABLE provider_key_oauth (
  key_id           VARCHAR(64) PRIMARY KEY,
  access_token_enc LONGBLOB    NOT NULL,
  expires_at       DATETIME(6) NOT NULL,
  scope            VARCHAR(255)
);

-- models: one row per (provider, model). alias, when set, is the client-visible
-- name and hides id.
CREATE TABLE models (
  provider_id    VARCHAR(64)  NOT NULL,
  id             VARCHAR(128) NOT NULL,
  upstream_id    VARCHAR(128),
  alias          VARCHAR(128),
  kind           VARCHAR(32)  NOT NULL,
  endpoints_json LONGTEXT,
  caps_json      LONGTEXT,
  pricing_json   LONGTEXT,
  raw_json       LONGTEXT,
  enabled        TINYINT(1) NOT NULL DEFAULT 1,
  PRIMARY KEY (provider_id, id)
);
CREATE INDEX idx_models_alias ON models(alias);
CREATE INDEX idx_models_kind ON models(kind);

CREATE TABLE price_overrides (
  id           BIGINT AUTO_INCREMENT PRIMARY KEY,
  provider_id  VARCHAR(64)  NOT NULL,
  model_id     VARCHAR(128) NOT NULL,
  pricing_json LONGTEXT     NOT NULL,
  updated_by   VARCHAR(64),
  updated_at   DATETIME(6) NOT NULL
);
CREATE INDEX idx_price_overrides_provider_id ON price_overrides(provider_id);
CREATE INDEX idx_price_overrides_model_id ON price_overrides(model_id);

CREATE TABLE fx_rates (
  base        VARCHAR(8) NOT NULL,
  quote       VARCHAR(8) NOT NULL,
  captured_at DATETIME(6) NOT NULL,
  rate        DOUBLE NOT NULL,
  source      VARCHAR(32),
  PRIMARY KEY (base, quote, captured_at)
);

CREATE TABLE settings (
  `key`      VARCHAR(128) PRIMARY KEY,
  value_json LONGTEXT,
  updated_at DATETIME(6) NOT NULL
);

CREATE TABLE idempotency_keys (
  `key`         VARCHAR(255) PRIMARY KEY,
  user_id       VARCHAR(64)  NOT NULL,
  request_id    BIGINT       NOT NULL,
  response_json LONGTEXT     NOT NULL,
  status_code   BIGINT       NOT NULL DEFAULT 200,
  expires_at    DATETIME(6)  NOT NULL
);
CREATE INDEX idx_idempotency_keys_user_id ON idempotency_keys(user_id);
CREATE INDEX idx_idempotency_keys_expires_at ON idempotency_keys(expires_at);

CREATE TABLE audit_logs (
  id          BIGINT AUTO_INCREMENT PRIMARY KEY,
  actor       VARCHAR(64),
  action      VARCHAR(64) NOT NULL,
  target      VARCHAR(255),
  detail_json LONGTEXT,
  created_at  DATETIME(6) NOT NULL
);

CREATE TABLE request_payloads (
  request_id BIGINT      NOT NULL,
  created_at DATETIME(6) NOT NULL,
  req_body   LONGBLOB,
  resp_body  LONGBLOB,
  truncated  TINYINT(1) NOT NULL DEFAULT 0,
  PRIMARY KEY (request_id, created_at)
);

CREATE TABLE requests (
  id                 BIGINT AUTO_INCREMENT PRIMARY KEY,
  created_at         DATETIME(6)  NOT NULL,
  trace_id           VARCHAR(64)  NOT NULL,
  instance_id        VARCHAR(128) NOT NULL,
  user_id            VARCHAR(64),
  gateway_key_id     VARCHAR(64),
  public_model       VARCHAR(128) NOT NULL,
  kind               VARCHAR(32)  NOT NULL,
  provider_id        VARCHAR(64),
  model_id           VARCHAR(128),
  provider_key_id    VARCHAR(64),
  status             VARCHAR(16)  NOT NULL,
  http_status        BIGINT NOT NULL DEFAULT 0,
  stream             TINYINT(1) NOT NULL DEFAULT 0,
  retry_count        BIGINT NOT NULL DEFAULT 0,
  latency_ms         BIGINT NOT NULL DEFAULT 0,
  ttfb_ms            BIGINT NOT NULL DEFAULT 0,
  input_tokens       BIGINT NOT NULL DEFAULT 0,
  output_tokens      BIGINT NOT NULL DEFAULT 0,
  cached_tokens      BIGINT NOT NULL DEFAULT 0,
  cache_write_tokens BIGINT NOT NULL DEFAULT 0,
  images             BIGINT NOT NULL DEFAULT 0,
  seconds            DOUBLE NOT NULL DEFAULT 0,
  chars              BIGINT NOT NULL DEFAULT 0,
  units_json         LONGTEXT,
  usage_estimated    TINYINT(1) NOT NULL DEFAULT 0,
  cost_micros        BIGINT NOT NULL DEFAULT 0,
  currency           VARCHAR(8) NOT NULL DEFAULT 'USD',
  fx_rate            DOUBLE,
  pricing_fx_rate    DOUBLE,
  billing_state      VARCHAR(16) NOT NULL DEFAULT 'settled',
  error_scope        VARCHAR(16),
  error_code         VARCHAR(64),
  error_msg          LONGTEXT,
  price_snapshot     LONGTEXT,
  finished_at        DATETIME(6)
);
CREATE INDEX idx_requests_created_at ON requests(created_at);
CREATE INDEX idx_requests_trace_id ON requests(trace_id);
CREATE INDEX idx_requests_user_id ON requests(user_id);
CREATE INDEX idx_requests_public_model ON requests(public_model);

CREATE TABLE async_jobs (
  id               VARCHAR(64) NOT NULL,
  request_id       BIGINT NOT NULL,
  request_created  DATETIME(6) NOT NULL,
  provider_id      VARCHAR(64) NOT NULL,
  plugin_id        VARCHAR(64),
  model_id         VARCHAR(128) NOT NULL,
  provider_key_id  VARCHAR(64) NOT NULL,
  job_id           VARCHAR(255) NOT NULL,
  status           VARCHAR(16) NOT NULL DEFAULT 'queued',
  progress         BIGINT NOT NULL DEFAULT 0,
  seconds          DOUBLE NOT NULL DEFAULT 0,
  size             VARCHAR(32),
  result_json      LONGTEXT,
  error_json       LONGTEXT,
  reserved_micros  BIGINT NOT NULL DEFAULT 0,
  settled_micros   BIGINT NOT NULL DEFAULT 0,
  billing_state    VARCHAR(16) NOT NULL DEFAULT 'reserve',
  lease_owner      VARCHAR(128),
  lease_expires_at DATETIME(6),
  next_poll_at     DATETIME(6) NOT NULL,
  attempt          BIGINT NOT NULL DEFAULT 0,
  user_id          VARCHAR(64),
  created_at       DATETIME(6) NOT NULL,
  finished_at      DATETIME(6),
  PRIMARY KEY (id)
);
CREATE INDEX idx_async_jobs_request_id ON async_jobs(request_id);
CREATE INDEX idx_async_jobs_status ON async_jobs(status);
CREATE INDEX idx_async_jobs_next_poll_at ON async_jobs(next_poll_at);
CREATE INDEX idx_async_jobs_user_id ON async_jobs(user_id);

CREATE TABLE admin_refresh_tokens (
  id         VARCHAR(64) PRIMARY KEY,
  user_id    VARCHAR(64) NOT NULL,
  token_hash VARCHAR(128) NOT NULL UNIQUE,
  family     VARCHAR(64) NOT NULL,
  expires_at DATETIME(6) NOT NULL,
  used_at    DATETIME(6),
  revoked_at DATETIME(6),
  created_at DATETIME(6) NOT NULL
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
