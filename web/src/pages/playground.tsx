import * as React from 'react'
import { useQuery } from '@tanstack/react-query'
import { toast } from 'sonner'
import {
  AudioLines, Image as ImageIcon, MessageSquare, Send, Shapes, Sparkles, Square, Video,
} from 'lucide-react'
import { PageHeader } from '@/components/page-header'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import { Label } from '@/components/ui/label'
import { Badge } from '@/components/ui/badge'
import { Skeleton } from '@/components/ui/skeleton'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'
import { api } from '@/lib/endpoints'
import { ApiError } from '@/lib/api'
import { cn } from '@/lib/utils'
import { formatDuration, formatUsd } from '@/lib/format'
import type { Kind, PlaygroundModel } from '@/types/api'

// One panel per modality; panels differ only in the payload they build and how
// they show the result.
const KINDS: { kind: Kind; label: string; icon: typeof MessageSquare }[] = [
  { kind: 'chat', label: '对话', icon: MessageSquare },
  { kind: 'image', label: '图片', icon: ImageIcon },
  { kind: 'speech', label: '语音合成', icon: AudioLines },
  { kind: 'embedding', label: '向量', icon: Shapes },
  { kind: 'video', label: '视频', icon: Video },
  { kind: 'moderation', label: '审核', icon: Sparkles },
]

export function PlaygroundPage() {
  const { data: models, isLoading } = useQuery({
    queryKey: ['playground-models'],
    queryFn: api.playgroundModels,
  })

  const [kind, setKind] = React.useState<Kind>('chat')
  const available = (models ?? []).filter((m) => m.kind === kind)
  const [model, setModel] = React.useState('')

  // Keep the selected model valid when the modality changes.
  React.useEffect(() => {
    if (available.length === 0) {
      setModel('')
      return
    }
    if (!available.some((m) => m.name === model)) setModel(available[0].name)
  }, [kind, models]) // eslint-disable-line react-hooks/exhaustive-deps

  if (isLoading) return <Skeleton className="h-96" />

  return (
    <div>
      <PageHeader
        title="游乐场"
        description="直接调用网关的全部模态接口，结果不计入生产统计之外的用途"
      />

      <div className="mb-4 flex flex-wrap gap-1 rounded-lg border bg-card p-1">
        {KINDS.map(({ kind: k, label, icon: Icon }) => {
          const count = (models ?? []).filter((m) => m.kind === k).length
          const button = (
            <button
              key={k}
              onClick={() => setKind(k)}
              disabled={count === 0}
              className={cn(
                'flex items-center gap-2 rounded-md px-3 py-1.5 text-sm transition-colors',
                kind === k
                  ? 'bg-primary text-primary-foreground'
                  : 'text-muted-foreground hover:bg-muted disabled:opacity-40',
              )}
            >
              <Icon className="h-3.5 w-3.5" />
              {label}
              <span className="text-[10px] opacity-70">{count}</span>
            </button>
          )
          // A disabled switch cannot receive pointer events, so the tooltip
          // wraps it in a span that can.
          return count === 0 ? (
            <Tooltip key={k}>
              <TooltipTrigger asChild>
                <span className="inline-flex">{button}</span>
              </TooltipTrigger>
              <TooltipContent>没有该类型的模型</TooltipContent>
            </Tooltip>
          ) : (
            button
          )
        })}
      </div>

      {available.length === 0 ? (
        <Card>
          <CardContent className="py-16 text-center text-sm text-muted-foreground">
            没有可用的「{KINDS.find((k) => k.kind === kind)?.label}」模型。
            <br />
            请先在「供应商」页面加载包含该模态模型的适配器。
          </CardContent>
        </Card>
      ) : (
        <div className="space-y-4">
          <ModelPicker models={available} value={model} onChange={setModel} />
          {kind === 'chat' && <ChatPanel model={model} />}
          {kind === 'image' && <ImagePanel model={model} />}
          {kind === 'speech' && <SpeechPanel model={model} />}
          {kind === 'embedding' && <EmbeddingPanel model={model} />}
          {kind === 'video' && <VideoPanel model={model} />}
          {kind === 'moderation' && <ModerationPanel model={model} />}
        </div>
      )}
    </div>
  )
}

