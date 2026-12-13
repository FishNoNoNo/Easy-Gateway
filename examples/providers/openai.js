/// <reference path="./easy-gateway.d.ts" />
/**
 * OpenAI 适配器
 * 8 个模型全部走 openai 端点直传；o4-mini 用钩子改字段名。
 * ⚠️ 钩子是供应商级的：声明后本文件所有模型都会进 JS。
 *    在意快路径就把 o4-mini 拆成独立文件（见 design.md 5.9）。
 * ⚠️ 模型 ID 与价格以官方文档为准。
 */

defineProvider({
    apiVersion: 1,
    id: "openai",
    name: "OpenAI",
    baseUrl: "https://api.openai.com",
    auth: { type: "bearer" },
    defaultTimeoutMs: 300000,

    models: [
        {
            id: "gpt-4.1",
            kind: "chat",
            endpoints: [{ format: "openai", path: "/v1/chat/completions" }],
            caps: {
                stream: true,
                tools: true,
                vision: true,
                json: true,
                files: true,
            },
            limits: { context: 1047576, maxOutput: 32768 },
            pricing: {
                inputPerMTok: 2,
                outputPerMTok: 8,
                cachedInputPerMTok: 0.5,
            },
            streamUsage: true,
        },
        {
            id: "gpt-4o-mini",
            kind: "chat",
            endpoints: [{ format: "openai", path: "/v1/chat/completions" }],
            caps: { stream: true, tools: true, vision: true, json: true },
            limits: { context: 128000, maxOutput: 16384 },
            pricing: {
                inputPerMTok: 0.15,
                outputPerMTok: 0.6,
                cachedInputPerMTok: 0.075,
            },
            streamUsage: true,
        },
        {
            id: "o4-mini",
            kind: "chat",
            endpoints: [{ format: "openai", path: "/v1/chat/completions" }],
            caps: {
                stream: true,
                tools: true,
                vision: true,
                reasoning: true,
                json: true,
            },
            limits: { context: 200000, maxOutput: 100000 },
            pricing: {
                inputPerMTok: 1.1,
                outputPerMTok: 4.4,
                cachedInputPerMTok: 0.275,
            },
            streamUsage: true,
        },
        {
            id: "text-embedding-3-large",
            kind: "embedding",
            endpoints: [{ format: "openai", path: "/v1/embeddings" }],
            caps: {},
            limits: { context: 8191 },
            pricing: { inputPerMTok: 0.13 },
        },
        {
            id: "gpt-image-1",
            kind: "image",
            endpoints: [{ format: "openai", path: "/v1/images/generations" }],
            caps: { multipleImages: true },
            pricing: { perImage: { "1024x1024": 0.04, "1024x1024/hd": 0.08 } },
        },
        {
            id: "gpt-4o-mini-tts",
            kind: "speech",
            endpoints: [{ format: "openai", path: "/v1/audio/speech" }],
            caps: { audioOut: true },
            pricing: { perChar: 0.000015 },
            binaryResponse: true,
        },
        {
            id: "gpt-4o-transcribe",
            kind: "transcription",
            endpoints: [{ format: "openai", path: "/v1/audio/transcriptions" }],
            caps: { audioIn: true },
            pricing: { perSecond: 0.0001 },
            multipart: true,
        },
        {
            id: "omni-moderation-latest",
            kind: "moderation",
            endpoints: [{ format: "openai", path: "/v1/moderations" }],
            caps: {},
            pricing: { perRequest: 0 },
        },
    ],

    hooks: ["beforeRequestUpstream"],

    // o4-mini：max_tokens 改名，并去掉推理模型不接受的采样参数。
    // 钩子是供应商级的，所以用 upstreamId 判断。
    beforeRequestUpstream(ctx) {
        if (ctx.model.upstreamId !== "o4-mini") return;
        const b = ctx.request.body;
        if (b.max_tokens != null) {
            b.max_completion_tokens = b.max_tokens;
            delete b.max_tokens;
        }
        delete b.temperature;
        delete b.top_p;
    },
});
