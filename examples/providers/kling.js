/// <reference path="./easy-gateway.d.ts" />
/** 可灵视频适配器示例；字段名与状态值以官方文档为准。 */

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
      // 业务错误码：HTTP 200 时也按该字段判定成败。
      businessError: {
        codePath: 'code',
        okValues: [0, '0', 'SUCCEED'],
        messagePath: 'message',
      },
      binaryResponse: false,
    },
  ],

  hooks: ['beforeRequest', 'afterCreate', 'beforePoll', 'afterPoll', 'beforeContent'],

  beforeRequest(ctx) {
    const b = ctx.body || {}
    const upstreamBody = {
      model_name: ctx.model.upstreamId,
      prompt: b.prompt || '',
      mode: b.mode || 'std',
      duration: normaliseDuration(b.duration),
    }
    if (b.negative_prompt) upstreamBody.negative_prompt = b.negative_prompt
    if (b.size) upstreamBody.aspect_ratio = sizeToAspect(b.size)
    if (b.input_reference) upstreamBody.image = normaliseImageRef(b.input_reference)
    if (ctx.async && ctx.async.callbackUrl) upstreamBody.callback_url = ctx.async.callbackUrl

    // ctx.pricing 为微美元/单位。
    const duration = Number(b.duration || 5)
    const unit = (ctx.pricing && ctx.pricing.perSecond) || 0
    ctx.reserve = {
      micros: Math.round(unit * duration),
      reason: 'perSecond ' + unit + ' × ' + duration + 's',
    }

    return { method: 'POST', path: '/v1/videos/text2video', body: upstreamBody }
  },

  // 返回 jobId = 声明异步
  afterCreate(ctx) {
    const d = ((ctx.response && ctx.response.json) || {}).data || {}
    if (!d.task_id) throw gw.error('upstream_no_job_id', '创建响应里没有 data.task_id')
    return {
      jobId: d.task_id,
      status: d.task_status === 'processing' ? 'in_progress' : 'queued',
      progress: 0,
    }
  },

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

    // 上游状态字面量为 "succeed"。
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
        duration: toNumber(first.duration),
        size: first.width && first.height ? first.width + 'x' + first.height : undefined,
      }
    }

    // 未知状态按进行中继续轮询。
    gw.log('warn', 'kling: 未知任务状态，继续轮询', { status: st, jobId: ctx.async.jobId })
    return { status: 'in_progress' }
  },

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