function ModelPicker({
  models, value, onChange,
}: {
  models: PlaygroundModel[]
  value: string
  onChange: (v: string) => void
}) {
  const selected = models.find((m) => m.name === value)
  return (
    <div className="flex flex-wrap items-center gap-3">
      <div className="w-64">
        <Select value={value} onValueChange={onChange}>
          <SelectTrigger><SelectValue placeholder="选择模型" /></SelectTrigger>
          <SelectContent>
            {models.map((m) => (
              <SelectItem key={m.name} value={m.name}>{m.name}</SelectItem>
            ))}
          </SelectContent>
        </Select>
      </div>
      {selected && (
        <div className="flex flex-wrap gap-1">
          {Object.entries(selected.caps)
            .filter(([, on]) => on)
            .map(([cap]) => (
              <Badge key={cap} variant="outline">{cap}</Badge>
            ))}
        </div>
      )}
    </div>
  )
}

// ---- chat ----

interface ChatTurn {
  role: 'user' | 'assistant'
  content: string
  ms?: number
}

function ChatPanel({ model }: { model: string }) {
  const [input, setInput] = React.useState('用一句话解释什么是 API 网关。')
  const [turns, setTurns] = React.useState<ChatTurn[]>([])
  const [busy, setBusy] = React.useState(false)
  const [stream, setStream] = React.useState(true)
  const abortRef = React.useRef<AbortController | null>(null)

  async function send() {
    const text = input.trim()
    if (!text || busy) return
    setBusy(true)
    const started = performance.now()
    setTurns((t) => [...t, { role: 'user', content: text }])
    setInput('')

    try {
      if (stream) {
        await streamChat(model, text, turns, (partial) => {
          setTurns((t) => {
            const last = t[t.length - 1]
            if (last?.role === 'assistant') {
              return [...t.slice(0, -1), { ...last, content: partial }]
            }
            return [...t, { role: 'assistant', content: partial }]
          })
        })
      } else {
        const res = (await api.playgroundProxy('/v1/chat/completions', {
          model,
          messages: [...turns, { role: 'user', content: text }].map((m) => ({
            role: m.role,
            content: m.content,
          })),
        })) as { choices?: { message?: { content?: string } }[] }
        const reply = res.choices?.[0]?.message?.content ?? '(空响应)'
        setTurns((t) => [...t, { role: 'assistant', content: reply }])
      }
      setTurns((t) => {
        const last = t[t.length - 1]
        if (last?.role === 'assistant' && last.ms === undefined) {
          return [...t.slice(0, -1), { ...last, ms: Math.round(performance.now() - started) }]
        }
        return t
      })
    } catch (err) {
      toast.error(err instanceof ApiError ? err.message : String(err))
      setTurns((t) => [...t, { role: 'assistant', content: '⚠️ ' + (err as Error).message }])
    } finally {
      setBusy(false)
    }
  }

  async function streamChat(
    model: string, text: string, history: ChatTurn[], onDelta: (full: string) => void,
  ) {
    abortRef.current?.abort()
    const ac = new AbortController()
    abortRef.current = ac
    const res = await fetch('/api/playground/stream', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', 'X-Requested-With': 'egw' },
      credentials: 'same-origin',
      body: JSON.stringify({
        path: '/v1/chat/completions',
        payload: {
          model,
          stream: true,
          messages: [...history, { role: 'user', content: text }].map((m) => ({
            role: m.role,
            content: m.content,
          })),
        },
      }),
      signal: ac.signal,
    })
    if (!res.ok || !res.body) throw new Error(`流式请求失败 (${res.status})`)

    const reader = res.body.getReader()
    const decoder = new TextDecoder()
    let buf = ''
    let full = ''
    for (;;) {
      const { done, value } = await reader.read()
      if (done) break
      buf += decoder.decode(value, { stream: true })
      const frames = buf.split('\n\n')
      buf = frames.pop() ?? ''
      for (const frame of frames) {
        const line = frame.trim()
        if (!line.startsWith('data:')) continue
        const payload = line.slice(5).trim()
        if (payload === '[DONE]') return
        try {
          const json = JSON.parse(payload)
          const delta = json.choices?.[0]?.delta?.content
          if (delta) {
            full += delta
            onDelta(full)
          }
        } catch {
          /* ignore keep-alives and partial frames */
        }
      }
    }
  }

  return (
    <Card className="flex h-[calc(100vh-320px)] min-h-[420px] flex-col">
      <CardHeader className="flex-row items-center justify-between space-y-0">
        <div>
          <CardTitle>对话</CardTitle>
          <CardDescription>支持流式输出</CardDescription>
        </div>
        <label className="flex cursor-pointer items-center gap-2 text-xs text-muted-foreground">
          <input type="checkbox" checked={stream} onChange={(e) => setStream(e.target.checked)} />
          流式
        </label>
      </CardHeader>
      <CardContent className="flex min-h-0 flex-1 flex-col">
        <div className="min-h-0 flex-1 space-y-3 overflow-y-auto pr-1">
          {turns.length === 0 && (
            <div className="py-10 text-center text-sm text-muted-foreground">发送一条消息开始</div>
          )}
          {turns.map((t, i) => (
            <div key={i} className={cn('flex', t.role === 'user' ? 'justify-end' : 'justify-start')}>
              <div
                className={cn(
                  'max-w-[75%] whitespace-pre-wrap rounded-lg px-3 py-2 text-sm',
                  t.role === 'user'
                    ? 'bg-primary text-primary-foreground'
                    : 'bg-muted text-foreground',
                )}
              >
                {t.content}
                {t.ms !== undefined && (
                  <div className="mt-1 text-[10px] opacity-60">{formatDuration(t.ms)}</div>
                )}
              </div>
            </div>
          ))}
        </div>
        <div className="mt-3 flex items-end gap-2">
          <Textarea
            value={input}
            onChange={(e) => setInput(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === 'Enter' && !e.shiftKey) {
                e.preventDefault()
                send()
              }
            }}
            placeholder="输入消息，Enter 发送 / Shift+Enter 换行"
            className="min-h-[44px] resize-none"
            rows={2}
          />
          <Button onClick={send} disabled={busy || !input.trim()}>
            {busy ? <Square className="h-4 w-4" /> : <Send className="h-4 w-4" />}
          </Button>
        </div>
      </CardContent>
    </Card>
  )
}

