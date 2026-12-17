<div align="center">
  <img src="docs/assets/logo.png" alt="easy gateway" width="220" />
  <h1>easy gateway</h1>
  <p><strong>单二进制 · 插件化供应商适配 · 全模态 AI 网关</strong></p>
  <p>Go 负责 IO 与状态，JavaScript 只处理标准之外的协议差异。</p>

  <p>
    <img alt="Version" src="https://img.shields.io/badge/version-0.2-blue" />
    <img alt="Go" src="https://img.shields.io/badge/Go-1.26-00ADD8?logo=go&logoColor=white" />
    <img alt="Database" src="https://img.shields.io/badge/DB-SQLite%20%7C%20PostgreSQL%20%7C%20MySQL-336791" />
    <img alt="API" src="https://img.shields.io/badge/API-OpenAI%20compatible-412991" />
    <img alt="Build" src="https://img.shields.io/badge/CGO_ENABLED-0-6DB33F" />
  </p>

  <p>
    <a href="#快速开始">快速开始</a> ·
    <a href="#配置">配置</a> ·
    <a href="#编写适配器">编写适配器</a> ·
    <a href="#文档">文档</a>
  </p>
</div>

---

## 项目简介

**easy gateway** 是一个单进程 AI 网关：对外提供 OpenAI 兼容 API，对内把请求路由到一个或多个
上游供应商，并统一处理鉴权、路由、重试、计费与可观测性。

- **标准形状直通**：OpenAI / Anthropic 等协议的供应商只需在适配器里声明端点与字段映射，
  Go 侧完成转换，不进入 JS 运行时。
- **差异写成钩子**：协议不同时，在适配器中声明 `onClientRequest` / `beforeRequestUpstream` 等钩子，
  由内嵌的纯 Go JS 引擎执行。

新增一家供应商通常只需一个 `.js` 文件，可热加载、无需重启。

## 目录

