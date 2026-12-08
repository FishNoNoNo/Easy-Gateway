/**
 * easy-gateway 供应商适配器类型定义（apiVersion 1）
 *
 * 只在编辑器生效，网关运行时不加载。用法：在 .js 顶部加
 *   /// <reference path="./easy-gateway.d.ts" />
 * 钩子顺序、异步时序等细节见 docs/dev/design.md。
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
  // 跨环节
  | 'onRequestStart'
  | 'afterUsage'
  | 'onError'
  | 'beforeSettle'
  // 通用：请求侧
  | 'beforeRequest'
  | 'afterRequest'
  // 通用：响应侧
  | 'beforeResponse'
  | 'afterResponse'
  // 流式
  | 'onStreamStart'
  | 'onStreamEvent'
  | 'onStreamEnd'
  // 异步（细分钩子，可选）
  | 'beforeCreate'
  | 'afterCreate'
  | 'beforePoll'
  | 'afterPoll'
  | 'beforeContent'
  | 'afterContent'
  // 上游回调
  | 'onWebhook'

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

/**
 * ctx.pricing：以「模型声明币种」的百万分之一为单位的价格。
 *
 * 模型写了 `pricing: { currency: 'CNY' }`，这里所有数字就是百万分之一人民币；
 * 写 USD 或不写，就是微美元。`ctx.pricing.currency` 给出当前币种。
 *
 * 规则：包装器里**所有金额**（ctx.pricing、ctx.reserve.micros、
 * beforeSettle 返回值）都按这个币种书写，除非显式写了 `currency`。
 * 折成 USD 只发生一次，在 Go 结算时。
 */
declare interface ResolvedPricing {
  /** 本次价格的书写币种，缺省 USD */
  currency?: 'USD' | 'CNY'
  /** 每 1 token */
  inputPerMTok?: number
  outputPerMTok?: number
  cachedInputPerMTok?: number
  cacheWritePerMTok?: number
  reasoningPerMTok?: number
  /** 每张，键为 "尺寸" 或 "尺寸/质量" */
  perImage?: Record<string, number>
  /** 每秒 */
  perSecond?: number
  /** 每字符 */
  perChar?: number
  /** 每次 */
  perRequest?: number
  perUnit?: { name: string; price: number; usageField: string }
  refundOnFailure?: boolean
}

declare interface Quote {
  /**
   * 金额，单位是 `currency` 的百万分之一。
   * `currency` 缺省时继承模型声明币种（即 ctx.pricing.currency）。
   */
  micros: MicroUSD
  /** 金额的书写币种；省略即模型声明币种 */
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
  headers: Record<string, string>
  query: Record<string, string>
  /** 序列化前的对象；multipart / 二进制由 Go 处理 */
  body: any
}

declare interface ResponseSlot {
  status: number
  headers: Record<string, string>
  /** 内容为 JSON 时已解析 */
  json?: any
  /** 原始文本 */
  text?: string
  /** 二进制（仅 content 阶段） */
  bytes?: Uint8Array
  /** 保留字段，Go 不读 */
  canonical?: any
}

declare interface ContentSlot {
  url: string
  headers?: Record<string, string>
  filename?: string
  contentType?: string
}

/** 钩子返回此结构时，Go 用它覆盖 ctx.request 上的同名字段 */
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
// 异步任务（时序见 design.md 5.7）
// ============================================================================

declare interface AsyncCtx {
  /** 本次请求是否异步；beforeRequest 置 true 后才会调用 beforeCreate */
  enabled?: boolean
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
  /** 产物地址需经 content 阶段解析 */
  needsContent?: boolean
}

declare interface AsyncCreateResult {
  /** 上游任务 id */
  jobId: string
  status?: JobStatus
  progress?: number
  /** 原始响应，留档 */
  raw?: any
}

