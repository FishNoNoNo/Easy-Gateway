/// <reference path="./easy-gateway.d.ts" />
/**
 * 可灵视频适配器（细分钩子版）
 * 与 kling.js 同一个上游，每个阶段一对专用钩子，一个函数只做一件事。
 * 签名放在 afterRequest：此时专用钩子拼好的 URL / body 已定。
 * ⚠️ 教学示例：字段名、状态值以官方文档为准。
 */

defineProvider({
  apiVersion: 1,
  id: 'kling-detailed',
  name: '可灵 AI（细分钩子版）',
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

  hooks: [
    'beforeCreate', 'afterCreate',
    'beforePoll', 'afterPoll',
    'beforeCancel', 'afterCancel',
    'beforeContent', 'afterContent',
  ],

  beforeCreate(ctx) {
    return toCreateRequest(ctx)
  },

  afterCreate(ctx) {
    const d = ((ctx.response || {}).json || {}).data || {}
    if (!d.task_id) throw gw.error('upstream_no_job_id', '创建响应里没有 data.task_id')
    return {
      jobId: d.task_id,
      status: d.task_status === 'processing' ? 'in_progress' : 'queued',
      progress: 0,
      raw: d,
    }
  },

  // 轮询路径与创建不同：GET .../{jobId}
  beforePoll(ctx) {
    ctx.request.method = 'GET'
    ctx.request.url =
      ctx.request.baseUrl + '/v1/videos/text2video/' + encodeURIComponent(ctx.async.jobId)
  },

  afterPoll(ctx) {
    return parsePollResponse(ctx)
  },

  beforeCancel(ctx) {
    return {
      method: 'POST',
      path: '/v1/videos/text2video/' + encodeURIComponent(ctx.async.jobId) + '/cancel',
    }
  },

  afterCancel(ctx) {
    return { status: 'canceled' }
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

  // 上游常返回 octet-stream 或无扩展名，统一改写成可预测的文件名与类型。
  afterContent(ctx) {
    const c = ctx.content
    if (!c) return
    return {
      url: c.url,
      filename: String(c.filename || ('kling-' + ctx.async.jobId)).replace(/\.[^.]+$/, '') + '.mp4',
      contentType: 'video/mp4',
    }
  },

  selftest() {
    function mk(phase, over) {
      return Object.assign(
        {
          traceId: 'selftest',
          phase: phase,
          model: {
            upstreamId: 'kling-v2-master',
            publicName: 'kling-v2-master',
            kind: 'video',
            baseUrl: 'https://api-beijing.klingai.com',
          },
          provider: { config: {} },
          async: { callbackUrl: 'https://gw.example.com/v1/videos/cb/abc' },
          body: { prompt: '一只猫在弹钢琴', seconds: 5, size: '1280x720' },
          request: {
            baseUrl: 'https://api-beijing.klingai.com',
            url: 'https://api-beijing.klingai.com/v1/videos/text2video',
            method: 'POST',
            headers: {},
            query: {},
            body: {},
          },
          state: {},
        },
        over || {}
      )
    }

    const createReq = toCreateRequest(mk('create'))
    if (!createReq || createReq.method !== 'POST') throw new Error('selftest: create 方法不对')
    if (createReq.path !== '/v1/videos/text2video') throw new Error('selftest: create 路径不对')
    if (createReq.body.duration !== '5') throw new Error('selftest: duration 应为字符串 "5"')
    if (createReq.body.aspect_ratio !== '16:9') throw new Error('selftest: aspect_ratio 转换失败')
    if (!createReq.body.callback_url) throw new Error('selftest: callback_url 未注入')

    const pollCtx = mk('poll', { async: { jobId: 't1' } })
    toPollRequest(pollCtx)
    if (pollCtx.request.method !== 'GET') throw new Error('selftest: poll 方法应为 GET')
    if (pollCtx.request.url.indexOf('/text2video/t1') === -1) {
      throw new Error('selftest: 轮询 URL 异常: ' + pollCtx.request.url)
    }

    const created = parseCreateResponse({
      response: { json: { data: { task_id: 't1', task_status: 'submitted' } } },
    })
    if (created.jobId !== 't1') throw new Error('selftest: afterCreate 未解析 jobId')

    const cases = [
      ['submitted', 'queued'],
      ['processing', 'in_progress'],
      ['succeed', 'completed'],
      ['failed', 'failed'],
    ]
    for (const [up, want] of cases) {
      const data = { task_status: up }
      if (up === 'succeed') data.task_result = { videos: [{ url: 'u', duration: '5' }] }
      if (up === 'failed') data.task_status_msg = 'x'
      const got = parsePollResponse({ response: { json: { data } }, async: {} })
      if (got.status !== want) {
        throw new Error('selftest: ' + up + ' → ' + got.status + '，期望 ' + want)
      }
    }

    const empty = parsePollResponse({
      response: { json: { data: { task_status: 'succeed', task_result: { videos: [] } } } },
      async: {},
    })
    if (empty.status !== 'failed') throw new Error('selftest: 无产物未判失败')

    const cOut = normaliseContent({
      async: { jobId: 't1' },
      content: { url: 'https://cdn/v', filename: 'kling-t1', contentType: 'application/octet-stream' },
    })
    if (cOut.filename !== 'kling-t1.mp4') throw new Error('selftest: content 文件名不对: ' + cOut.filename)

    return { ok: true }
  },
})

function toCreateRequest(ctx) {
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

  // 异步任务创建前按「单价 × 预估时长」预扣；ctx.pricing 已是微美元/单位。
  const seconds = Number(b.seconds || 5)
  const unit = (ctx.pricing && ctx.pricing.perSecond) || 0
  ctx.reserve = {
    micros: Math.round(unit * seconds),
    reason: 'perSecond ' + unit + ' × ' + seconds + 's',
  }

  return { method: 'POST', path: '/v1/videos/text2video', body: upstreamBody }
}

function toPollRequest(ctx) {
  ctx.request.method = 'GET'
  ctx.request.url =
    ctx.request.baseUrl + '/v1/videos/text2video/' + encodeURIComponent(ctx.async.jobId)
}

/** @returns {AsyncCreateResult} */
function parseCreateResponse(ctx) {
  const d = ((ctx.response || {}).json || {}).data || {}
  if (!d.task_id) throw gw.error('upstream_no_job_id', '创建响应里没有 data.task_id')
  return {
    jobId: d.task_id,
    status: d.task_status === 'processing' ? 'in_progress' : 'queued',
    progress: 0,
    raw: d,
  }
}

/** @returns {AsyncPollResult} */
function parsePollResponse(ctx) {
  const d = ((ctx.response || {}).json || {}).data || {}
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
  gw.log('warn', 'kling: 未知任务状态，继续轮询', { status: st })
  return { status: 'in_progress' }
}

/** @returns {AsyncContentResult} */
function normaliseContent(ctx) {
  const c = ctx.content || {}
  const base = String(c.filename || ('kling-' + (ctx.async && ctx.async.jobId)))
  return {
    url: c.url,
    filename: base.replace(/\.[^.]+$/, '') + '.mp4',
    contentType: 'video/mp4',
  }
}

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
