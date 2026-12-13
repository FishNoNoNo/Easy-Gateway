/// <reference path="./easy-gateway.d.ts" />
/**
 * Anthropic 适配器（零 JS）
 * format: 'anthropic' 由 Go 原生完成 Messages ⇄ canonical 转换。
 * ⚠️ 模型 ID 与价格以官方文档为准。
 */

defineProvider({
    apiVersion: 1,
    id: "anthropic",
    name: "Anthropic",
    baseUrl: "https://api.anthropic.com",

    auth: { type: "header", header: "x-api-key" },
    headers: { "anthropic-version": "2023-06-01" },

    // 请求侧白名单只放 beta 头；响应侧放开业务头。
    headerRules: {
        request: { allow: ["anthropic-beta", "x-stainless-*"] },
        response: { deny: ["x-internal-*"] },
    },

    defaultTimeoutMs: 600000,

    models: [
        {
            id: "claude-sonnet-4-5",
            kind: "chat",
            endpoints: [{ format: "anthropic", path: "/v1/messages" }],
            caps: {
                stream: true,
                tools: true,
                vision: true,
                reasoning: true,
                files: true,
            },
            limits: { context: 200000, maxOutput: 64000 },
            pricing: {
                inputPerMTok: 3,
                outputPerMTok: 15,
                cachedInputPerMTok: 0.3,
                cacheWritePerMTok: 3.75,
            },
        },
        {
            id: "claude-opus-4-1",
            kind: "chat",
            endpoints: [{ format: "anthropic", path: "/v1/messages" }],
            caps: { stream: true, tools: true, vision: true, reasoning: true },
            limits: { context: 200000, maxOutput: 32000 },
            pricing: {
                inputPerMTok: 15,
                outputPerMTok: 75,
                cachedInputPerMTok: 1.5,
                cacheWritePerMTok: 18.75,
            },
        },
        {
            id: "claude-haiku-4-5",
            kind: "chat",
            endpoints: [{ format: "anthropic", path: "/v1/messages" }],
            caps: { stream: true, tools: true, vision: true },
            limits: { context: 200000, maxOutput: 32000 },
            pricing: {
                inputPerMTok: 1,
                outputPerMTok: 5,
                cachedInputPerMTok: 0.1,
                cacheWritePerMTok: 1.25,
            },
        },
    ],
});
