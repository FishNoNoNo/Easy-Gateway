/**
 * easy-gateway 供应商适配器类型定义
 * ==================================
 *
 * 用法：把本文件放到编辑器的类型提示能看到的位置（例如 providers/ 同级，
 * 或 tsconfig 的 include 里），然后在 .js 文件顶部加一行：
 *
 *   /// <reference path="./easy-gateway.d.ts" />
 *
 * 此后 defineProvider(...) 的参数、ctx 的所有字段都会有补全和类型检查。
 *
 * 注意：本文件**只在编辑器生效**，网关运行时不加载它。
 * 适配器本身是纯 JS，由 sobek 执行，不需要编译。
 *
 * 版本：apiVersion 1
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

/** 金额单位：整数微美元（1e-6 USD）。价格字段按 USD/1M token 书写。 */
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
  | 'beforeCancel'
  | 'afterCancel'
  | 'beforeContent'
  | 'afterContent'

// ============================================================================
// 用量与计价
// ============================================================================

declare interface Usage {
  /** 总输入 token（**含**缓存读写）；cached / cacheWrite 是它的子集 */
  input?: number
  output?: number
  /** input 中命中缓存读的部分 */
  cached?: number
  /** input 中本次写入缓存的部分 */
  cacheWrite?: number
  reasoning?: number
  images?: number
  seconds?: number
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
 * Go 折算后的价格形态，**只出现在 `ctx.pricing`**。
 *
 * 与适配器里声明的 `Pricing` 不同：
 *   - 所有单价都已换算成「微美元 / 单位」，适配器直接乘用量，**不要再乘 1e6**；
 *   - 已按当时的汇率从书写币种折成 USD，**不存在 currency 字段**；
 *   - 字段名与 `Pricing` 一一对应，缺失的维度为 undefined / 0。
 */
declare interface ResolvedPricing {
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
  micros: MicroUSD
  currency?: 'USD' | 'CNY'
  breakdown?: Record<string, number>
}

/**
 * 声明式用量路径。缺省时按 format 的形状自动解析。
 * 路径语法：点号 + 数组下标，如 'data.usage.prompt_tokens'、'choices[0].message.content'
 */
declare interface UsagePath {
  input?: string
  output?: string
  cached?: string
  cacheWrite?: string
  reasoning?: string
  audioSeconds?: string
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
  /** 绝对 URL。Go 直接拿它发请求。**改这里就是改请求地址** */
  url: string
  /** 只读：ProviderSpec.baseUrl，拼 URL 时免去自己拆 */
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
  /** afterResponse 写入的 canonical 响应 */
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
  /** 绝对 URL，优先使用；与 path 二选一，需通过 SSRF 校验 */
  url?: string
  /** 相对 baseUrl 的路径，Go 会拼成绝对 URL（baseUrl + path） */
  path?: string
  method?: string
  headers?: Record<string, string>
  query?: Record<string, string>
  body?: any
  /** true 表示沿用 canonical body，只改 model */
  passthrough?: boolean
}

// ============================================================================
// 异步任务
//
// 异步由插件声明：afterCreate 返回带 jobId 的对象，Go 接管轮询直到终态；
// 不返回就是同步。没有 ctx.phase —— 阶段是 Go 的内部概念，插件只实现
// beforePoll / afterPoll / beforeCancel / beforeContent / afterContent 中
// 需要的那几个。轮询/撤销/取产物不会重跑 beforeRequest / afterResponse。
//
// 每次上游调用都是新的 JS 会话：ctx.state 不跨调用。创建时的整个 ctx 会
// 存入 async_jobs.ctx_snapshot，后续调用恢复它，所以 ctx.body / ctx.state /
// ctx.pricing 在这些阶段依然可用。跨调用只依赖 ctx.async。
// ============================================================================

declare interface AsyncCtx {
  /** 创建后写入；全链路只叫 jobId（不存在 upstreamJobId） */
  jobId?: string
  status?: JobStatus
  progress?: number
  urls?: string[]
  seconds?: number
  size?: string
  /** 网关生成的回调地址 */
  callbackUrl?: string
  /** 第几次轮询，从 1 开始 */
  attempt?: number
  previousStatus?: JobStatus
}

declare interface AsyncCreateResult {
  /** 必填；缺了会让任务无法接续 */
  jobId: string
  status?: JobStatus
  progress?: number
  /** 留档便于排障 */
  raw?: any
}

declare interface AsyncPollResult {
  status: JobStatus
  progress?: number
  urls?: string[]
  seconds?: number
  size?: string
  error?: { code?: string; message?: string }
  /** 例如上游先 finished 再 ready，需要多轮一次 */
  keepPolling?: boolean
}

declare interface AsyncCancelResult {
  status?: JobStatus
  error?: { code?: string; message?: string }
}

declare interface AsyncContentResult {
  url: string
  headers?: Record<string, string>
  filename?: string
  contentType?: string
}

/** content 阶段 beforeContent 的返回；与 AsyncContentResult 同形 */
declare type ContentResult = AsyncContentResult

/**
 * 头转发规则。请求侧与响应侧各一份，**每侧只能选一种模式**：
 * 白名单（allow）或黑名单（deny）。同侧同时出现会在加载期报错。
 *
 * 只作用于客户端请求头与上游响应头，不影响 Go 注入的头和钩子写的头。
 * 没写规则就跳过，整份头原样通过。
 *
 * 通配符：`*` 匹配任意长度（含空），大小写不敏感。
 *   'x-*'  → x-request-id、x-tenant
 *   '*'    → 全部
 */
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
    secondsPath?: string
    errorPath?: string
    intervalMs?: number
    timeoutMs?: number
    /** 上游状态 → 规范状态；未列出视为 in_progress */
    statusMap: Record<string, JobStatus>
  }
  cancel?: { pathTemplate: string; method?: string }
  content?: { pathTemplate: string; method?: string; binary?: boolean }
  webhook?: { bodyField?: string; header?: string }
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
    /** Key 的自定义配置（不含明文 Key） */
    config: Record<string, any>
    /** 明文 Key：仅在 ProviderSpec.exposeSecret === true 时存在 */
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
    /** 供应商 baseUrl，便于拼绝对 URL */
    baseUrl: string
  }
  /** 原始请求体字符串（未解析） */
  readonly rawBody: string
  /** 客户端原始请求头（只读；不含 Authorization，鉴权后快照） */
  readonly rawHeaders: Record<string, string>
  /** 已折算成微美元/单位的单价；直接「单价 × 用量」，不要乘 1e6、不要乘汇率 */
  readonly pricing?: ResolvedPricing

  // ---- 可写 ----
  request: RequestSlot
  /** 入站 canonical 请求体 */
  body: any
  /** 请求内共享状态，跨钩子保持 */
  state: Record<string, any>
  response?: ResponseSlot
  /** content 阶段的产物信息（beforeContent 后填充） */
  content?: ContentSlot
  usage?: Usage
  quote?: Quote
  /** 异步任务预扣；beforeCreate（或 beforeRequest）写入 */
  reserve?: { micros: MicroUSD; reason?: string }
  async?: AsyncCtx
  /** 置 true 提前终止当前阶段，不发上游请求 */
  stop?: boolean
  error?: { status?: number; code?: string; message?: string }

  /** 脚本自己的储物柜，Go 不读 */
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
  /** 用于 JWT 等需要原始字节的场景 */
  hmacSha256Bytes(secret: string, msg: string): Uint8Array

  base64: {
    encode(input: string | Uint8Array): string
    decode(s: string): string
  }
  base64urlEncode(input: string | Uint8Array): string

  /** 抛出带稳定 code 的适配器错误，Go 会归类为 adapter 类 */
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
  /**
   * 协议形状，**可选**：
   *   - 省略 = openai 字节透传（非 chat 的 image/video/embedding/audio 都用这个）
   *   - 'anthropic' = Go 原生转换，**仅对 kind='chat' 有意义**；其他 kind 写了会在加载期报错
   */
  format?: 'openai' | 'anthropic'
  /** 相对 baseUrl 的路径，**原样拼接，不做任何改写** */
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

  /** 端点标识，用于日志；省略时取 `${format}:${path}` */
  name?: string
}

