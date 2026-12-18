/**
 * easy-gateway 供应商适配器类型定义（apiVersion 1）
 *
 * 只在编辑器生效，网关运行时不加载。用法：在 .js 顶部加
 *   /// <reference path="./easy-gateway.d.ts" />
 * 钩子顺序与时序见 docs/dev/design.md。
 *
 * 七个钩子，按"谁在发起"分成两层：
 *
 *   客户端层（一个客户端请求各一次）
 *     onClientRequest      请求刚到达，整理请求 / 预扣（每个请求只跑一次）
 *     beforeResponseClient 返回客户端前，整理响应体
 *   上游层（每次打上游各一次）
 *     beforeRequestUpstream 打上游前，整理请求体
 *     afterRequestUpstream  上游返回后，整理响应 / 声明任务
 *   独立
 *     onUpstreamCallback   上游回调
 *     beforeSettle         结算
 *     onError              错误映射
 *
 * 同一钩子被多个阶段复用时，用 ctx.stage 分流，不需要为每个阶段写一份。
 */

// ============================================================================
// 基础类型
// ============================================================================

declare type Kind =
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

declare type JobStatus =
  | 'queued'
  | 'in_progress'
  | 'completed'
  | 'failed'
  | 'canceled'
  | 'expired'

/** 金额单位：整数微美元（1e-6 USD）。 */
declare type MicroUSD = number

// ============================================================================
// 钩子名
// ============================================================================

declare type HookName =
  // 客户端层
  | 'onClientRequest'
  | 'beforeResponseClient'
  // 上游层
  | 'beforeRequestUpstream'
  | 'afterRequestUpstream'
  // 独立
  | 'onUpstreamCallback'
  | 'beforeSettle'
  | 'onError'

/** ctx.stage：当前这次调用处于哪一段。由入口决定，适配器只读。 */
declare type Stage =
  /** POST 任务的收尾渲染（intake 已在该 POST 里跑过；第一次上游请求由 worker 稍后发出） */
  | 'create'
  /** 普通入口：一次上游请求就是答案 */
  | 'sync'
  /** 客户端读任务：只查任务表，不打上游 */
  | 'query'
  /** worker 轮询上游 */
  | 'poll'
  /** 上游回调 */
  | 'callback'
  /** 结算 */
  | 'settle'

// ============================================================================
// 用量与计价
// ============================================================================

declare interface Usage {
  /** 总输入 token（含缓存读写）；cached / cacheWrite 是它的子集 */
  input?: number
  output?: number
  /** input 中命中缓存读的部分 */
  cached?: number
  /** input 中本次写入缓存的部分 */
  cacheWrite?: number
  reasoning?: number
  images?: number
  duration?: number
  chars?: number
  /** 自定义维度，配合 pricing.perUnit 使用 */
  units?: Record<string, number>
  /** 上游原始 usage 对象（未做规范化映射），非常规字段从这里取 */
  rawUsage?: Record<string, any>
}

declare interface Pricing {
  /** 价格的书写币种；结算统一折 USD */
  currency?: 'USD' | 'CNY'
  inputPerMTok?: number
  outputPerMTok?: number
  cachedInputPerMTok?: number
  cacheWritePerMTok?: number
  reasoningPerMTok?: number
  /** 键为 "尺寸" 或 "尺寸/质量"，如 {'1024x1024': 0.04} */
  perImage?: Record<string, number>
  perSecond?: number
  perChar?: number
  perRequest?: number
  perUnit?: { name: string; price: number; usageField: string }
  /** 异步任务终态失败是否退还预扣，默认 true */
  refundOnFailure?: boolean
}

/** ctx.pricing：已按汇率折算、以微美元/单位表示的价格 */
declare interface ResolvedPricing {
  /** 模型声明币种的微单位；currency 给出币种 */
  currency?: string
  /** 微美元 / 1 token（数值上等于 USD/1M token 的标价） */
  inputPerMTok?: number
  outputPerMTok?: number
  cachedInputPerMTok?: number
  cacheWritePerMTok?: number
  reasoningPerMTok?: number
  /** 微美元 / 张，键为 "尺寸" 或 "尺寸/质量" */
  perImage?: Record<string, number>
  /** 微美元 / 秒 */
  perSecond?: number
  /** 微美元 / 字符 */
  perChar?: number
  /** 微美元 / 次 */
  perRequest?: number
  perUnit?: { name: string; price: number; usageField: string }
  refundOnFailure?: boolean
}

declare interface Quote {
  /** 金额，单位是 currency 的百万分之一（USD 即微美元） */
  micros: MicroUSD
  /** 金额的书写币种，缺省 USD */
  currency?: 'USD' | 'CNY'
  breakdown?: Record<string, number>
}

