/// <reference path="./easy-gateway.d.ts" />
/**
 * 字节跳动 火山方舟（Ark）音频适配器
 * Seed-Audio-1.5（doubao-seed-audio-1-5-261128）走 /api/v3/contents/generations：
 * 文本 + 参考素材（图片 / 视频 / 音频）生成音频，可选返回视频和字幕产物。
 * 请求按本项目音频约定：input（提示词）、audio_urls / video_urls / image_urls、format、include 等；
 * 响应写进自由 result：audio / audios / video / subtitles / subtitles_source。
 * 用量：usage.duration_ms 是毫秒，换算成秒写回 usage.duration 供计费。
 * 价格：文生音频 1 元/分钟（参考视频 6 元/分钟等以官方为准），这里按 1 元/分钟折算每秒。
 * ⚠️ 模型 ID 与价格以官方文档为准。
 */

defineProvider({
    apiVersion: 1,
    id: "bytedance-audio",
    name: "ByteDance Audio",
    baseUrl: "https://ark.cn-beijing.volces.com",
    auth: { type: "bearer" },
    defaultTimeoutMs: 600000,

    models: [
        {
            id: "doubao-seed-audio-1-5-261128",
            kind: "speech",
            endpoints: [{ path: "/api/v3/contents/generations" }],
            caps: { audioOut: true, vision: true },
            pricing: { currency: "CNY", perSecond: 0.016667 },
        },
    ],

    hooks: ["onClientRequest", "afterRequestUpstream", "beforeResponseClient"],

    onClientRequest(ctx) {
        return mapping(ctx);
    },

    afterRequestUpstream(ctx) {
        const r = ctx.response && ctx.response.json;
        if (!r) {
            throw new Error("no data in response");
        }
        return { usage: usageOf(r) };
    },

    beforeResponseClient(ctx) {
        const r = ctx.response && ctx.response.json;
        if (!r) {
            throw new Error("no data in response");
        }
        return resultOf(r);
    },
});

function mapping(ctx) {
    const body = ctx.body;
    const content = [{ type: "text", text: body.input || "" }];
    for (const url of body.audio_urls || []) {
        content.push({
            type: "audio_url",
            audio_url: { url: url },
            role: "reference_audio",
        });
    }
    for (const url of body.video_urls || []) {
        content.push({
            type: "video_url",
            video_url: { url: url },
            role: "reference_video",
        });
    }
    for (const url of body.image_urls || []) {
        content.push({
            type: "image_url",
            image_url: { url: url },
            role: "reference_image",
        });
    }
    const req = { model: ctx.model.upstreamId, content: content };
    if (body.format) {
        req.output_format = body.format;
    }
    if (body.audio_config) {
        req.audio_config = body.audio_config;
    }
    if (body.include) {
        req.include = body.include;
    }
    if (body.watermark !== undefined) {
        req.watermark = body.watermark;
    }
    if (body.dubbing_config) {
        req.dubbing_config = body.dubbing_config;
    }
    return { body: req };
}

function resultOf(r) {
    const c = r.content || {};
    const audios = c.audios || [];
    const result = {};
    if (audios.length > 0) {
        result.audio = {
            url: audios[0].url || "",
            format: r.output_format || "",
        };
        result.audios = audios;
    }
    if (c.video_url) {
        result.video = { url: c.video_url };
    }
    if (c.subtitles) {
        result.subtitles = c.subtitles;
    }
    if (c.subtitles_source) {
        result.subtitles_source = c.subtitles_source;
    }
    return result;
}

function usageOf(r) {
    const u = r.usage || {};
    const ms = u.final_duration_ms || u.duration_ms;
    if (!ms) {
        return {};
    }
    return { duration: ms / 1000 };
}