declare interface ModelSpec {
  /** 注册键，同一供应商内唯一；默认也是对外模型名 */
  id: string
  /** 上游实际使用的模型名；省略时等于 id */
  upstreamId?: string
  kind: Kind

  /**
   * 端点列表。一个模型可同时声明多种协议，按顺序故障转移。
   * 不声明时走钩子（beforeRequest 必须自己设置 ctx.request.url）。
   * 只写 path 不写 format 也合法：缺省即 openai 字节透传。
   */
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
  /** 默认上游地址。可省略：省略即为"没有默认地址"，由端点 path / 运营覆盖 / 钩子决定 */
  baseUrl?: string
  auth?: AuthSpec
  headers?: Record<string, string>
  defaultTimeoutMs?: number
  autoExpose?: boolean
  defaultWeight?: number
  /** 默认 false；true 时向 ctx.key.secret 注入明文 Key（签名类适配器） */
  exposeSecret?: boolean
  asyncDefaults?: {
    intervalMs?: number
    maxIntervalMs?: number
    timeoutMs?: number
  }
  /** 客户端 ⇄ 上游 的请求头/响应头转发规则，见 design.md 5.11 */
  headerRules?: HeaderRules
  models: ModelSpec[]

  /**
   * 供应商级钩子声明：对本供应商的所有模型统一生效。
   * 写了就是白名单，未列出的钩子不会被调用；省略则按"实现即启用"推断。
   */
  hooks?: HookName[]

