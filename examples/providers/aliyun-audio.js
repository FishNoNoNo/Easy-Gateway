/// <reference path="./easy-gateway.d.ts" />
/**
 * 阿里云百炼（DashScope）音频适配器
 * ⚠️ 同一家厂商的不同模型接口和字段都不一样，请求/响应按 upstreamId 分派：
 * - TTS：
 *   - qwen3-tts-flash：multimodal-generation 接口，input:{text,voice}，
 *     output.audio.url，usage.characters
 *   - qwen-audio-3.1-tts-flash / cosyvoice-v3-flash：SpeechSynthesizer 接口，
 *     input:{text,voice,format,sample_rate}，output.audio.url
 * - ASR：
 *   - qwen3-asr-flash：multimodal-generation 接口，content[].audio，
 *     output.choices[0].message.content，usage.seconds
 *   - qwen-audio-3.0/3.1-asr-flash：multimodal-generation 接口，
 *     content[].input_audio，output.text / output.sentence，usage.duration
 * 请求用本项目音频约定（input / voice / format / language / audio_urls），
 * 响应写进自由 result（text / audio / segments）。
 * 价格：qwen3-tts-flash 0.8 元/万字符；cosyvoice-v3-flash 1 元/万字符；ASR 0.00022 元/秒。
 * ⚠️ 模型 ID 与价格以官方文档为准。
 */

defineProvider({
    apiVersion: 1,
    id: "aliyun-audio",
    name: "Aliyun Audio",
    baseUrl: "https://dashscope.aliyuncs.com",
    auth: { type: "bearer" },
    defaultTimeoutMs: 120000,

    models: [
        {
            id: "qwen3-tts-flash",
            kind: "speech",
            endpoints: [
                {
                    path: "/api/v1/services/aigc/multimodal-generation/generation",
                },
            ],
            caps: { audioOut: true },
            pricing: { currency: "CNY", perChar: 0.00008 },
            usage: { chars: "usage.characters" },
        },
        {
            id: "qwen-audio-3.1-tts-flash",
            kind: "speech",
            endpoints: [{ path: "/api/v1/services/audio/tts/SpeechSynthesizer" }],
            caps: { audioOut: true },
            pricing: { currency: "CNY", perChar: 0.00008 },
        },
        {
            id: "cosyvoice-v3-flash",
            kind: "speech",
            endpoints: [{ path: "/api/v1/services/audio/tts/SpeechSynthesizer" }],
            caps: { audioOut: true },
            pricing: { currency: "CNY", perChar: 0.0001 },
        },
        {
            id: "qwen3-asr-flash",
            kind: "transcription",
            endpoints: [
                {
                    path: "/api/v1/services/aigc/multimodal-generation/generation",
                },
            ],
            caps: { audioIn: true },
            pricing: { currency: "CNY", perSecond: 0.00022 },
            usage: { audioDuration: "usage.seconds" },
        },
        {
            id: "qwen-audio-3.0-asr-flash",
            kind: "transcription",
            endpoints: [
                {
                    path: "/api/v1/services/aigc/multimodal-generation/generation",
                },
            ],
            caps: { audioIn: true },
            pricing: { currency: "CNY", perSecond: 0.00022 },
            usage: { audioDuration: "usage.duration" },
        },
        {
            id: "qwen-audio-3.1-asr-flash",
            kind: "transcription",
            endpoints: [
                {
                    path: "/api/v1/services/aigc/multimodal-generation/generation",
                },
            ],
            caps: { audioIn: true },
            pricing: { currency: "CNY", perSecond: 0.00022 },
            usage: { audioDuration: "usage.duration" },
        },
    ],

    hooks: ["onClientRequest", "beforeResponseClient"],

    onClientRequest(ctx) {
        if (ctx.kind === "speech") {
            return mappingSpeech(ctx);
        }
        return mappingAsr(ctx);
    },

    beforeResponseClient(ctx) {
        const r = ctx.response && ctx.response.json;
        if (!r) {
            throw new Error("no data in response");
        }
        if (ctx.kind === "speech") {
            return resultSpeech(r);
        }
        return resultAsr(r);
    },
});

function mappingSpeech(ctx) {
    const body = ctx.body;
    const input = {
        text: body.input,
        voice: body.voice || "Cherry",
    };
    if (body.format) {
        input.format = body.format;
    }
    if (body.sample_rate) {
        input.sample_rate = body.sample_rate;
    }
    return {
        body: {
            model: ctx.model.upstreamId,
            input: input,
        },
    };
}

function mappingAsr(ctx) {
    const audio = (ctx.body.audio_urls || [])[0];
    if (!audio) {
        throw new Error("missing audio_urls");
    }
    if (ctx.model.upstreamId.startsWith("qwen-audio-")) {
        return mappingQwenAudio(ctx, audio);
    }
    return mappingQwen3Asr(ctx, audio);
}

// qwen-audio-3.x-asr-flash：content 用 input_audio，parameters 放 format。
function mappingQwenAudio(ctx, audio) {
    const body = ctx.body;
    const req = {
        model: ctx.model.upstreamId,
        input: {
            messages: [
                {
                    role: "user",
                    content: [
                        { type: "input_audio", input_audio: { data: audio } },
                    ],
                },
            ],
        },
    };
    if (body.format) {
        req.parameters = { format: body.format };
    }
    return { body: req };
}

// qwen3-asr-flash：content 直接放 audio，parameters.asr_options 放 language。
function mappingQwen3Asr(ctx, audio) {
    const body = ctx.body;
    const req = {
        model: ctx.model.upstreamId,
        input: {
            messages: [{ role: "user", content: [{ audio: audio }] }],
        },
    };
    if (body.language) {
        req.parameters = { asr_options: { language: body.language } };
    }
    return { body: req };
}

function resultSpeech(r) {
    const audio = (r.output && r.output.audio) || {};
    return {
        audio: {
            url: audio.url || "",
            mime: "audio/wav",
        },
    };
}

function resultAsr(r) {
    // qwen-audio 的 output 有时会再套一层 output（不同版本字段不一致），逐层找。
    let out = r.output || {};
    if (!out.text && !out.sentence && !out.choices && out.output) {
        out = out.output;
    }
    let text = out.text || "";
    if (!text && out.choices && out.choices[0]) {
        text = textOf(out.choices[0].message.content);
    }
    const segments = [];
    if (out.sentence) {
        segments.push(segmentOf(out.sentence));
    } else if (out.sentences) {
        for (const s of out.sentences) {
            segments.push(segmentOf(s));
        }
    }
    if (segments.length === 0) {
        return { text: text };
    }
    return { text: text, segments: segments };
}

function textOf(content) {
    if (typeof content === "string") {
        return content;
    }
    if (!Array.isArray(content)) {
        return "";
    }
    return content.map((part) => part.text || "").join("");
}

function segmentOf(s) {
    return {
        start_ms: s.begin_time,
        end_ms: s.end_time,
        text: s.text || "",
    };
}
