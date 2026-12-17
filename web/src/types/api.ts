// Types mirror the gateway's snake_case JSON. The contract test on the Go side
// and `npm run typecheck` guard against drift.

// ---- envelopes ----

export interface Page<T> {
  items: T[]
  total: number
  page: number
  page_size: number
}

// ---- auth ----

export interface LoginResponse {
  user_id: string
  role: string
  /** Access token lifetime in seconds; drives the proactive refresh timer. */
  expires_in: number
}

// ---- overview ----

export interface OverviewSummary {
  requests: number
  success: number
  failed: number
  pending: number
  cost_micros: number
  avg_latency_ms: number
  max_latency_ms: number
  avg_ttfb_ms: number
  input_tokens: number
  output_tokens: number
  /** Subsets of input_tokens, not extra tokens. */
  cached_tokens: number
  cache_write_tokens: number
  /** Subset of output_tokens, not extra tokens. */
  reasoning_tokens: number
  stream_requests: number
  retried_requests: number
  retry_attempts: number
  images: number
  media_seconds: number
  chars: number
  estimated_usage: number
  success_rate: number
  error_rate: number
  /** cached_tokens / input_tokens. */
  cache_hit_rate: number
  throughput_rps: number
}

export interface SeriesBucket {
  t: string
  count: number
  cost_micros: number
  error: number
  input_tokens: number
  output_tokens: number
  /** Subsets of input_tokens / output_tokens, not extra tokens. */
  cached_tokens: number
  cache_write_tokens: number
  reasoning_tokens: number
  avg_latency_ms: number
}

export interface ModelUsage {
  public_model: string
  count: number
  errors: number
  cost_micros: number
  avg_latency_ms: number
  input_tokens: number
  output_tokens: number
  cached_tokens: number
  cache_write_tokens: number
  reasoning_tokens: number
}

export interface FailureRow {
  public_model: string
  provider_id: string
  count: number
  error_code: string
}

export interface KindUsage {
  kind: string
  count: number
  errors: number
  cost_micros: number
  input_tokens: number
  output_tokens: number
  reasoning_tokens: number
}

export interface ErrorScopeUsage {
  scope: string
  count: number
}

/** One bar of the latency histogram. upper_ms == 0 is the open tail bucket. */
export interface LatencyBucket {
  upper_ms: number
  count: number
}

export interface ProviderUsage {
  provider_id: string
  count: number
  errors: number
  cost_micros: number
  avg_latency_ms: number
}

export interface UserUsage {
  user_id: string
  count: number
  cost_micros: number
  input_tokens: number
  output_tokens: number
}

export interface Breaker {
  provider_id: string
  model_id: string
  endpoint: string
  state: string
  failure_rate: number
  consecutive_fails: number
}

export interface RoutingEntry {
  name: string
  kind: string
  targets: string[]
}

/** One weekday×hour bucket of the activity heatmap. Weekday 0 = Sunday. */
export interface ActivityCell {
  weekday: number
  hour: number
  count: number
  cost_micros: number
  errors: number
}

/** One user → model → provider flow for the sankey diagram. */
export interface FlowRow {
  user_id: string
  public_model: string
  provider_id: string
  count: number
  cost_micros: number
  input_tokens: number
  output_tokens: number
}

export interface Overview {
  range: string
  summary: OverviewSummary
  series: SeriesBucket[]
  top_models: ModelUsage[]
  top_failures: FailureRow[]
  kinds: KindUsage[]
  error_scopes: ErrorScopeUsage[]
  latency: LatencyBucket[]
  providers: ProviderUsage[]
  /** Global tenant ranking; empty for a non-admin or a scoped view. */
  top_users: UserUsage[]
  /** Last 30 days, independent of `range`. */
  heatmap: ActivityCell[]
  /** Admin only. */
  flows: FlowRow[]
  breakers: Breaker[]
  routing: RoutingEntry[]
}

// ---- public landing page ----

/** Facts the landing page shows before sign-in. Never carries keys or tenants. */
export interface PublicInfo {
  version: string
  providers: number
  provider_total: number
  plugins: number
  models: number
  model_rows: number
  kinds: number
  kind_names: string[]
  users: number
  active_keys: number
  requests_total: number
  base_path: string
  endpoints: string[]
}

// ---- providers ----

/** A provider instance created from a plugin. Several may share one plugin. */
export interface Provider {
  id: string
  display_name: string
  plugin_id: string
  plugin_name?: string
  plugin_file?: string
  plugin_version?: number
  plugin_base_url?: string
  enabled: boolean
  weight: number
  priority: number
  /** Overrides the plugin's declared base URL when non-empty. */
  base_url: string
  in_memory: boolean
  has_hooks: boolean
  models: number
  load_error?: string
  created_at: string
  today_requests?: number
  today_cost_micros?: number
}