  // ---- 完整顺序（每个上游请求都走同一形状）----
  //
  //   onRequestStart → beforeRequest → (beforeCreate)
  //          ↓ 上游请求
  //   (afterCreate) → afterRequest → beforeResponse → afterResponse
  //          ↓ 终态
  //   afterUsage → beforeSettle
  //
  // 括号里的钩子只在与该阶段同名时才跑：create / poll / cancel / content。
  // afterRequest 是"上游请求周期结束"，在 after<Stage> 之后、客户端响应之前。
  // beforeResponse / afterResponse 是客户端响应侧，不是上游响应侧。
  // 轮询/撤销/取产物不重跑 onRequestStart / beforeRequest / afterResponse。
  onRequestStart?(ctx: Ctx): void | Record<string, any>
  /** 组装第一次上游请求 */
  beforeRequest?(ctx: Ctx): OutboundRequest | void
  /** 创建请求的请求侧钩子；签名写在这里而不是 afterRequest */
  beforeCreate?(ctx: Ctx): OutboundRequest | void
  /** 上游请求周期结束：after<Stage> 之后、客户端响应之前 */
  afterRequest?(ctx: Ctx): OutboundRequest | void
  /** 客户端响应侧前置 */
  beforeResponse?(ctx: Ctx): void
  /** 产出客户端响应体（同步，或透明异步的终态） */
  afterResponse?(ctx: Ctx): any
  /** 终态用量；返回 usage 对象或写 ctx.usage */
  afterUsage?(ctx: Ctx): Usage | void
  /** 终态计价；返回 { micros } 或写 ctx.quote。客户端是否在线不影响它运行 */
  beforeSettle?(ctx: Ctx): Quote | null | void

  // ---- 上游任务层：Go 每次打上游时，只跑对应阶段 ----
  /** 解析创建响应；返回带 jobId 的对象即声明异步 */
  afterCreate?(ctx: Ctx): AsyncCreateResult
  beforePoll?(ctx: Ctx): OutboundRequest | void
  afterPoll?(ctx: Ctx): AsyncPollResult
  beforeCancel?(ctx: Ctx): OutboundRequest | void
  afterCancel?(ctx: Ctx): AsyncCancelResult | void
  beforeContent?(ctx: Ctx): AsyncContentResult
  afterContent?(ctx: Ctx): AsyncContentResult | void

  // ---- 流式 ----
  beforeResponse?(ctx: Ctx): void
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