/**
 * 声明式用量路径，缺省时按 format 的形状自动解析。
 * 路径语法：点号 + 数组下标，如 'data.usage.prompt_tokens'
 */
declare interface UsagePath {
  input?: string
  output?: string
  cached?: string
  cacheWrite?: string
  reasoning?: string
  audioDuration?: string
  chars?: string
  images?: string
  /** 流式事件中 usage 对象所在路径，默认 'usage' */
  streamEvent?: string
  /** 从响应头取用量，如 { input: 'x-usage-input-tokens' } */
  headers?: Partial<Record<'input' | 'output' | 'cached', string>>
}

// ============================================================================
// 错误
// ============================================================================

declare type ErrorClass =
  | 'client'
  | 'auth'
  | 'rate'
  | 'overload'
  | 'network'
  | 'timeout'
  | 'invalid_request'
  | 'model_not_found'
  | 'content'
  | 'adapter'
  | 'capability'
  | 'upstream'

declare type ErrorScope =
  | 'key'
  | 'target'
  | 'provider'
  | 'upstream'
  | 'client'
  | 'gateway'

declare interface ErrorMapping {
  class?: ErrorClass
  /** 稳定错误码，如 'context_length_exceeded' */
  code?: string
  /** 覆盖默认的可重试判定 */
  retriable?: boolean
  scope?: ErrorScope
}

// ============================================================================
// 出站请求 / 响应槽位
// ============================================================================

declare interface RequestSlot {
  /** 绝对 URL */
  url: string
  /** ProviderSpec.baseUrl */
  readonly baseUrl: string
  method: string
  /** 大小写不敏感：读写都可以用小写拼写，已存在的 key 不会被重复添加 */
  headers: Record<string, string>
  query: Record<string, string>
  /** 序列化前的对象；二进制响应由 Go 处理 */
  body: any
  /**
   * body 实际所属的线格式：openai | anthropic | responses | gemini。
   * 等于当前端点的 format；钩子据此判断自己拿到的是哪种形状，不必猜字段名。
   */
  readonly format: 'openai' | 'anthropic' | 'responses' | 'gemini'
}

declare interface ResponseSlot {
  status: number
  headers: Record<string, string>
  /** 内容为 JSON 时已解析 */
  json?: any
  /** 原始文本 */
  text?: string
  /** 保留字段，Go 不读 */
  canonical?: any
}

/**
 * 钩子返回此结构时，Go 用它覆盖 ctx.request 上的同名字段。
 * 用于 beforeRequestUpstream。
 */
declare interface OutboundRequest {
  /** 绝对 URL，与 path 二选一 */
  url?: string
  /** 相对 baseUrl 的路径 */
  path?: string
  method?: string
  headers?: Record<string, string>
  query?: Record<string, string>
  body?: any
  /** 沿用 canonical body，只改 model */
  passthrough?: boolean
}

// ============================================================================
// 异步任务
// ============================================================================

declare interface AsyncCtx {
  /** 上游任务 id */
  jobId?: string
  status?: JobStatus
  progress?: number
  urls?: string[]
  duration?: number
  size?: string
  /** 网关生成的回调地址 */
  callbackUrl?: string
  /** 第几次轮询，从 1 开始 */
  attempt?: number
  previousStatus?: JobStatus
  /** 适配器自用的标记：上游要用 content 端点另取结果。Go 只透传，不做处理 */
  needsContent?: boolean
  /** 置 true 让 Go 现在就结算（即使没给终态） */
  settle?: boolean
  /** 本次请求是否异步（兼容字段；任务式入口恒为 true） */
  enabled?: boolean
}

declare interface AsyncCreateResult {
  /** 上游任务 id；有了它 Go 就接管轮询 */
  jobId?: string
  status?: JobStatus
  progress?: number
  /** 上游一次就答完时的产物 */
  urls?: string[]
  duration?: number
  size?: string
  error?: { code?: string; message?: string }
  /** 置 true 让 Go 现在结算 */
  settle?: boolean
  /** 适配器自定义原样数据，Go 不读 */
  raw?: any
  /** 本次上游响应里的用量（可选） */
  usage?: Usage
}

declare interface AsyncPollResult extends AsyncCreateResult {
  /** 适配器自用的标记：上游要用 content 端点另取结果。Go 只透传，不做处理 */
  needsContent?: boolean
}

/** onUpstreamCallback 的 ctx.callback */
declare interface WebhookSlot {
  /** 解析后的 JSON；非 JSON 回调为 undefined */
  body?: any
  /** 原始 body */
  text: string
  headers: Record<string, string>
  query: Record<string, string>
  /** /webhook/{jobId} 之后的额外路径 */
  rest: string
}

/** onUpstreamCallback 的返回值，与 AsyncPollResult 同形 */
declare interface WebhookResult extends AsyncPollResult {
  /** 创建时没拿到上游 ID 时补写 */
  jobId?: string
}