// ---- image ----

function ImagePanel({ model }: { model: string }) {
  const [prompt, setPrompt] = React.useState('一只在弹钢琴的猫，水彩风格')
  const [size, setSize] = React.useState('1024x1024')
  const [busy, setBusy] = React.useState(false)
  const [images, setImages] = React.useState<string[]>([])
  const [elapsed, setElapsed] = React.useState(0)

  async function generate() {
    setBusy(true)
    const t0 = performance.now()
    try {
      const res = (await api.playgroundProxy('/v1/images/generations', {
        model, prompt, n: 1, size,
      })) as { data?: { url?: string; b64_json?: string }[] }
      const urls = (res.data ?? [])
        .map((d) => d.url ?? (d.b64_json ? `data:image/png;base64,${d.b64_json}` : ''))
        .filter(Boolean)
      if (urls.length === 0) throw new Error('响应中没有图片')
      setImages(urls)
      setElapsed(Math.round(performance.now() - t0))
    } catch (err) {
      toast.error(err instanceof ApiError ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle>图片生成</CardTitle>
        <CardDescription>结果以 url 或 b64_json 返回</CardDescription>
      </CardHeader>
      <CardContent className="space-y-4">
        <div className="space-y-1.5">
          <Label>提示词</Label>
          <Textarea value={prompt} onChange={(e) => setPrompt(e.target.value)} rows={3} />
        </div>
        <div className="flex flex-wrap items-end gap-3">
          <div className="space-y-1.5">
            <Label>尺寸</Label>
            <Input value={size} onChange={(e) => setSize(e.target.value)} className="w-40" />
          </div>
          <Button onClick={generate} disabled={busy || !prompt.trim()}>
            {busy ? '生成中…' : '生成'}
          </Button>
          {elapsed > 0 && <span className="text-xs text-muted-foreground">{formatDuration(elapsed)}</span>}
        </div>
        {images.length > 0 && (
          <div className="flex flex-wrap gap-3">
            {images.map((src, i) => (
              <img
                key={i}
                src={src}
                alt={`生成结果 ${i + 1}`}
                className="max-h-80 rounded-lg border object-contain"
              />
            ))}
          </div>
        )}
      </CardContent>
    </Card>
  )
}

// ---- speech ----

function SpeechPanel({ model }: { model: string }) {
  const [text, setText] = React.useState('你好，这是一段语音合成测试。')
  const [voice, setVoice] = React.useState('alloy')
  const [busy, setBusy] = React.useState(false)
  const [audioURL, setAudioURL] = React.useState('')

  async function synth() {
    setBusy(true)
    try {
      // Speech returns binary audio, read from the raw proxy as a blob.
      const res = await fetch('/api/playground/stream', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', 'X-Requested-With': 'egw' },
        credentials: 'same-origin',
        body: JSON.stringify({
          path: '/v1/audio/speech',
          payload: { model, input: text, voice },
        }),
      })
      if (!res.ok) throw new Error(`语音合成失败 (${res.status})`)
      const blob = await res.blob()
      setAudioURL(URL.createObjectURL(blob))
    } catch (err) {
      toast.error(err instanceof ApiError ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle>语音合成</CardTitle>
        <CardDescription>返回二进制音频</CardDescription>
      </CardHeader>
      <CardContent className="space-y-4">
        <Textarea value={text} onChange={(e) => setText(e.target.value)} rows={3} />
        <div className="flex flex-wrap items-end gap-3">
          <div className="space-y-1.5">
            <Label>音色</Label>
            <Input value={voice} onChange={(e) => setVoice(e.target.value)} className="w-40" />
          </div>
          <Button onClick={synth} disabled={busy || !text.trim()}>
            {busy ? '合成中…' : '合成'}
          </Button>
        </div>
        {audioURL && <audio controls src={audioURL} className="w-full" />}
      </CardContent>
    </Card>
  )
}

// ---- embedding ----

function EmbeddingPanel({ model }: { model: string }) {
  const [text, setText] = React.useState('easy gateway 是一个 AI 网关')
  const [busy, setBusy] = React.useState(false)
  const [vec, setVec] = React.useState<number[]>([])
  const [usage, setUsage] = React.useState<number | null>(null)

  async function embed() {
    setBusy(true)
    try {
      const res = (await api.playgroundProxy('/v1/embeddings', {
        model, input: text,
      })) as { data?: { embedding?: number[] }[]; usage?: { total_tokens?: number } }
      const arr = res.data?.[0]?.embedding ?? []
      if (arr.length === 0) throw new Error('响应中没有向量')
      setVec(arr)
      setUsage(res.usage?.total_tokens ?? null)
    } catch (err) {
      toast.error(err instanceof ApiError ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  const max = Math.max(1, ...vec.map(Math.abs))

  return (
    <Card>
      <CardHeader>
        <CardTitle>向量</CardTitle>
        <CardDescription>展示前 64 维，按幅值着色</CardDescription>
      </CardHeader>
      <CardContent className="space-y-4">
        <Textarea value={text} onChange={(e) => setText(e.target.value)} rows={2} />
        <div className="flex items-center gap-3">
          <Button onClick={embed} disabled={busy || !text.trim()}>
            {busy ? '计算中…' : '计算'}
          </Button>
          {vec.length > 0 && (
            <span className="text-xs text-muted-foreground">
              维度 {vec.length}
              {usage !== null && ` · ${usage} tokens`}
            </span>
          )}
        </div>
        {vec.length > 0 && (
          <div className="grid grid-cols-16 gap-0.5" style={{ gridTemplateColumns: 'repeat(16, minmax(0,1fr))' }}>
            {vec.slice(0, 64).map((v, i) => {
              const a = Math.abs(v) / max
              return (
                <Tooltip key={i}>
                  <TooltipTrigger asChild>
                    <div
                      className="aspect-square rounded-sm"
                      style={{ background: `color-mix(in oklab, var(--chart-1) ${a * 100}%, var(--muted))` }}
                    />
                  </TooltipTrigger>
                  <TooltipContent>
                    [{i}] {v.toFixed(4)}
                  </TooltipContent>
                </Tooltip>
              )
            })}
          </div>
        )}
        {vec.length > 0 && (
          <pre className="max-h-40 overflow-auto rounded-md bg-muted p-3 text-[11px]">
            [{vec.slice(0, 8).map((v) => v.toFixed(5)).join(', ')}, …]
          </pre>
        )}
      </CardContent>
    </Card>
  )
}

// ---- video ----

interface VideoJob {
  id: string
  status: string
  progress?: number
  seconds?: number
  url?: string
  error?: { code?: string; message?: string }
}

function VideoPanel({ model }: { model: string }) {
  const [prompt, setPrompt] = React.useState('一只猫在弹钢琴，镜头缓慢推进')
  const [seconds, setSeconds] = React.useState(5)
  const [busy, setBusy] = React.useState(false)
  const [job, setJob] = React.useState<VideoJob | null>(null)
  const timer = React.useRef<ReturnType<typeof setInterval> | null>(null)

  // Stop polling on unmount.
  React.useEffect(() => {
    return () => {
      if (timer.current) clearInterval(timer.current)
    }
  }, [])

  async function poll(id: string) {
    try {
      const res = (await api.video(id)) as VideoJob
      setJob(res)
      if (['completed', 'failed', 'canceled', 'expired'].includes(res.status)) {
        if (timer.current) clearInterval(timer.current)
        timer.current = null
        setBusy(false)
      }
    } catch (err) {
      if (timer.current) clearInterval(timer.current)
      timer.current = null
      setBusy(false)
      toast.error(err instanceof ApiError ? err.message : String(err))
    }
  }

  async function create() {
    setBusy(true)
    setJob(null)
    try {
      // Video starts a task rather than returning a body, so it goes through
      // the gateway proxy directly.
      const res = (await api.playgroundProxy('/v1/videos', {
        model, prompt, seconds,
      })) as VideoJob
      setJob(res)
      // Poll until the task reaches a terminal status.
      timer.current = setInterval(() => void poll(res.id), 3000)
    } catch (err) {
      toast.error(err instanceof ApiError ? err.message : String(err))
      setBusy(false)
    }
  }

  async function cancel() {
    if (!job) return
    try {
      await api.cancelVideo(job.id)
      await poll(job.id)
    } catch (err) {
      toast.error(err instanceof ApiError ? err.message : String(err))
    }
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle>视频生成</CardTitle>
        <CardDescription>创建异步任务，网关后台轮询状态</CardDescription>
      </CardHeader>
      <CardContent className="space-y-4">
        <div className="space-y-1.5">
          <Label>提示词</Label>
          <Textarea value={prompt} onChange={(e) => setPrompt(e.target.value)} rows={3} />
        </div>
        <div className="flex flex-wrap items-end gap-3">
          <div className="space-y-1.5">
            <Label>时长（秒）</Label>
            <Input
              type="number"
              value={seconds}
              onChange={(e) => setSeconds(Number(e.target.value))}
              className="w-28"
            />
          </div>
          <Button onClick={create} disabled={busy || !prompt.trim()}>
            {busy ? '生成中…' : '创建任务'}
          </Button>
          {job && !['completed', 'failed', 'canceled', 'expired'].includes(job.status) && (
            <Button variant="outline" onClick={cancel}>取消任务</Button>
          )}
        </div>

        {job && (
          <div className="space-y-2 rounded-md border p-3 text-sm">
            <div className="flex items-center justify-between">
              <span className="font-mono text-xs">{job.id}</span>
              <Badge variant={
                job.status === 'completed' ? 'success'
                  : job.status === 'failed' || job.status === 'expired' ? 'danger'
                  : 'warning'
              }>
                {job.status}
              </Badge>
            </div>
            {typeof job.progress === 'number' && job.status !== 'completed' && (
              <div className="h-1.5 overflow-hidden rounded-full bg-muted">
                <div className="h-full bg-primary" style={{ width: `${job.progress}%` }} />
              </div>
            )}
            {job.error && (
              <div className="text-xs text-red-600 dark:text-red-400">
                {job.error.code}: {job.error.message}
              </div>
            )}
            {job.url && (
              <video src={job.url} controls className="max-h-80 w-full rounded-md" />
            )}
          </div>
        )}
      </CardContent>
    </Card>
  )
}

// ---- moderation ----

function ModerationPanel({ model }: { model: string }) {
  const [text, setText] = React.useState('这是一段用于审核测试的文本。')
  const [busy, setBusy] = React.useState(false)
  const [result, setResult] = React.useState<Record<string, unknown> | null>(null)

  async function run() {
    setBusy(true)
    try {
      const res = (await api.playgroundProxy('/v1/moderations', {
        model, input: text,
      })) as Record<string, unknown>
      setResult(res)
    } catch (err) {
      toast.error(err instanceof ApiError ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle>内容审核</CardTitle>
        <CardDescription>返回各分类的得分</CardDescription>
      </CardHeader>
      <CardContent className="space-y-4">
        <Textarea value={text} onChange={(e) => setText(e.target.value)} rows={3} />
        <Button onClick={run} disabled={busy || !text.trim()}>{busy ? '检测中…' : '检测'}</Button>
        {result && (
          <pre className="max-h-72 overflow-auto rounded-md bg-muted p-3 text-[11px]">
            {JSON.stringify(result, null, 2)}
          </pre>
        )}
      </CardContent>
    </Card>
  )
}

