/// <reference path="./easy-gateway.d.ts" />
/**
 * Gemini 适配器（零 JS）
 * format: 'gemini' 由 Go 原生完成 generateContent ⇄ canonical 转换。
 * 路径里的 {model} 会在发送时替换成模型的 upstreamId，一个路径服务所有模型。
 * ⚠️ 模型 ID 与价格以官方文档为准。
 */

defineProvider({
    apiVersion: 1,
    id: "gemini",
    name: "Google Gemini",
    baseUrl: "https://generativelanguage.googleapis.com",

    // Google SDK 用 x-goog-api-key；REST 也接受 ?key=，这里统一走头。
    auth: { type: "header", header: "x-goog-api-key" },

    defaultTimeoutMs: 600000,

    models: [
        {
            id: "gemini-2.5-pro",
            kind: "chat",
            endpoints: [
                {
                    format: "gemini",
                    path: "/v1beta/models/{model}:generateContent",
                },
            ],
            caps: {
                stream: true,
                tools: true,
                vision: true,
                reasoning: true,
                files: true,
            },
            limits: { context: 1048576, maxOutput: 65536 },
            pricing: {
                inputPerMTok: 1.25,
                outputPerMTok: 10,
                cachedInputPerMTok: 0.31,
            },
        },
        {
            id: "gemini-2.5-flash",
            kind: "chat",
            endpoints: [
                {
                    format: "gemini",
                    path: "/v1beta/models/{model}:generateContent",
                },
            ],
            caps: {
                stream: true,
                tools: true,
                vision: true,
                reasoning: true,
                files: true,
            },
            limits: { context: 1048576, maxOutput: 65536 },
            pricing: {
                inputPerMTok: 0.3,
                outputPerMTok: 2.5,
                cachedInputPerMTok: 0.075,
            },
        },
        {
            id: "gemini-2.5-flash-lite",
            kind: "chat",
            endpoints: [
                {
                    format: "gemini",
                    path: "/v1beta/models/{model}:generateContent",
                },
            ],
            caps: { stream: true, tools: true, vision: true, reasoning: true },
            limits: { context: 1048576, maxOutput: 65536 },
            pricing: {
                inputPerMTok: 0.1,
                outputPerMTok: 0.4,
                cachedInputPerMTok: 0.025,
            },
        },
    ],
});
