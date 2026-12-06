/// <reference path="./easy-gateway.d.ts" />
/**
 * DeepSeek 适配器（零 JS，多端点）
 * 同一个模型同时提供 OpenAI 与 Anthropic 兼容接口：写成一条 ModelSpec + 两个 endpoint，
 * 按数组顺序故障转移。运行时就是 baseUrl + path 原样拼接。
 * ⚠️ 路径与模型名以官方文档为准。
 */

defineProvider({
  apiVersion: 1,
  id: 'deepseek',
  name: 'DeepSeek',
  baseUrl: 'https://api.deepseek.com',
  auth: { type: 'bearer' },
  defaultTimeoutMs: 300000,

  models: [
    {
      id: 'deepseek-chat',
      kind: 'chat',
      endpoints: [
        { format: 'openai', path: '/chat/completions' },
        {
          format: 'anthropic',
          path: '/anthropic/v1/messages',
          headers: { 'anthropic-version': '2023-06-01' },
          request: { defaults: { max_tokens: 8192 } },
        },
      ],
      caps: { stream: true, tools: true, json: true },
      limits: { context: 128000, maxOutput: 8192 },
      pricing: {
        currency: 'CNY',
        inputPerMTok: 2,
        outputPerMTok: 8,
        cachedInputPerMTok: 0.5,
        cacheWritePerMTok: 2.5,
      },
      streamUsage: true,
    },
    {
      id: 'deepseek-reasoner',
      kind: 'chat',
      endpoints: [{ format: 'openai', path: '/chat/completions' }],
      caps: { stream: true, reasoning: true, json: true },
      limits: { context: 128000, maxOutput: 64000 },
      pricing: {
        currency: 'CNY',
        inputPerMTok: 4,
        outputPerMTok: 16,
        cachedInputPerMTok: 1,
      },
      streamUsage: true,
    },
  ],
})