declare interface AsyncPollResult {
  status: JobStatus
  progress?: number
  urls?: string[]
  duration?: number
  size?: string
  error?: { code?: string; message?: string }
  /** 本轮之后再轮询一次 */
  keepPolling?: boolean
  /** 产物地址需经 content 阶段解析 */
  needsContent?: boolean
}

/** onWebhook 的 ctx.webhook：上游回调原文 */
declare interface WebhookSlot {
  /** 解析后的 JSON；非 JSON 回调为 undefined */
  body?: any
  /** 原始回调体 */
  text: string
  /** 回调请求头 */
  headers: Record<string, string>
  /** 查询参数 */
  query: Record<string, string>
  /** /webhook/{jobId} 之后的额外路径，已去掉前导斜杠 */
  rest: string
}

/** onWebhook 的返回；与 AsyncPollResult 同形 */
declare interface WebhookResult {
  /** 终态：completed / failed / canceled / expired */
  status: JobStatus
  progress?: number
  urls?: string[]
  duration?: number
  size?: string
  error?: { code?: string; message?: string }
  /** 补写 ctx.async.jobId */
  jobId?: string
  /** 产物地址需经 content 阶段解析 */
  needsContent?: boolean
  /** 原始回调，留档 */
  raw?: any
}

declare interface AsyncContentResult {
  /** 产物地址 */
  url: string
  headers?: Record<string, string>
  filename?: string
  contentType?: string
  /** true 时由网关下载并转发字节流，否则 302 重定向 */
  binary?: boolean
}

/** content 阶段 beforeContent 的返回；与 AsyncContentResult 同形 */
declare type ContentResult = AsyncContentResult

/** 头转发规则，每侧只能选 allow 或 deny 之一；通配符 * 大小写不敏感 */
declare interface HeaderFilter {
  /** 白名单：只转发命中项 */
  allow?: string[]
  /** 黑名单：转发命中项以外的全部 */
  deny?: string[]
}

declare interface HeaderRules {
  /** 客户端请求头 → 上游请求头 */
  request?: HeaderFilter
  /** 上游响应头 → 客户端响应头 */
  response?: HeaderFilter
}

declare interface AsyncJobSpec {
  create: {
    path: string
    /** 任务 ID 在创建响应里的路径，如 'data.task_id' */
    resultPath: string
    statusPath?: string
    progressPath?: string
    initialStatus: 'queued' | 'in_progress'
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
    /** 上游状态 → 规范状态；未列出视为 in_progress */
    statusMap: Record<string, JobStatus>
  }
  content?: { pathTemplate: string; method?: string; binary?: boolean }
  /** 上游回调声明 */
  webhook?: {
    /** 签名头名，如 'x-signature'；省略即不校验签名 */
    header?: string
    /** 签名编码，默认 'hex' */
    encoding?: 'hex' | 'base64'
    /** 比较前从签名头剥掉的前缀，如 'sha256=' */
    prefix?: string
  }
}

// ============================================================================
// 流式
// ============================================================================

declare interface StreamResult {
  /** 依次写成 data: <json>\n\n */
  emit?: any[]
  /** 出现即记录用量 */
  usage?: Usage
  /** 终止流 */
  done?: boolean
}

// ============================================================================
// 钩子上下文
// ============================================================================

