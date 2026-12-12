import type { ComponentType } from 'react'

// Provider brand marks, served from @lobehub/icons-static-svg. The package
// ships raw .svg files only (no React components), so the landing page loads
// them as static assets through Vite's `?url` import and paints them into an
// <img>. Light and dark themes each get the variant that reads correctly on
// the background.
import openaiColor from '@lobehub/icons-static-svg/icons/openai.svg?url'
import anthropicColor from '@lobehub/icons-static-svg/icons/anthropic.svg?url'
import geminiColor from '@lobehub/icons-static-svg/icons/gemini-color.svg?url'
import deepseekColor from '@lobehub/icons-static-svg/icons/deepseek-color.svg?url'
import qwenColor from '@lobehub/icons-static-svg/icons/qwen-color.svg?url'
import mistralColor from '@lobehub/icons-static-svg/icons/mistral-color.svg?url'
import metaColor from '@lobehub/icons-static-svg/icons/meta-color.svg?url'
import groqColor from '@lobehub/icons-static-svg/icons/groq.svg?url'
import cohereColor from '@lobehub/icons-static-svg/icons/cohere-color.svg?url'
import perplexityColor from '@lobehub/icons-static-svg/icons/perplexity-color.svg?url'
import xaiColor from '@lobehub/icons-static-svg/icons/xai.svg?url'
import moonshotColor from '@lobehub/icons-static-svg/icons/moonshot.svg?url'
import zhipuColor from '@lobehub/icons-static-svg/icons/zhipu-color.svg?url'
import minimaxColor from '@lobehub/icons-static-svg/icons/minimax-color.svg?url'
import baiduColor from '@lobehub/icons-static-svg/icons/baidu-color.svg?url'
import bytedanceColor from '@lobehub/icons-static-svg/icons/bytedance-color.svg?url'
import alibabaColor from '@lobehub/icons-static-svg/icons/alibaba-color.svg?url'
import huaweiColor from '@lobehub/icons-static-svg/icons/huawei-color.svg?url'
import ollamaColor from '@lobehub/icons-static-svg/icons/ollama.svg?url'
import vllmColor from '@lobehub/icons-static-svg/icons/vllm-color.svg?url'
import awsColor from '@lobehub/icons-static-svg/icons/aws-color.svg?url'
import azureColor from '@lobehub/icons-static-svg/icons/azure-color.svg?url'
import nvidiaColor from '@lobehub/icons-static-svg/icons/nvidia-color.svg?url'
import openrouterColor from '@lobehub/icons-static-svg/icons/openrouter-color.svg?url'
import cerebrasColor from '@lobehub/icons-static-svg/icons/cerebras-color.svg?url'
import siliconcloudColor from '@lobehub/icons-static-svg/icons/siliconcloud-color.svg?url'
import huggingfaceColor from '@lobehub/icons-static-svg/icons/huggingface-color.svg?url'

// Client logos for the "works with" strip.
import cherryColor from '@lobehub/icons-static-svg/icons/cherrystudio-color.svg?url'
import clineColor from '@lobehub/icons-static-svg/icons/cline.svg?url'
import openwebuiColor from '@lobehub/icons-static-svg/icons/openwebui.svg?url'
import n8nColor from '@lobehub/icons-static-svg/icons/n8n-color.svg?url'
import difyColor from '@lobehub/icons-static-svg/icons/dify-color.svg?url'
import langchainColor from '@lobehub/icons-static-svg/icons/langchain-color.svg?url'
import comfyuiColor from '@lobehub/icons-static-svg/icons/comfyui-color.svg?url'
import newapiColor from '@lobehub/icons-static-svg/icons/newapi-color.svg?url'
import lmstudioColor from '@lobehub/icons-static-svg/icons/lmstudio.svg?url'

export interface BrandLogo {
  /** Display name, shown as the img alt and the marquee title. */
  name: string
  src: string
  /**
   * mono marks a single-colour mark drawn with currentColor. Loaded through
   * <img> currentColor resolves to black, so these get inverted in dark mode.
   */
  mono?: true
}

// PROVIDER_LOGOS are upstream model vendors. They fill the first, slower row
// of the marquee.
export const PROVIDER_LOGOS: BrandLogo[] = [
  { name: 'OpenAI', src: openaiColor, mono: true },
  { name: 'Anthropic', src: anthropicColor, mono: true },
  { name: 'Google Gemini', src: geminiColor },
  { name: 'DeepSeek', src: deepseekColor },
  { name: 'Qwen', src: qwenColor },
  { name: 'Mistral', src: mistralColor },
  { name: 'Meta', src: metaColor },
  { name: 'Groq', src: groqColor, mono: true },
  { name: 'Cohere', src: cohereColor },
  { name: 'Perplexity', src: perplexityColor },
  { name: 'xAI', src: xaiColor, mono: true },
  { name: 'Moonshot', src: moonshotColor, mono: true },
  { name: 'Zhipu', src: zhipuColor },
  { name: 'MiniMax', src: minimaxColor },
  { name: 'Baidu', src: baiduColor },
  { name: 'ByteDance', src: bytedanceColor },
  { name: 'Alibaba', src: alibabaColor },
  { name: 'Huawei', src: huaweiColor },
  { name: 'Ollama', src: ollamaColor, mono: true },
  { name: 'vLLM', src: vllmColor },
  { name: 'AWS Bedrock', src: awsColor },
  { name: 'Azure', src: azureColor },
  { name: 'NVIDIA', src: nvidiaColor },
  { name: 'OpenRouter', src: openrouterColor },
  { name: 'Cerebras', src: cerebrasColor },
  { name: 'SiliconCloud', src: siliconcloudColor },
  { name: 'Hugging Face', src: huggingfaceColor },
]

// CLIENT_LOGOS are applications that speak the gateway's protocol. They fill
// the second, faster row.
export const CLIENT_LOGOS: BrandLogo[] = [
  { name: 'Cherry Studio', src: cherryColor },
  { name: 'Cline', src: clineColor, mono: true },
  { name: 'Open WebUI', src: openwebuiColor, mono: true },
  { name: 'n8n', src: n8nColor },
  { name: 'Dify', src: difyColor },
  { name: 'LangChain', src: langchainColor },
  { name: 'ComfyUI', src: comfyuiColor },
  { name: 'New API', src: newapiColor },
  { name: 'LM Studio', src: lmstudioColor, mono: true },
]

/** BrandIcon is the component shape the endpoint list uses. */
export type BrandIcon = ComponentType<{ className?: string }>