// ============================================================================
// 钩子
// ============================================================================

declare interface Ctx {
  // ---- 只读：Go 提供，改了无效 ----
  readonly traceId: string
  /** 当前阶段；同一钩子被多个阶段复用时据此分流 */
  readonly stage: Stage
  readonly attempt: number
  readonly kind: Kind
  readonly stream: boolean
  readonly requestId: string
  readonly userId?: string
  readonly key: { id: string; label: string; prefix: string; config: object; secret?: string }
  // secret 仅在 spec.exposeSecret === true 时存在，否则为 undefined
  readonly provider: { id: string; baseUrl: string; config: object }
  readonly model: { upstreamId: string; publicName: string; kind: Kind; baseUrl: string }
  readonly rawBody: string
  readonly rawHeaders: Record<string, string>
  // 客户端这次调用的公开请求；响应侧钩子据此区分创建 / 状态查询 / 取产物
  readonly client: {
    method: string
    path: string
    query: Record<string, string>
    headers: Record<string, string>
    /** 客户端入站协议：openai（含 /v1/chat/completions）| anthropic（/v1/messages）| responses（/v1/responses）| gemini（/v1beta/models/*） */
    format: 'openai' | 'anthropic' | 'responses' | 'gemini'
  }
  // 网关侧的任务对象（只读）：id / model / status / progress / result / createdAt。
  readonly task?: TaskSlot
  readonly pricing?: ResolvedPricing

  // ---- 可写：钩子改了，Go 立刻生效 ----
  request: RequestSlot
  /** 入站 canonical 请求体（可写；onClientRequest 的返回值与它等价） */
  body: any
  state: object
  response?: ResponseSlot
  usage?: Usage
  quote?: Quote
  /** 异步任务预扣；onClientRequest 写入 */
  reserve?: { micros: number; currency?: 'USD' | 'CNY'; reason?: string }
  async: AsyncCtx
  /** 仅 onUpstreamCallback 内存在：上游回调原文 */
  callback?: WebhookSlot
  stop?: boolean
  error?: { status?: number; code?: string; message?: string }
}

declare interface TaskSlot {
  id: string
  object: string
  model: string
  status: JobStatus
  progress: number
  duration: number
  size?: string
  result?: string[]
  createdAt: number
  finishedAt?: number
  error?: { code?: string; message?: string }
}

declare interface ProviderSpec {
  apiVersion: 1
  id: string
  name: string
  /** 默认上游地址，可省略；省略时创建/修改供应商必须填写覆盖地址 */
  baseUrl?: string
  auth?: AuthSpec
  headers?: Record<string, string>
  defaultTimeoutMs?: number
  autoExpose?: boolean
  defaultWeight?: number
  exposeSecret?: boolean
  asyncDefaults?: { intervalMs?: number; maxIntervalMs?: number; timeoutMs?: number }
  headerRules?: HeaderRules
  models: ModelSpec[]

  /** 本供应商用到的钩子；写了就是白名单，加载时校验"声明/实现一致" */
  hooks?: HookName[]

  // ---- 客户端层 ----
  /**
   * 客户端请求刚到达时跑，每个客户端请求只跑一次。ctx.body 是本次客户端请求体；
   * 返回 { body } 或就地改 ctx.body 都能生效。任务式入口在这里写 ctx.reserve 预扣。
   *
   * 不跑的场合：POST 任务的收尾渲染（stage='create' 时 intake 已在创建时跑过），
   * 以及 worker 自己发起的 create / poll / settle（没有客户端请求）。
   */
  onClientRequest?(ctx: Ctx): { body?: any } | void
  /**
   * 返回客户端前。返回值是客户端响应体：
   *  - query / create：返回值合并到 canonical 任务对象之上
   *  - sync：返回值作为响应体；音频类（speech / transcription / translation）的 sync
   *    返回值放进响应的 result 字段（自由结构，Go 不校验；未实现时透传上游 JSON）
   */
  beforeResponseClient?(ctx: Ctx): object | void

  // ---- 上游层 ----
  /** 打上游前。返回值合并到 ctx.request（url / method / headers / query / body）。 */
  beforeRequestUpstream?(ctx: Ctx): OutboundRequest | void
  /**
   * 上游返回后。返回值合并到 ctx.async：
   *  create 阶段返回 jobId 即声明任务；poll 阶段返回 status / urls / duration；
   *  settle: true 表示现在就结算。response.json 是上游原始响应。
   */
  afterRequestUpstream?(ctx: Ctx): AsyncCreateResult | void

  // ---- 独立 ----
  /** 上游回调。ctx.callback 是回调原文；返回值同 afterRequestUpstream。 */
  onUpstreamCallback?(ctx: Ctx): WebhookResult | void
  /** 结算前。返回 Quote 作为最终金额；返回 null 回退声明价。 */
  beforeSettle?(ctx: Ctx): Quote | null | void
  /** 上游失败时。返回 ErrorMapping 覆盖默认分类。 */
  onError?(ctx: Ctx, err: { status: number; message: string }): ErrorMapping | void