declare interface Ctx {
  // ---- 只读 ----
  readonly traceId: string
  readonly attempt: number
  readonly kind: Kind
  readonly stream: boolean
  readonly requestId: string
  readonly userId?: string
  readonly key: {
    id: string
    label: string
    prefix: string
    /** 自定义配置（不含明文 Key） */
    config: Record<string, any>
    /** 明文 Key，仅 exposeSecret 时存在 */
    secret?: string
  }
  readonly provider: {
    id: string
    baseUrl: string
    config: Record<string, any>
  }
  readonly model: {
    upstreamId: string
    publicName: string
    kind: Kind
    baseUrl: string
  }
  /** 原始请求体字符串（未解析） */
  readonly rawBody: string
  /** 客户端原始请求头（不含 Authorization） */
  readonly rawHeaders: Record<string, string>
  /** 客户端这次调用的请求；轮询阶段为创建时冻结的那份 */
  readonly client: {
    method: string
    path: string
    query: Record<string, string>
    headers: Record<string, string>
  }
  /** 网关侧任务对象，由 async_jobs 行投影 */
  readonly task?: {
    id: string
    /** 任务的 kind：'video' / 'image' / ... */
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
  /** 以模型声明币种计的单价；ctx.pricing.currency 给出币种 */
  readonly pricing?: ResolvedPricing

  // ---- 可写 ----
  request: RequestSlot
  /** 入站 canonical 请求体 */
  body: any
  /** 请求内共享状态，跨钩子保持 */
  state: Record<string, any>
  response?: ResponseSlot
  /** content 阶段的产物信息 */
  content?: ContentSlot
  usage?: Usage
  quote?: Quote
  /** 异步任务预扣 */
  /** 预扣金额；currency 省略即模型声明币种 */
  reserve?: { micros: MicroUSD; reason?: string; currency?: 'USD' | 'CNY' }
  async?: AsyncCtx
  /** onWebhook 阶段的上游回调内容 */
  webhook?: WebhookSlot
  /** 置 true 跳过当前阶段的上游请求 */
  stop?: boolean
  error?: { status?: number; code?: string; message?: string }

  /** 脚本自定义字段，Go 不读 */
  [key: string]: any
}

// ============================================================================
// 宿主 API
// ============================================================================

declare interface Gw {
  log(level: 'debug' | 'info' | 'warn' | 'error', msg: string, fields?: Record<string, any>): void
  uuid(): string
  /** UTC 毫秒时间戳 */
  now(): number
  random(): number

  sha256(s: string): string
  hmacSha256(secret: string, msg: string): string
  /** 签名等需要原始字节的场景 */
  hmacSha256Bytes(secret: string, msg: string): Uint8Array

  base64: {
    encode(input: string | Uint8Array): string
    decode(s: string): string
  }
  base64urlEncode(input: string | Uint8Array): string

  /** 抛出 adapter 类错误 */
  error(code: string, msg: string): Error
}

declare const gw: Gw

// ============================================================================
// 声明结构
// ============================================================================

declare interface AuthSpec {
  type:
    | 'none'
    | 'bearer'
    | 'header'
    | 'query'
    | 'basic'
    | 'oauth2_client_credentials'
    | 'gcp_service_account'
    | 'aws_sigv4'
  /** type='header' 时必填，如 'x-api-key' */
  header?: string
  /** type='query' 时必填 */
  name?: string
  template?: string
  /** type='basic' 时的用户名 */
  user?: string
  /** oauth2_client_credentials：client_id/secret 取 key.config */
  tokenUrl?: string
  scope?: string
  audience?: string
  /** aws_sigv4 */
  region?: string
  service?: string
}

declare interface Caps {
  stream?: boolean
  tools?: boolean
  vision?: boolean
  audioIn?: boolean
  audioOut?: boolean
  json?: boolean
  reasoning?: boolean
  multipleImages?: boolean
  files?: boolean
}

declare interface BusinessError {
  codePath: string
  okValues: (string | number)[]
  messagePath?: string
}

declare interface Endpoint {
  /** 协议形状：省略即 openai 字节透传；'anthropic' 仅对 kind='chat' 有效 */
  format?: 'openai' | 'anthropic'
  /** 相对 baseUrl 的路径，原样拼接 */
  path: string
  /** 默认 POST */
  method?: string

  /** 端点级覆盖，缺省继承 ModelSpec 顶层 */
  headers?: Record<string, string>
  request?: {
    modelField?: string
    defaults?: Record<string, any>
    remove?: string[]
  }
  streamFormat?: 'sse' | 'ndjson' | 'raw'
  streamUsage?: boolean
  multipart?: boolean
  binaryResponse?: boolean
  imageResponse?: 'url' | 'b64_json'
  usage?: UsagePath

