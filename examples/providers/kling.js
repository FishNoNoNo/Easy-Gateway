/// <reference path="./easy-gateway.d.ts" />
/**
 * 可灵视频适配器（阶段钩子，合并写法）
 *
 * 异步由插件声明：afterCreate 返回 { jobId }，Go 就接管轮询直到终态。
 * 客户端看到的是任务对象（/v1/videos 是任务式入口），与钩子无关。
 * beforeContent 给出产物地址，下载由 Go 做。
 *
 * ⚠️ 教学示例：字段名、状态值、认证方式以官方文档为准。
 */

defineProvider({
  apiVersion: 1,
  id: 'kling',
  name: '可灵 AI',
  baseUrl: 'https://api-beijing.klingai.com',

  auth: { type: 'bearer' },
  defaultTimeoutMs: 60000,
  defaultWeight: 100,

  asyncDefaults: {
    intervalMs: 3000,
    maxIntervalMs: 15000,
    timeoutMs: 900000,
  },

  models: [
    {
      id: 'kling-v2-master',
      kind: 'video',
      caps: { stream: false, vision: true },
      pricing: { currency: 'CNY', perSecond: 0.35 },
      request: {
        modelField: 'model_name',
        defaults: { cfg_scale: 0.5 },
      },
      // HTTP 200 但业务失败必须声明，否则会把失败当成功去轮询不存在的任务。
      businessError: {
        codePath: 'code',
        okValues: [0, '0', 'SUCCEED'],
        messagePath: 'message',
      },
      binaryResponse: false,
    },
  ],

  hooks: ['beforeRequest', 'afterCreate', 'beforePoll', 'afterPoll', 'beforeContent'],

  // 客户端请求 → 创建请求
  beforeRequest(ctx) {
    const b = ctx.body || {}
    const upstreamBody = {
      model_name: ctx.model.upstreamId,
      prompt: b.prompt || '',
      mode: b.mode || 'std',
      duration: normaliseDuration(b.seconds),
    }
    if (b.negative_prompt) upstreamBody.negative_prompt = b.negative_prompt
    if (b.size) upstreamBody.aspect_ratio = sizeToAspect(b.size)
    if (b.input_reference) upstreamBody.image = normaliseImageRef(b.input_reference)
    if (ctx.async && ctx.async.callbackUrl) upstreamBody.callback_url = ctx.async.callbackUrl

    // 异步任务创建前按「单价 × 预估时长」预扣，终态多退少补。
    // ctx.pricing 已是微美元/单位，不要再乘 1e6 或汇率。
    const seconds = Number(b.seconds || 5)
    const unit = (ctx.pricing && ctx.pricing.perSecond) || 0
    ctx.reserve = {
      micros: Math.round(unit * seconds),
      reason: 'perSecond ' + unit + ' × ' + seconds + 's',
    }

    return { method: 'POST', path: '/v1/videos/text2video', body: upstreamBody }
  },

  // 返回 jobId = 声明异步
  afterCreate(ctx) {
    const d = ((ctx.response && ctx.response.json) || {}).data || {}
    if (!d.task_id) throw gw.error('upstream_no_job_id', '创建响应里没有 data.task_id')
    // 上游创建时就可能已进入 processing，如实上报。
    return {
      jobId: d.task_id,
      status: d.task_status === 'processing' ? 'in_progress' : 'queued',
      progress: 0,
    }
  },

  // 每轮轮询：地址与创建不同
  beforePoll(ctx) {
    if (!ctx.async || !ctx.async.jobId) throw gw.error('missing_job_id', 'poll 阶段还没有 jobId')
    ctx.request.method = 'GET'
    ctx.request.url =
      ctx.request.baseUrl + '/v1/videos/text2video/' + encodeURIComponent(ctx.async.jobId)
    return undefined
  },

  afterPoll(ctx) {
    const d = ((ctx.response && ctx.response.json) || {}).data || {}
    const st = d.task_status

    if (st === 'failed') {
      return {
        status: 'failed',
        error: { code: 'upstream_failed', message: d.task_status_msg || '视频生成失败' },
      }
    }

    if (st === 'submitted' || st === 'processing') {
      return {
        status: st === 'submitted' ? 'queued' : 'in_progress',
        progress: typeof d.progress === 'number' ? d.progress : undefined,
      }
    }

    // 上游字面量是 "succeed" 而非 "succeeded"，写错会卡到超时。
    if (st === 'succeed' || st === 'succeeded') {
      const videos = (d.task_result && d.task_result.videos) || []
      const first = videos[0] || {}
      if (!first.url) {
        return {
          status: 'failed',
          error: { code: 'upstream_no_output', message: '任务成功但未返回视频地址' },
        }
      }
      return {
        status: 'completed',
        progress: 100,
        urls: [first.url],
        seconds: toNumber(first.duration),
        size: first.width && first.height ? first.width + 'x' + first.height : undefined,
      }
    }

    // 未知状态保守继续轮询，不要当完成。
    gw.log('warn', 'kling: 未知任务状态，继续轮询', { status: st, jobId: ctx.async.jobId })
    return { status: 'in_progress' }
  },

  // 客户端 GET /v1/videos/{id}/content：只给地址，下载由 Go 做
  beforeContent(ctx) {
    const urls = (ctx.async && ctx.async.urls) || []
    if (!urls.length) throw gw.error('no_output', '任务尚未产出可下载的文件')
    return {
      url: urls[0],
      headers: {},
      filename: 'kling-' + ctx.async.jobId + '.mp4',
      contentType: 'video/mp4',
    }
  },

  selftest() {
    return { ok: true }
  },
})

function normaliseDuration(seconds) {
  if (seconds == null) return '5'
  const s = String(seconds)
  if (s === '5' || s === '10') return s
  const picked = Number(seconds) <= 5 ? '5' : '10'
  gw.log('warn', 'kling: 时长取整到最近档位', { requested: seconds, used: picked })
  return picked
}

function toNumber(v) {
  if (v == null) return undefined
  const n = Number(v)
  return isNaN(n) ? undefined : n
}

function sizeToAspect(size) {
  const m = /^(\d+)x(\d+)$/.exec(String(size).trim())
  if (!m) return '16:9'
  const w = parseInt(m[1], 10)
  const h = parseInt(m[2], 10)
  if (!w || !h) return '16:9'

  const known = {
    '16:9': [[1920, 1080], [1280, 720], [2560, 1440], [3840, 2160]],
    '9:16': [[1080, 1920], [720, 1280], [1440, 2560]],
    '1:1': [[1024, 1024], [1080, 1080]],
    '4:3': [[1024, 768], [1440, 1080]],
    '3:4': [[768, 1024], [1080, 1440]],
    '21:9': [[2560, 1080]],
  }
  for (const ratio in known) {
    for (const pair of known[ratio]) {
      if (Math.abs(w / h - pair[0] / pair[1]) < 0.01) return ratio
    }
  }
  const g = gcd(w, h)
  return w / g + ':' + h / g
}

function gcd(a, b) {
  while (b) {
    const t = b
    b = a % b
    a = t
  }
  return a
}

function normaliseImageRef(ref) {
  if (!ref) return ''
  if (typeof ref === 'string') return ref
  if (ref.image_url && ref.image_url.url) return ref.image_url.url
  if (ref.url) return ref.url
  return ''
}