/** An adapter file: what the server CAN run. Having one does not mean it is used. */
export interface Plugin {
  id: string
  name: string
  file: string
  version: number
  base_url: string
  has_hooks: boolean
  model_count: number
  /** Declared models, decoded by the server. */
  models_json: unknown
  load_error: string
  loaded_at?: string | null
  provider_count: number
}

/**
 * One model a plugin declares right now, read from the in-memory adapter. This
 * is the catalogue the operator picks from; it is not the models table.
 */
export interface PluginModel {
  id: string
  upstream_id: string
  kind: string
  caps?: Record<string, boolean>
  endpoints?: unknown[]
}

export interface ProviderKey {  id: string
  provider_id: string
  label: string
  weight: number
  max_concurrency: number
  rpm_limit: number
  status: string
  cooldown_until: string | null
  last_error: string
}

// ---- models ----

/**
 * A model declared by a provider. `name` is the client-visible name: the alias
 * when set, otherwise the id. Several providers may declare the same name, in
 * which case requests split by provider weight/priority.
 */
export interface ModelEndpoint {
  /** The name the adapter declared, often empty. */
  name: string
  /** The breaker registry's key: the declared name, else "format:path". */
  key: string
  /** Declared wire format; empty means the adapter left it at the default. */
  format: string
  path: string
  method: string
}

export interface ModelView {
  provider_id: string
  id: string
  upstream_id: string
  alias: string
  name: string
  kind: string
  enabled: boolean
  provider_name: string
  weight: number
  priority: number
  provider_ok: boolean
  /** The declared failover chain; each name is the breaker registry's key. */
  endpoints: ModelEndpoint[]
}

// ---- users & API keys ----

export interface User {
  id: string
  email: string
  role: string
  status: string
  quota_micros: number
  used_micros: number
  rpm_limit: number
  created_at: string
  key_count?: number
  today_requests?: number
  today_cost_micros?: number
  last_seen?: string
}

export interface UserDetail {
  user: User
  summary: {
    key_count: number
    today_requests: number
    today_cost_micros: number
    last_seen: string
  }
  keys: Page<ApiKey>
  requests: Page<RequestRow>
}

export interface ApiKey {
  id: string
  user_id: string
  user_email: string
  name: string
  prefix: string
  /** "api" for client keys, "playground" for the account's test key. */
  purpose: string
  status: string
  rpm_limit: number
  quota_micros: number
  used_micros: number
  expires_at?: string
  created_at: string
}

export interface Profile {
  id: string
  email: string
  role: string
  status: string
  quota_micros: number
  used_micros: number
  rpm_limit: number
  created_at: string
}

export interface IssuedKey {
  id: string
  key: string
  prefix: string
}

// ---- requests ----

// RequestRow is one list row: what the table renders. The heavy JSON columns
// (price_snapshot, units_json) are only sent by the detail endpoint.
export interface RequestRow {
  id: number
  created_at: string
  trace_id: string
  user_id?: string
  gateway_key_id?: string
  public_model: string
  kind: string
  provider_id?: string
  model_id?: string
  status: string
  http_status: number
  stream: boolean
  retry_count: number
  latency_ms: number
  ttfb_ms: number
  input_tokens: number
  output_tokens: number
  cached_tokens: number
  cache_write_tokens: number
  reasoning_tokens: number
  images: number
  duration: number
  chars: number
  usage_estimated: boolean
  cost_micros: number
  currency: string
  billing_state: string
  error_scope?: string
  error_code?: string
  error_msg?: string
  finished_at?: string | null
}

// RequestDetail extends a row with the fields only the detail endpoint sends.
// The JSON columns arrive as parsed values (store.JSON marshals the document),
// never as base64 strings.
export interface RequestDetail extends RequestRow {
  instance_id: string
  provider_key_id?: string
  // The upstream response body of a failed attempt, verbatim.
  error_body?: string
  units_json?: unknown
  fx_rate?: number | null
  pricing_fx_rate?: number | null
  price_snapshot?: unknown
}

// ---- settings, fx, audit ----

export interface Settings {
  [key: string]: unknown
}

export interface FXRate {
  base: string
  quote: string
  rate: number
  source: string
  captured_at: string
}

export interface AuditEntry {
  id: number
  actor: string
  action: string
  target: string
  created_at: string
}

// AuditDetail carries the detail document, decoded by the server.
export interface AuditDetail extends AuditEntry {
  detail_json?: unknown
}

// ---- playground ----

export interface PlaygroundModel {
  name: string
  kind: string
  caps: Record<string, boolean>
}

export type Kind =
  | 'chat'
  | 'embedding'
  | 'image'
  | 'speech'
  | 'transcription'
  | 'translation'
  | 'video'
  | 'rerank'
  | 'moderation'
  | 'raw'