  /** 端点标识，省略时取 `${format}:${path}` */
  name?: string
}

declare interface ModelSpec {
  /** 注册键，同一供应商内唯一；默认也是对外模型名 */
  id: string
  /** 上游实际使用的模型名；省略时等于 id */
  upstreamId?: string
  kind: Kind

  /** 端点列表，按顺序故障转移；不声明时 url 由 beforeRequest 提供 */
  endpoints?: Endpoint[]

  caps?: Caps
  limits?: { context?: number; maxOutput?: number }
  pricing?: Pricing
  usage?: UsagePath
  request?: {
    modelField?: string
    defaults?: Record<string, any>
    remove?: string[]
  }
  businessError?: BusinessError
  headers?: Record<string, string>
  streamUsage?: boolean
  multipart?: boolean
  binaryResponse?: boolean
  imageResponse?: 'url' | 'b64_json'
  asyncJob?: AsyncJobSpec
}


declare interface ProviderSpec {
  apiVersion: 1
  id: string
  name: string
  /** 默认上游地址；省略时由端点 path / 运营配置 / 钩子决定 */
  baseUrl?: string
  auth?: AuthSpec
  headers?: Record<string, string>
  defaultTimeoutMs?: number
  autoExpose?: boolean
  defaultWeight?: number
  /** true 时向 ctx.key.secret 注入明文 Key（签名类适配器） */
  exposeSecret?: boolean
  asyncDefaults?: {
    intervalMs?: number
    maxIntervalMs?: number
    timeoutMs?: number
  }
  /** 请求头 / 响应头转发规则 */
  headerRules?: HeaderRules
  models: ModelSpec[]

  /**
   * 供应商级钩子声明，对所有模型统一生效。
   * 写了就是白名单；省略则实现即启用。
   */
  hooks?: HookName[]

  onRequestStart?(ctx: Ctx): void | Record<string, any>
  /** 第一次上游请求 */
  beforeRequest?(ctx: Ctx): OutboundRequest | void
  /** 创建请求 */
  beforeCreate?(ctx: Ctx): OutboundRequest | void
  /** 上游请求结束后、客户端响应前 */
  afterRequest?(ctx: Ctx): OutboundRequest | void
  /** 客户端响应前置 */
  beforeResponse?(ctx: Ctx): void
  /** 客户端响应体；返回值覆盖在 canonical 任务对象之上 */
  afterResponse?(ctx: Ctx): any
  /** 终态用量；返回 usage 或写 ctx.usage */
  afterUsage?(ctx: Ctx): Usage | void
  /** 终态计价；返回 { micros } 或写 ctx.quote */
  beforeSettle?(ctx: Ctx): Quote | null | void

  // ---- 上游任务层 ----
  /** 解析创建响应；返回带 jobId 的对象即声明异步 */
  afterCreate?(ctx: Ctx): AsyncCreateResult
  beforePoll?(ctx: Ctx): OutboundRequest | void
  afterPoll?(ctx: Ctx): AsyncPollResult
  beforeContent?(ctx: Ctx): AsyncContentResult
  afterContent?(ctx: Ctx): AsyncContentResult | void
  /** 上游回调；返回值写入任务行并立即结算 */
  onWebhook?(ctx: Ctx): WebhookResult

  // ---- 流式 ----
  onStreamStart?(ctx: Ctx): StreamResult | void
  onStreamEvent?(ctx: Ctx, ev: any): StreamResult | void
  onStreamEnd?(ctx: Ctx): StreamResult | void

  onError?(ctx: Ctx, err: {
    status?: number
    code?: string
    message?: string
    body?: any
  }): ErrorMapping | null | void

  healthcheck?(ctx: Ctx): { ok: boolean; message?: string }
  selftest?(): { ok: boolean; request?: any; [key: string]: any }
}

// ============================================================================
// 入口
// ============================================================================

declare function defineProvider(spec: ProviderSpec): void
