/// <reference path="./easy-gateway.d.ts" />
/**
 * ctx.reserve 预扣示例
 * ====================
 *
 * 同一个适配器里放两个模型，覆盖两种入口：
 *
 *   demo-video  kind=video   /v1/videos       异步任务
 *   demo-image  kind=image   /v1/images       同步请求
 *
 * 两个模型都写 ctx.reserve，Go 都会在**发出上游请求之前**扣额度，
 * 只是记账落点不同：
 *
 *   同步   → requests.cost_micros，finalize 里 delta = 实计 − 已预占
 *   异步   → async_jobs.reserved_micros，终态 settleTerminal 里多退少补
 *
 * 单位契约（最容易写错的一条）：
 *   ctx.pricing.* 是**已折算成微美元**的单价 —— 直接乘用量，不乘汇率、不乘 1e6。
 *   ctx.reserve 的 micros 按它自己的 currency 书写 —— 缺省 USD 即微美元。
 *
 * 所以下面有两种等价写法，选一种：
 *
 *   // A. 用 ctx.pricing（微美元/秒）→ 预扣就是 USD，不用写 currency
 *   ctx.reserve = { micros: ctx.pricing.perSecond * duration }
 *
 *   // B. 直接写人民币 → 必须带 currency: 'CNY'，否则会被当成美元
 *   ctx.reserve = { micros: 0.17 * 1e6 * duration, currency: 'CNY' }
 *
 * 示例用 A：价格只在 pricing 里写一次，改价不用改钩子。
 */

defineProvider({
    apiVersion: 1,
    id: "reserve-demo",
    name: "Reserve Demo",
    baseUrl: "https://api.example.com",
    auth: { type: "bearer" },
    defaultTimeoutMs: 300000,

    asyncDefaults: {
        intervalMs: 3000,
        maxIntervalMs: 15000,
        timeoutMs: 900000,
    },

    models: [
        // ---------------------------------------------------------------- 视频
        {
            id: "demo-video",
            kind: "video",
            // 声明价写人民币；Go 按当时汇率折成微美元放进 ctx.pricing。
            // 这里写的 0.17 CNY/秒 是 1080p 的基础价，分辨率档位在 beforeSettle 里调。
            pricing: { currency: "CNY", perSecond: 0.17 },
            caps: { json: true },
        },

        // ---------------------------------------------------------------- 图片
        {
            id: "demo-image",
            kind: "image",
            endpoints: [{ format: "openai", path: "/v1/images/generations" }],
            caps: { json: true },
            // 同步请求：预扣靠 beforeRequest，结算靠声明价，不需要 beforeSettle。
            pricing: {
                currency: "CNY",
                perImage: { "1k": 0.0085, "2k": 0.015, "4k": 0.022 },
            },
        },
    ],

    hooks: [
        "onClientRequest",
        "beforeRequestUpstream",
        "afterRequestUpstream",
        "beforeSettle",
    ],

    // 客户端请求：整理 body、声明异步、写预扣。
    onClientRequest(ctx) {
        const model = ctx.model.upstreamId;
        const body = ctx.body || {};

        if (model === "demo-video") {
            // 1) 声明这次请求是异步的：worker 会接管第一次上游请求与后续轮询。
            ctx.async.enabled = true;

            // 2) 预扣：按「秒 × 单价」估一个上限。
            //    ctx.pricing.perSecond 已经是微美元/秒，直接乘，不要乘汇率。
            const p = ctx.pricing || {};
            const duration = Number(body.duration || 5);
            const unit = p.perSecond || 0;
            ctx.reserve = {
                micros: Math.round(unit * duration),
                reason: "perSecond " + unit + " × " + duration + "s",
            };
            // 预占失败（额度不足）时 Go 直接回 402，上游请求不会发出。

            ctx.body = {
                model: body.model,
                duration,
                resolution: body.resolution || "1080p",
                ratio: body.ratio || "16:9",
                prompt: body.prompt,
            };
            return;
        }

        if (model === "demo-image") {
            // 同步上游：不声明异步，worker 一次请求拿到答案。
            // 预扣照样生效，终态按声明价 perImage 结算，多退少补。
            const p = ctx.pricing || {};
            const per = p.perImage || {};
            const n = Number(body.n || 1);
            const size = body.size || "1k";
            const unit = per[size] || per["1k"] || 0;
            ctx.reserve = {
                micros: Math.round(unit * n * 0 + unit * n), // 与旧写法等价：unit × n
                reason: "perImage " + size + " × " + n,
            };
        }
    },

    // 每次打上游前：创建与轮询都在这里拼请求。
    beforeRequestUpstream(ctx) {
        if (ctx.stage === "poll") {
            return {
                method: "GET",
                path: "/v1/tasks/" + encodeURIComponent(ctx.async.jobId),
            };
        }
        return {
            method: "POST",
            path: "/v1/videos/generations",
            body: ctx.body,
        };
    },

    // 上游返回后：创建阶段取任务 id，轮询阶段映射状态。
    afterRequestUpstream(ctx) {
        const r = ctx.response.json || {};

        if (ctx.stage === "create") {
            const id = (r.data && r.data[0] && r.data[0].task_id) || r.task_id;
            if (!id)
                throw gw.error("upstream_no_job_id", "创建响应里没有 task_id");
            return { jobId: id, status: "in_progress" };
        }

        const d = r;
        if (d.status === "completed") {
            return {
                status: "completed",
                progress: 100,
                urls: (d.result && d.result.videos) || [],
                duration: d.duration,
                settle: true,
            };
        }
        if (d.status === "failed") {
            return {
                status: "failed",
                error: {
                    code: "upstream_failed",
                    message: d.message || "failed",
                },
            };
        }
        return { status: "in_progress", progress: d.progress || 0 };
    },

    // 终态计价：返回 CNY 报价，Go 折成 USD 后和预扣比较、多退少补。
    // 返回 null 则回退声明价（pricing.perSecond）。
    beforeSettle(ctx) {
        if (ctx.model.upstreamId !== "demo-video") return null;

        const body = ctx.body || {};
        const a = ctx.async || {};
        const duration = Number(a.duration || body.duration || 5);
        const resolution = body.resolution || "1080p";

        // 人民币单价：1080p 每个秒 0.17 元，720p / 480p 按档位打折
        let cnyPerSecond = 0.17;
        if (resolution === "720p") cnyPerSecond = 0.07;
        else if (resolution === "480p") cnyPerSecond = 0.035;

        return {
            // CNY 的「百万分之一元」：0.17 元 = 170000
            micros: Math.round(cnyPerSecond * 1e6 * duration),
            currency: "CNY",
            duration,
        };
    },
});