- [项目简介](#项目简介)
- [特性](#特性)
- [快速开始](#快速开始)
- [配置](#配置)
- [数据库](#数据库)
- [HTTP 接口](#http-接口)
- [编写适配器](#编写适配器)
- [构建与测试](#构建与测试)
- [项目结构](#项目结构)
- [文档](#文档)
- [参与贡献](#参与贡献)
- [开源协议](#开源协议)

## 特性

| 能力 | 说明 |
|---|---|
| **单二进制** | Go + [sobek](https://github.com/grafana/sobek)（纯 Go JavaScript 引擎），`CGO_ENABLED=0` 可交叉编译 |
| **文件即插件** | 向 `providers/` 放入一个 `.js` 即新增供应商；文件变更自动热加载 |
| **零 JS 快路径** | 标准 OpenAI / Anthropic 形状由 Go 原生转换或直传，不进入 JS 运行时 |
| **全模态** | chat、embedding、image、speech、transcription、translation、video、rerank、moderation、raw |
| **路由与 Key 池** | 公开模型、别名、权重、优先级、多端点故障转移、Key 冷却与跨实例租约 |
| **计费** | 声明价 + `beforeSettle` 钩子、价格快照、微美元整数计价、CNY 汇率、异步任务预扣与多退少补 |
| **可靠性** | 错误分类、指数退避、端点级熔断、幂等键、流式断流处理 |
| **管理后台** | React 19 + shadcn/ui 内嵌 SPA：概览、游乐场、供应商、模型路由、Key 池、用户、调用记录、审计、设置 |
| **数据库可选** | SQLite（默认，零配置）/ PostgreSQL / MySQL，共用同一套 GORM 模型 |
| **多实例** | 可选 Redis Pub/Sub 或 PostgreSQL `LISTEN/NOTIFY`，无中间件时退化为轮询 |

### 请求生命周期

```mermaid
flowchart LR
  A[Client] --> B["Ingress<br/>鉴权 / 幂等"]
  B --> C["Router<br/>公开模型 → 供应商端点"]
  C --> D{需要 JS?}
  D -- 否 --> E["Go 原生转换 / 直传"]
  D -- 是 --> F["JS 钩子<br/>onClientRequest / beforeRequestUpstream"]
  E --> G[Key 池选 Key]
  F --> G
  G --> H["上游请求<br/>重试 / 退避 / 熔断"]
  H --> I["afterRequestUpstream / beforeResponseClient"]
  I --> J[计费与调用记录]
  J --> A
```

## 快速开始

默认使用 SQLite，**无需安装任何数据库服务**。

```bash
# 1. 配置（唯一必填项是主密钥）
cp .env.example .env
# 编辑 .env，填入 EG_MASTER_KEY；数据库一项留空即使用 SQLite

# 生成 32 字节 base64 主密钥
#   Linux / macOS:  head -c 32 /dev/urandom | base64
#   Windows PowerShell:
#     [Convert]::ToBase64String((1..32 | ForEach-Object { Get-Random -Max 256 }))

# 2. 放入适配器（可选多个）
mkdir -p providers
cp examples/providers/openai.js examples/providers/anthropic.js providers/

# 3. 启动（首次启动自动建表；数据落在 ./data/gateway.db）
go run ./cmd/egw
```

首次启动会创建管理员账号，并在 stderr 打印一次密码：

```text
  easy gateway admin created
  email:    admin@localhost
  password: 36uTyXGSDmh90YFZ
  (shown once; change it after logging in, or set
   EG_ADMIN_BOOTSTRAP_PASSWORD before the first start)
```

如需指定初始密码，在 `.env` 中设置 `EG_ADMIN_BOOTSTRAP_PASSWORD`。

打开管理后台 <http://127.0.0.1:4327/> 登录，在 **供应商 → Key 池** 中填入上游密钥，
并在 **用户与 API 密钥** 页签发网关密钥（明文仅显示一次）。

使用 OpenAI 兼容客户端调用：

```bash
curl http://127.0.0.1:4327/v1/chat/completions \
  -H "Authorization: Bearer sk-eg-..." \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o-mini","messages":[{"role":"user","content":"hi"}]}'
```

### 使用 Docker Compose

```bash
export EG_MASTER_KEY="$(openssl rand -base64 32)"
export EG_GATEWAY_KEY_PEPPER="$(openssl rand -hex 16)"
docker compose up -d --build
```

Compose 默认仍使用 SQLite；设置 `EG_DB_DRIVER=postgres` 并把 `EG_DB_DSN` 指向 `postgres` 服务即可切换到 PostgreSQL。

### 重置管理员密码

```bash
# 指定新密码
EG_ADMIN_BOOTSTRAP_PASSWORD=my-new-password ./egw --reset-admin

# 或随机生成
./egw --reset-admin
```

该命令仅重置 `admin@localhost` 的密码后退出。

## 配置

所有配置均通过环境变量提供（前缀 `EG_`），可选地由 `.env` 文件预置；
真实环境变量优先于文件内容。

| 变量 | 默认值 | 说明 |
|---|---|---|
| `EG_MASTER_KEY` | — | **必填**。32 字节 base64，用于加密供应商密钥与 OAuth token；也可读取 `./master.key` |
| `EG_LISTEN` | `127.0.0.1:4327` | 网关监听地址 |
| `EG_ADMIN_LISTEN` | 同 `EG_LISTEN` | 管理端独立监听地址（可选） |
| `EG_ADMIN_PUBLIC` | `false` | 允许管理端绑定非回环地址 |
| `EG_DB_DRIVER` | — | 数据库驱动：`sqlite` / `postgres` / `mysql`。设置 DSN 时必填 |
| `EG_DB_DSN` | `data/gateway.db`（driver=sqlite 时） | SQLite 路径 / PostgreSQL DSN / MySQL DSN |
| `DATABASE_URL` | — | 与 `EG_DB_DSN` 等价，兼容通用写法；仍需设置 `EG_DB_DRIVER` |
| `EG_PROVIDERS_DIR` | `./providers` | 适配器目录 |
| `EG_ALLOW_PRIVATE_UPSTREAM` | `false` | 放行内网上游（vLLM / Ollama） |
| `EG_GATEWAY_KEY_PEPPER` | 空 | API 密钥哈希 pepper，生产环境务必设置 |
| `EG_ADMIN_BOOTSTRAP_PASSWORD` | 随机 | 首次启动的管理员密码 |
| `EG_ENV_FILE` | `.env` | dotenv 文件路径 |
| `EG_LOG_LEVEL` | `info` | `debug` / `info` / `warn` / `error` |
| `EG_LOG_REQUESTS_BODY` | `false` | 是否将请求体写入调用记录 |
| `EG_RETRY_MAX_ATTEMPTS` | `3` | 单个请求的最大尝试次数 |
| `EG_UPSTREAM_TIMEOUT_MS` | `120000` | 等待上游响应头的超时（不是整条流的预算） |
| `EG_CLIENT_DEADLINE_MS` | `300000` | 客户端请求总预算（含流式） |
| `EG_STREAM_IDLE_TIMEOUT_MS` | `120000` | 流式期间两帧之间的最大间隔，超过即判定断流 |
| `EG_HEARTBEAT_INTERVAL_MS` | `15000` | 流式心跳（SSE 注释帧）间隔 |
| `EG_KEY_LEASE_LOCAL` | `true` | Key 并发租约放到进程内（单实例）；多实例部署请设为 `false` |
| `EG_BODY_LIMIT_JSON_MB` | `32` | JSON 请求体上限（MB） |
| `EG_BODY_LIMIT_MULTIPART_MB` | `200` | multipart 请求体上限（MB） |
| `EG_JS_POOL_SIZE` | `clamp(4, 4×GOMAXPROCS, 64)` | JS 运行时池大小 |
| `EG_JOB_WORKERS` | `8` | 异步任务轮询并发数（单一领取循环 + 有界并发池） |
| `EG_RETENTION_REQUESTS_DAYS` | `90` | 调用记录保留天数 |
| `EG_CALLBACK_BASE` | 由 `EG_LISTEN` 推导 | 异步任务回调地址前缀 |
| `EG_SELF_URL` | 同 `EG_CALLBACK_BASE` | 后台游乐场自调 `/v1` 的地址；默认内网直连，不走请求 Host（见下） |
| `EG_NOTIFY_BACKEND` | `auto` | 跨实例变更通知：`auto` / `redis` / `postgres` / `poll` / `off` |
| `EG_REDIS_URL` | 空 | 设置后启用 Redis Pub/Sub（可选增强，非必需） |
| `EG_NOTIFY_POLL_INTERVAL_SECONDS` | `30` | 轮询兜底周期 |
| `EG_STATS_CACHE_TTL_SECONDS` | `0` | 概览聚合缓存 TTL（秒）；`0` 关闭。设置后优先 Redis（`EG_REDIS_URL`），否则进程内存；连不上自动回退 |

## 数据库

三种后端共用一套 GORM 模型。**驱动由 `EG_DB_DRIVER` 显式声明，网关不会根据 DSN 字符串猜测数据库类型。**

| 后端 | `EG_DB_DRIVER` | DSN 示例 | 说明 |
|---|---|---|---|
| **SQLite（默认）** | `sqlite`（可省略） | 留空，或 `data/gateway.db` | 零配置、单进程；适合本地开发与单机部署 |
| **PostgreSQL 13+** | `postgres` | `postgres://egw:密码@localhost:5432/easy_gateway?sslmode=disable` | 生产推荐；多实例可用 `LISTEN/NOTIFY` 协调 |
| **MySQL 8+** | `mysql` | `egw:密码@tcp(127.0.0.1:3306)/easy_gateway?charset=utf8mb4&parseTime=True&loc=UTC` | 通过 `SKIP LOCKED` 保证任务领取不重复 |

配对规则：

- 不设 driver 也不设 DSN → 默认 SQLite `data/gateway.db`。
- 设了 DSN（或 `DATABASE_URL`）却没设 driver → 启动失败并提示 `EG_DB_DRIVER is required ...`。
- driver 非 `sqlite` 时 DSN 必填；driver 写错（如 `postgresql`、`pg`）同样启动失败，错误信息会列出允许值。

DSN 注意事项：

- **PostgreSQL** 支持 URL 形式与 key-value 形式（`host=... user=... sslmode=disable`）。
  `postgresql://`、`postgresql+asyncpg://` 等 scheme 会被归一化为 `postgres://`。
  `sslmode=disable` 仅适合本机或容器内网；生产环境请使用 `verify-full`。
- **MySQL** 依赖 `parseTime=true` 才能扫描到 `time.Time`，`loc` 决定时区。
  两者缺失时网关会自动补为 `parseTime=true`、`loc=UTC`，已显式配置的值不会被覆盖。
- **SQLite** 直接写文件路径（相对路径基于工作目录，容器内为 `/app/data/gateway.db`）。
  父目录会自动创建；网关会追加 WAL、`busy_timeout` 与外键 pragma。
- **生产环境**不要使用 `root` 或数据库内置超级用户，也不要使用弱密码：请创建独立账号，
  只授予该库所需的权限。

表结构由版本化迁移自动创建，切换后端无需手工迁移。

### 多实例变更通知

单实例部署不需要任何配置：管理后台的改动在本进程内立即生效。

多实例时，一个实例修改配置、或某个上游 Key 进入冷却，其他实例需要被告知。通知分两层：

- **进程内**：始终启用，事件总线直接分发，零延迟。
- **跨实例（可选）**：按 `EG_NOTIFY_BACKEND` 选择传输层。

| 模式 | 条件 | 传播延迟 |
|---|---|---|
| `redis` | 设置 `EG_REDIS_URL` | 即时 |
| `postgres` | `EG_DB_DRIVER=postgres` | 即时 |
| `poll` | 默认兜底 | 最多 30 秒 |
| `off` | 显式关闭 | 不跨实例 |

`auto`（默认）按上述顺序自动选择。Redis 是可选的加速层而非必需依赖：未配置时不会
要求安装，连不上时会记录警告并降级到轮询，不影响启动。

## HTTP 接口

对外暴露 OpenAI 官方路径，另有 Anthropic Messages 与 Gemini generateContent 入口。
鉴权支持三种等价写法：`Authorization: Bearer sk-eg-...`（OpenAI）、
`x-api-key: sk-eg-...`（Anthropic/SDK）或 `x-goog-api-key: sk-eg-...`（Google SDK）。

```text
POST /v1/chat/completions        POST /v1/responses
POST /v1/messages                POST /v1/messages/count_tokens
POST /v1/embeddings              POST /v1/images
GET  /v1/images/{id}
POST /v1/images/edits            POST /v1/audio/speech
POST /v1/audio/transcriptions    POST /v1/audio/translations
POST /v1/videos                  GET  /v1/videos/{id}
POST /v1/moderations             POST /v1/rerank
GET  /v1/models                  GET  /v1/models/{model...}
POST /v1/raw/{provider}/{path...}
POST /v1beta/models/{model}:generateContent
POST /v1beta/models/{model}:streamGenerateContent   （?alt=sse）
POST /v1beta/models/{model}:countTokens
GET  /v1beta/models              GET  /v1beta/openai/models
```

四条 chat 入口（`/v1/chat/completions`、`/v1/responses`、`/v1/messages`、
`/v1beta/models/*`）共用同一条 canonical 管道：
入站格式只决定**进来时怎么解析、出去时怎么渲染**，路由、钩子、计费与重试都只看见 OpenAI chat 形状。
因此 OpenAI chat 形状的上游即可服务 Anthropic（Claude Code）、Responses（Codex）
与 Gemini SDK 客户端，无需上游本身支持这些协议。

Gemini 的模型与动作在 URL 里（`models/{model}:{action}`），所以它单独解析路径；
`:streamGenerateContent` 与 `?alt=sse` 都表示流式，`:countTokens` 按本地估算返回，不消耗上游调用。

`/v1/images` 与 `/v1/videos` 是同一套任务入口：适配器声明异步时返回任务对象，
客户端用 `{id}` 查询，产物地址在任务对象的 `result` 数组里；没声明时一次请求直接返回上游响应。

> **反向代理后部署**：后台「游乐场」调用的是本进程自己的 `/v1`，默认用 `EG_LISTEN`
> 的内网地址，**不使用请求的 Host**。若前面有终止 TLS 的代理，http 访问公网域名通常会被
> 301 到 https，转发出去的 POST 会被重放成 GET：日志表现为一条 `GET /v1/... 404` 紧跟一条
> `POST /api/playground/proxy 404`。只有在本进程监听地址无法自连时，才需要用
> `EG_SELF_URL` 指定一个内网可达的地址。

运维端点：

| 路径 | 说明 |
|---|---|
| `GET /healthz` | 存活探针 |
| `GET /readyz` | 就绪探针（校验数据库连通性） |
| `GET /metrics` | Prometheus 指标 |
| `GET /` | 管理后台 SPA |

## 编写适配器

适配器示例位于 [`examples/providers/`](examples/providers/)。在 `.js` 顶部加一行引用即可获得
编辑器类型提示：

```js
/// <reference path="./easy-gateway.d.ts" />
```

五个示例覆盖四种形态：

| 文件 | 形态 |
|---|---|
| `anthropic.js` | 零 JS：`format: 'anthropic'`，由 Go 原生转换 |
| `deepseek.js` | 零 JS：一个模型挂载两种协议端点 |
| `openai.js` | 直传 + 一个 `beforeRequestUpstream` 钩子 |
| `kling.js` | 任务：`afterRequestUpstream` 返回 `jobId` 转入轮询 |

端点的 `format` 是上游线协议，Go 原生支持四种：

| format | 说明 |
|---|---|
| 省略 / `openai` | OpenAI chat 直传（只定点改 model / defaults / remove） |
| `anthropic` | 转成 Anthropic Messages（含流式 SSE） |
| `responses` | 转成 OpenAI Responses（含流式 SSE） |
| `gemini` | 转成 Gemini generateContent（含流式 SSE） |

`gemini` 端点的路径用 `{model}` 占位符，发送时替换成模型的 upstreamId：

```js
{
  id: 'gemini-2.5-pro', kind: 'chat',
  endpoints: [{ format: 'gemini', path: '/v1beta/models/{model}:generateContent' }],
  caps: { stream: true, tools: true, vision: true, reasoning: true },
  pricing: { inputPerMTok: 1.25, outputPerMTok: 10 },
}
```

`anthropic` / `responses` / `gemini` 只适用于 `kind: 'chat'`；其余模态用 `openai` 直传。

任务式入口（`POST /v1/videos`、`/v1/images`）POST 立刻返回 `queued` 任务对象，
第一次上游请求由 worker 发出；`afterRequestUpstream` 返回 `jobId` 就转轮询，返回终态或产物
就当场结算。同步入口（`/v1/chat/completions` 等）仍是一次上游请求拿到答案。
单个上游一次出片、不建任务时，worker 把上游响应原样收下，按声明价或 `beforeSettle` 结算。

钩子作用于供应商级别：一旦声明，该供应商下的所有模型都会进入 JS 运行时。仅个别模型需要 JS 时，
应拆分为独立适配器文件。

- 适配器文件变更热加载（防抖 300 ms）。
- 加载失败时保留上一个可用版本，错误显示在后台「供应商」页。
- 插件声明的模型只是可选清单：创建供应商不会自动添加模型，需在供应商抽屉里
  从插件当前支持的模型中选择添加。插件更新后，可选清单立即是最新的；已添加的
  模型不受影响，插件不再声明的模型会标记为「插件已移除」并由路由跳过。
- 不支持符号链接；单个适配器上限 256 KB。

## 构建与测试

```bash
# 前端（产物写入 internal/ui/dist，随 go:embed 打包进二进制；产物不入库）
cd web && pnpm install && pnpm build && cd ..

# 后端
CGO_ENABLED=0 go build -o egw ./cmd/egw

# 测试（默认 SQLite，无需数据库服务）
go test ./...

# 对真实 PostgreSQL / MySQL 运行同一套集成测试
# -p 1：internal/store 与 internal/e2e 迁移同一个库，不能并行
EG_TEST_DRIVER=postgres \
EG_TEST_DSN='postgres://u:p@localhost:5432/egw_test?sslmode=disable' \
  go test -p 1 ./internal/store ./internal/e2e
```

也可使用 [Makefile](Makefile) 中的快捷目标：

```bash
make build        # 编译二进制
make test         # 运行全部测试
make web          # 构建前端
make lint         # go vet
make test-postgres EG_TEST_DRIVER=postgres EG_TEST_DSN='postgres://...'
```

前端未构建时后端仍可启动，`/` 会显示一个提示页。

## 项目结构

```text
.
├── cmd/egw/                 # 入口：配置装载、启动、优雅关闭
├── internal/
│   ├── api/
│   │   ├── ingress/         # 客户端 API（/v1/*）
│   │   └── admin/           # 管理端 API（/api/*）
│   ├── ui/                  # 内嵌前端产物与回退页（dist 不入库）
│   ├── auth/                # 会话与 API 密钥鉴权
│   ├── billing/             # 计价、预扣、结算
│   ├── config/              # 环境变量与 dotenv 装载
│   ├── endpoint/            # 端点声明与协议转换构建
│   ├── engine/              # 请求主链路与流式处理
│   ├── jobrunner/           # 异步任务（视频等）
│   ├── jsengine/            # sobek 运行时池与宿主 API
│   ├── keypool/             # Key 选择、冷却与租约
│   ├── loader/              # 适配器加载与热更新
│   ├── protocol/            # 规范请求 / 响应类型
│   ├── provider/            # 供应商规格解析与注册表
│   ├── retry/               # 错误分类与退避
│   ├── router/              # 公开模型路由
│   ├── secure/              # 加密与密钥派生
│   ├── ssrf/                # 上游地址校验
│   └── store/               # GORM 模型与持久化
├── examples/providers/      # 适配器示例与 .d.ts
├── web/                     # 管理后台源码（React 19）
└── docs/                    # 设计与实现文档
```

## 文档

| 文档 | 内容 |
|---|---|
| [docs/design.md](docs/design.md) | 架构、数据模型、JS 契约、路由、计费、安全 |
| [docs/implementation-plan.md](docs/implementation-plan.md) | 包边界、核心类型、主链路、测试策略 |
| [docs/frontend-plan.md](docs/frontend-plan.md) | 管理后台前端设计 |
| [examples/providers/easy-gateway.d.ts](examples/providers/easy-gateway.d.ts) | 适配器类型定义 |


## 参与贡献

1. 提交 Issue 描述问题或需求，附最小复现。
2. Fork 后从 `main` 拉出特性分支。
3. 保持 `go test ./...` 与 `go vet ./...` 通过；新增行为请附测试。
4. 提交 Pull Request，说明动机、变更范围与验证方式。

适配器请优先放在 `examples/providers/`，保持零构建（纯 JS）。

## 开源协议

本项目基于 [GNU Affero General Public License v3.0](LICENSE) 开源。

- 任何基于本项目的二创、修改版本在对外分发（包括通过网络提供服务的场景）时，必须以相同协议公开修改后的源代码。
- 保留原作者版权声明与协议文本；详见 [LICENSE](LICENSE) 全文。