  // ---- 非生命周期 ----
  selftest?(): object
}

declare interface AuthSpec {
  type: 'none' | 'bearer' | 'header' | 'query' | 'basic' | 'oauth2_client_credentials'
    | 'gcp_service_account' | 'aws_sigv4'
  header?: string
  name?: string
  template?: string
  user?: string
  tokenUrl?: string
  scope?: string
  audience?: string
  region?: string
  service?: string
}

declare interface ModelSpec {
  /** 注册键，同一供应商内唯一；默认也是对外模型名。 */
  id: string
  /** 上游实际使用的模型名；省略时等于 id */
  upstreamId?: string
  kind: Kind
  /**
   * 端点列表：一个模型可以同时声明多个接入方式，按顺序做故障转移。
   * 省略 endpoints 的模型必须靠钩子自己设置 ctx.request.url。
   */
  endpoints?: Endpoint[]
  caps?: { stream?: boolean; tools?: boolean; vision?: boolean; audioIn?: boolean; audioOut?: boolean; json?: boolean; reasoning?: boolean; multipleImages?: boolean; files?: boolean }
  limits?: { context?: number; maxOutput?: number }
  pricing?: Pricing
  usage?: UsagePath
  request?: { modelField?: string; defaults?: Record<string, unknown>; remove?: string[] }
  businessError?: { codePath: string; okValues: (string | number)[]; messagePath?: string }
  headers?: Record<string, string>
  streamUsage?: boolean
  binaryResponse?: boolean
  imageResponse?: 'url' | 'b64_json'
  asyncJob?: AsyncJobSpec
}

declare interface Endpoint {
  /**
   * 上游协议形状。省略 = openai 字节透传。
   * 'anthropic' = Go 原生 Messages ⇄ chat 转换；'responses' = Go 原生 Responses ⇄ chat 转换；
   * 'gemini' = Go 原生 generateContent ⇄ chat 转换。
   * 三者都仅对 kind: 'chat' 有意义。
   * 运行时若客户端协议与某个端点的 format 相同，该端点会被优先尝试（零转换）。
   * gemini 端点的 path 可用 {model} 占位符，发送时替换成模型的 upstreamId。
   */
  format?: 'openai' | 'anthropic' | 'responses' | 'gemini'
  /** 相对 baseUrl 的路径，原样拼接；gemini 常用 /v1beta/models/{model}:generateContent */
  path: string
  method?: string
  headers?: Record<string, string>
  request?: { modelField?: string; defaults?: Record<string, unknown>; remove?: string[] }
  streamFormat?: 'sse' | 'ndjson' | 'raw'
  streamUsage?: boolean
  binaryResponse?: boolean
  imageResponse?: 'url' | 'b64_json'
  usage?: UsagePath
  /** 端点的稳定标识，用于日志与后台展示 */
  name?: string
}

/**
 * 客户端请求头 / 上游响应头的转发规则。
 *
 * 请求侧默认**透传**客户端头（hop-by-hop、网关 Key、`Accept-Encoding` 等固定清单除外），
 * 这里写的 allow/deny 在这份集合上收窄，不是从零开始的白名单。同一侧 allow 与 deny
 * 互斥。没写就整份透传。
 */
declare interface HeaderRules {
  request?: { allow?: string[]; deny?: string[] }
  response?: { allow?: string[]; deny?: string[] }
}

declare interface AsyncJobSpec {
  create: {
    path: string
    resultPath: string
    statusPath?: string
    progressPath?: string
    initialStatus?: string
  }
  poll: {
    pathTemplate: string
    statusPath: string
    progressPath?: string
    resultPath?: string
    durationPath?: string
    errorPath?: string
    intervalMs?: number
    timeoutMs?: number
    statusMap: Record<string, string>
  }
  webhook?: { header?: string; encoding?: 'hex' | 'base64'; prefix?: string }
}

declare interface HealthResult {
  ok: boolean
  message?: string
}

// ============================================================================
// 全局宿主
// ============================================================================

declare function defineProvider(spec: ProviderSpec): void

declare const gw: {
  log(level: 'debug' | 'info' | 'warn' | 'error', msg: string, fields?: Record<string, any>): void
  uuid(): string
  now(): number
  random(): number
  sha256(str: string): string
  hmacSha256(secret: string, msg: string): string
  hmacSha256Bytes(secret: string, msg: string): Uint8Array
  base64: { encode(v: string | Uint8Array): string; decode(s: string): string }
  base64urlEncode(v: string | Uint8Array): string
  error(code: string, msg: string): never
}
