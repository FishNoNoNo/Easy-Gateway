# 与 new-api 对照后的落地记录

对照 `D:\code\GitProject\new-api` 审阅后，按「正确性 → 热路径性能 → 能力」的顺
序落地了以下改动。每条都附了动机与验证方式，便于后续回看。

## P0 正确性

### 流式请求不再被上游总超时截断

旧代码把 `context.WithTimeout(UpstreamTO)` 直接交给 stream loop，默认 120s，
**任何超过 2 分钟的生成都会被砍断**。现在：

- 上游超时只约束「等响应头」：`time.AfterFunc(UpstreamTO, cancel)`，收到 2xx
  且判定为流之后 `headerTimer.Stop()`；
- 流的生命周期只由**客户端预算**（`EG_CLIENT_DEADLINE_MS`）和**流空闲超时**
  （新增 `EG_STREAM_IDLE_TIMEOUT_MS`，默认 120s，每帧重置）约束；
- 空闲超时会写入 `upstream_stream_idle` 并向前端发 error 帧，而不是挂到客户端
  自己超时。

测试：`TestOverlongStreamLongerThanUpstreamTimeout`、
`TestStreamIdleTimeoutEndsStream`。

### 上游给非 SSE 响应时也要产出合法流

旧代码 `isStreaming()` 恒为 true，上游忽略 `stream` 参数返回单个 JSON 时，SSE
扫描器扫出 0 帧，客户端拿到空流而记录是 success。现在按 `Content-Type` 判断；
非 SSE 的 2xx 响应被读成整包后由 `asStreamResult` 包成一个
`chat.completion.chunk` + `[DONE]`，同步落库（`Result.Synthetic`）。

测试：`TestNonSSEStreamAnswerIsWrapped`。

### 流读取失败不再记成功

`readSSE` 现在通过 `errc` 上报 `scanner.Err()`。单帧超过 4MB 或连接被重置时，
记录写 `upstream_stream_interrupted`，而不是静默结束。

### 64MB 响应截断变成错误

`Content-Length` 超限直接拒绝；无 `Content-Length` 时读 `limit+1` 字节检测，
超限返回 `upstream_body_too_large`，不再把截断的 JSON 当成功。

### `Retry-After` 被忽略

`retry.Classify` 已解析出 `Delay`，但 engine 的 `retryAfterOf` 恒返回 0。现在
`GatewayError.RetryAfter` 携带该值，key 冷却和同端点等待都用它（取真实值和退避
的较大者）。

### 随机数竞争

`Engine.rnd` 是共享的 `*rand.Rand`，每个请求传进 Walker 并发调用 `Intn`。改为
传 nil，走 `router` 包内加锁的共享源。

## P1 热路径

### Key 并发租约默认放进程内

`MaxConcurrency > 0` 时旧代码每请求一个 `SELECT ... FOR UPDATE` 事务。新增
`EG_KEY_LEASE_LOCAL`（默认 `true`）：单实例用进程内计数，零 DB 往返；多实例部署
设 `false` 回退数据库租约。`NewStatic`（测试用）固定走本地计数。

### 价格快照缓存「未命中」

旧缓存只存有 operator override 的模型；绝大多数请求每跳都 `SELECT price_overrides`，
JS 路径一请求 3 次。现在 override 与适配器价都缓存 60s，缓存项记录构建时的
适配器价 `*provider.Pricing` 与 display 币种，热重载改价会立即失效。
engine 内三处 `Resolve` 共用请求 ctx（原先两处用 `context.Background()`）。

测试：`TestResolveCachesAdapterPrice`、`TestResolveInvalidatesOnPriceChange`、
`TestResolveOverrideBeatsCachedAdapterPrice`。

### 网关 Key 鉴权缓存

`authenticate` 原本每请求一次 `SELECT gateway_keys`。新增 `gwKeyCache`：按 token
哈希缓存 30s，只缓存可用行（disabled/expired 不缓存），256 上限的 LRU 式淘汰。

测试：`keycache_test.go`。

### 直通路径不再整包解码

OpenAI 直通与同格式直传改为 `gjson` 读取 + `sjson` 定点改写（`patchRaw`）：只改
model 字段、补 defaults、删 remove、注入 `stream_options.include_usage`。键序与
数字字面量原样保留。

基准（50 条消息的请求体）：`47.3µs/258 allocs` → `13.7µs/8 allocs`。

测试：`TestPatchRawPreservesBytes`、`TestPatchRawStreamUsage`、
`TestPatchRawEscapesDottedKeys`。

### SSE 写出

`writeStream` 去掉 `fmt.Fprintf` 与 `strings.Split(string(data))`，改为按字节
切片拼缓冲后一次 `Write`；多行 data 用 `bytes.IndexByte` 逐行拆。

### 传输层

- `ResponseHeaderTimeout = EG_UPSTREAM_TIMEOUT_MS`：上游接受连接却永不响应时
  不再永久占用 goroutine；
- `MaxConnsPerHost = 200`；
- SSRF 第二道防线接上：dialer 的 `Control` 现在真的挂在 transport 上，按实际连接
  的 IP 判定，防 DNS rebinding；同时 `CheckURL` 的 DNS 解析加了 60s 缓存，避免
  每请求一次 DNS 往返。

测试：`TestUpstreamClientBlocksPrivateDial`、`TestLookupCachedReusesResult`。

## P2 协议转换能力

### 流式转换补 `Finalize`

上游 EOF 时没有 `message_stop` / `response.completed`，客户端会一直等
`[DONE]`。`StreamConverter` 新增幂等的 `Finalize()`，`streamLoop` 在 EOF 和空闲
超时时调用。

测试：`TestAnthropicSSEFinalizeOnEOF`、`TestResponsesSSEFinalizeOnEOF`。

### Responses 并行工具调用

`response.output_item.added` / `function_call_arguments.delta` 原先恒写
`index: 0`，并行调用会被合并。现在按 `output_index` 映射到稳定的 chat tool index。

测试：`TestResponsesSSEParallelTools`。

### 推理强度跨协议映射

- Claude 客户端 → OpenAI 兼容上游：`thinking.budget_tokens` 映射为
  `reasoning_effort`（low/medium/high 三档）；
- 反向：`reasoning_effort` 映射为 Anthropic `thinking` 块，budget 超过
  `max_tokens` 时抬高 `max_tokens`。

测试：`TestAnthropicThinkingBecomesReasoningEffort`、`TestEffortTiers`、
`TestToAnthropicRequestReasoningEffort`。

### `max_tokens` 默认值

不再写死 8192：优先客户端值 → 端点 `request.defaults` → 模型
`limits.maxOutput` → 8192。

测试：`TestToAnthropicRequestUsesModelMaxOutput`。

## 尚未落地（后续可做）

- 统一的转换注册表（`(from,to)` 查表 + 复合路径），替换两处 switch；
- tool 中转（`Extract`/`Attach`）以支持更多工具形态与丢失诊断；
- 转换诊断（`ConversionDiagnostic`）随请求记录落库；
- 请求记录异步批量写入、`used_micros` 批量累加；
- 大请求体落盘（`BodyStorage` 模式）；
- 会话亲和（按 `prompt_cache_key` 固定 Key，提高 prompt cache 命中）；
- 指标补全（按模型/状态的计数、延迟直方图、TTFT、成本）。
