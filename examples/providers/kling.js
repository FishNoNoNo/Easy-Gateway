/// <reference path="./easy-gateway.d.ts" />
defineProvider({
    apiVersion: 1,
    id: "kling",
    name: "Kling",
    auth: { type: "bearer" },
    defaultTimeoutMs: 300000,
    // Polling fallback: without it a task has no deadline of its own and can
    // only be reaped by the stale-job sweep.
    asyncDefaults: {
        intervalMs: 3000,
        maxIntervalMs: 15000,
        timeoutMs: 900000,
    },
    baseUrl: "https://api-beijing.klingai.com",

    models: [
        {
            id: "kling-v2-master",
            kind: "video",
            endpoints: [{ path: "/v1/videos/text2video" }],
            caps: { json: true, vision: true },
            pricing: {
                currency: "CNY",
            },
            request: {
                modelField: "model_name",
                defaults: { cfg_scale: 0.5, mode: "std" },
            },
        },
    ],
    hooks: [
        "onClientRequest",
        "beforeRequestUpstream",
        "afterRequestUpstream",
        "beforeSettle",
    ],

    onClientRequest(ctx) {
        const body = ctx.body;
        if (body.duration && !(typeof body.duration === "number")) {
            throw new Error("duration must be a number");
        }

        const p = getProfile(ctx.model.upstreamId);
        if (body.duration && !p.duration.includes(body.duration)) {
            throw new Error("duration must be one of " + p.duration.join(", "));
        }
        if (body.ratio && !p.ratio.includes(body.ratio)) {
            throw new Error("ratio must be one of " + p.ratio.join(", "));
        }

        ctx.async.enabled = true;
        ctx.reserve = {
            micros: settle(ctx),
        };
        body.duration = String(body.duration || p.default_duration);
        if (ctx.async.callbackUrl) {
            body.callback_url = ctx.async.callbackUrl;
        }
        return {
            body: mapping(body),
        };
    },

    beforeRequestUpstream(ctx) {
        if (ctx.stage === "poll") {
            const jobId = ctx.async.jobId;
            return {
                path: `/v1/videos/text2video/${jobId}`,
            };
        }
        return {
            path: "/v1/videos/text2video",
            body: ctx.body,
        };
    },

    afterRequestUpstream(ctx) {
        if (ctx.stage === "poll") {
            const r = ctx.response.json;
            if (!r) {
                throw new Error("no response");
            }
            if (!r.code || r.code !== 0) {
                throw new Error(r.message || "no code in response");
            }
            if (!r.data) {
                throw new Error("no data in response");
            }
            const data = r.data;
            const status = data.task_status;
            // 上游状态字面量为 "succeed"。
            if (status === "succeed") {
                // result.videos[0].url 这个就是产物地址
                const videos = data.task_result.videos || [];
                const urls = [videos[0].url];
                return {
                    status: "completed",
                    urls: urls,
                    progress: 100,
                };
            }
            if (status === "failed") {
                return {
                    status: "failed",
                    error: {
                        code: "upstream_failed",
                        message: data.task_status_msg || "failed",
                    },
                };
            }
            return {
                status: "in_progress",
                progress: data.progress,
            };
        }
        const r = ctx.response.json;
        if (!r || !r.data) {
            throw new Error("no data in response");
        }
        const jobId = r.data.task_id;
        return {
            jobId: jobId,
            status: "in_progress",
        };
    },

    beforeSettle(ctx) {
        return {
            micros: ctx.reserve.micros,
        };
    },
});

const MODEL_MAP = {
    "kling-v2-master": {
        default_duration: 5,
        ratio: ["16:9", "9:16", "1:1"],
        duration: [5, 10],
    },
};

function getProfile(model) {
    return MODEL_MAP[model];
}

function mapping(body) {
    if (body.ratio) {
        body.aspect_ratio = body.ratio;
        body.ratio = undefined;
    }
    return body;
}

function settle(ctx) {
    const body = ctx.body;
    const model = ctx.model.upstreamId;

    const p = getProfile(model);
    const duration = body.duration || p.default_duration;

    if (model === "kling-v2-master") {
        let unit = 0.35;
        return unit * 1000000 * duration;
    }
    throw new Error("unknown model");
}
