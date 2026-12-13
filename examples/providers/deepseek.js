/// <reference path="./easy-gateway.d.ts" />
/**
 * DeepSeek 适配器
 * 同一个模型同时提供 OpenAI 与 Anthropic 兼容接口：写成一条 ModelSpec + 两个 endpoint，
 * 按数组顺序故障转移。运行时就是 baseUrl + path 原样拼接。
 * ⚠️ 路径与模型名以官方文档为准。
 */

defineProvider({
    apiVersion: 1,
    id: "deepseek",
    name: "DeepSeek",
    baseUrl: "https://api.deepseek.com",
    auth: { type: "bearer" },
    defaultTimeoutMs: 300000,

    models: [
        {
            id: "deepseek-flash",
            kind: "chat",
            endpoints: [
                { format: "openai", path: "/chat/completions" },
                {
                    format: "anthropic",
                    path: "/anthropic/v1/messages",
                },
                { format: "responses", path: "/responses" },
            ],
            caps: {
                stream: true,
                tools: true,
                json: true,
                vision: true,
                reasoning: true,
            },
            pricing: {
                currency: "CNY",
                inputPerMTok: 1,
                outputPerMTok: 4,
                cachedInputPerMTok: 0.02,
            },
            streamUsage: true,
        },
    ],

    hooks: ["onClientRequest"],

    onClientRequest(ctx) {
        const now = new Date();
        if (
            now.getDay() >= 1 &&
            now.getDay() <= 5 &&
            ((now.getHours() >= 9 && now.getHours() <= 12) ||
                (now.getHours() > 14 && now.getHours() <= 18))
        ) {
            ctx.pricing.inputPerMTok = 2 * ctx.pricing.inputPerMTok;
            ctx.pricing.outputPerMTok = 2 * ctx.pricing.outputPerMTok;
            ctx.pricing.cachedInputPerMTok = 2 * ctx.pricing.cachedInputPerMTok;
        }
    },
});