/* ------------------------------------------------------------------ 客户端
 *
 * 图片（同步 + 预扣）：
 *   POST /v1/images
 *   { "model": "demo-image", "prompt": "a cat", "size": "2k", "n": 2 }
 *
 *   时序：
 *     beforeRequest 写 reserve = perImage['2k'] × 2
 *       0.015 CNY × 2 = 0.03 CNY → 按 7.2 汇率 ≈ 4166 微美元，先扣
 *     → 上游返回 200
 *     → 结算：声明价 perImage['2k'] × 2 = 0.03 CNY ≈ 4166 微美元
 *     → delta = 0，不补不退
 *
 * 视频（异步 + 预扣 + 终态改价）：
 *   POST /v1/videos
 *   { "model": "demo-video", "prompt": "waves", "duration": 10, "resolution": "720p" }
 *
 *   时序：
 *     beforeRequest 写 reserve = perSecond(1080p 价) × 10
 *       0.17 CNY × 10 = 1.7 CNY ≈ 236111 微美元，先扣
 *     → 上游创建成功，job 行记 reserved_micros = 236111
 *     → 轮询到 completed，afterPoll 带回 duration=10
 *     → beforeSettle 返回 720p 价：0.07 CNY × 10 = 0.7 CNY ≈ 97222 微美元
 *     → delta = 236111 − 97222，退还 138889 微美元
 *
 *   若任务终态失败：默认 refundOnFailure=true，预扣全额退回。
 *
 * 上面两个数字由 e2e/example_reserve_test.go 固化验证，示例改坏了测试会红。
 */
