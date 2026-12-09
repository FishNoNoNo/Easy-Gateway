import * as React from 'react'
import { useQuery } from '@tanstack/react-query'
import { toast } from 'sonner'
import {
  AudioLines, Image as ImageIcon, MessageSquare, Plus, Send, Shapes, Sparkles, Square, Video, X,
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
import { ApiError, errorMessage } from '@/lib/api'
import { cn } from '@/lib/utils'
import { formatDuration } from '@/lib/format'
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
  const [exchange, setExchange] = React.useState<Exchange | null>(null)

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
              onClick={() => {
                setKind(k)
                setExchange(null)
              }}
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
          {kind === 'chat' && <ChatPanel model={model} onExchange={setExchange} />}
          {kind === 'image' && <ImagePanel model={model} onExchange={setExchange} />}
          {kind === 'speech' && <SpeechPanel model={model} onExchange={setExchange} />}
          {kind === 'embedding' && <EmbeddingPanel model={model} onExchange={setExchange} />}
          {kind === 'video' && <VideoPanel model={model} onExchange={setExchange} />}
          {kind === 'moderation' && <ModerationPanel model={model} onExchange={setExchange} />}
          <ExchangeView exchange={exchange} />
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

// ---- exchange preview ----

/** One request/response pair for the JSON preview. */
interface Exchange {
  path: string
  request: unknown
  /** undefined while the response has not arrived; null renders as "waiting". */
  response?: unknown
  /** Extra line for responses that are not JSON (e.g. binary audio). */
  note?: string
  error?: string
}

function formatJSON(v: unknown): string {
  if (v === undefined) return '（等待响应）'
  if (typeof v === 'string') return v
  try {
    return JSON.stringify(v, null, 2)
  } catch {
    return String(v)
  }
}

function ExchangeView({ exchange }: { exchange: Exchange | null }) {
  return (
    <Card>
      <CardHeader className="flex-row items-center justify-between space-y-0">
        <div>
          <CardTitle>JSON 预览</CardTitle>
          <CardDescription>展示本次请求体与响应原文</CardDescription>
        </div>
        {exchange && (
          <Badge variant={exchange.error ? 'danger' : exchange.response === undefined ? 'warning' : 'success'}>
            {exchange.error ? '出错' : exchange.response === undefined ? '请求中' : 'OK'}
          </Badge>
        )}
      </CardHeader>
      <CardContent>
        {!exchange ? (
          <p className="py-6 text-center text-sm text-muted-foreground">发送一次请求后，这里会显示请求和响应的 JSON</p>
        ) : (
          <div className="grid gap-3 lg:grid-cols-2">
            <div className="min-w-0">
              <div className="mb-1 font-mono text-[11px] text-muted-foreground">POST {exchange.path}</div>
              <pre className="max-h-72 overflow-auto rounded-md bg-muted p-3 text-[11px] leading-relaxed">
                {formatJSON(exchange.request)}
              </pre>
            </div>
            <div className="min-w-0">
              <div className="mb-1 font-mono text-[11px] text-muted-foreground">
                响应{exchange.note ? ` · ${exchange.note}` : ''}
              </div>
              <pre
                className={cn(
                  'max-h-72 overflow-auto rounded-md bg-muted p-3 text-[11px] leading-relaxed',
                  exchange.error && 'text-red-600 dark:text-red-400',
                )}
              >
                {exchange.error ? exchange.error : formatJSON(exchange.response)}
              </pre>
            </div>
          </div>
        )}
      </CardContent>
    </Card>
  )
}

// ---- extra fields ----

type FieldType = 'string' | 'number' | 'boolean' | 'json'

interface ExtraField {
  id: number
  key: string
  type: FieldType
  value: string
}

const FIELD_TYPES: { value: FieldType; label: string }[] = [
  { value: 'string', label: '字符串' },
  { value: 'number', label: '数字' },
  { value: 'boolean', label: '布尔' },
  { value: 'json', label: 'JSON' },
]

// Keys the panel supplies; an extra field may not shadow them.
const RESERVED: Partial<Record<Kind, string[]>> = {
  chat: ['model', 'messages', 'stream'],
  image: ['model', 'prompt'],
  speech: ['model', 'input'],
  embedding: ['model', 'input'],
  video: ['model', 'prompt'],
  moderation: ['model', 'input'],
}

/** collect turns the extra rows into payload entries. */
function collect(fields: ExtraField[], reserved: string[]): {
  out: Record<string, unknown>
  errors: string[]
} {
  const out: Record<string, unknown> = {}
  const errors: string[] = []
  for (const f of fields) {
    const key = f.key.trim()
    if (!key) continue
    if (reserved.includes(key)) {
      errors.push(`「${key}」由表单必填项提供，无需重复添加`)
      continue
    }
    switch (f.type) {
      case 'number': {
        const n = Number(f.value)
        if (f.value.trim() === '' || Number.isNaN(n)) {
          errors.push(`「${key}」需要一个数字`)
        } else {
          out[key] = n
        }
        break
      }
      case 'boolean':
        out[key] = f.value === 'true'
        break
      case 'json':
        try {
          out[key] = JSON.parse(f.value)
        } catch {
          errors.push(`「${key}」不是合法 JSON`)
        }
        break
      default:
        out[key] = f.value
    }
  }
  return { out, errors }
}

function ExtraFields({
  fields, onChange, hint,
}: {
  fields: ExtraField[]
  onChange: React.Dispatch<React.SetStateAction<ExtraField[]>>
  hint?: string
}) {
  const nextID = React.useRef(0)

  function add() {
    onChange((f) => [...f, { id: nextID.current++, key: '', type: 'string', value: '' }])
  }

  function patch(id: number, p: Partial<ExtraField>) {
    onChange((f) => f.map((x) => (x.id === id ? { ...x, ...p } : x)))
  }

  function remove(id: number) {
    onChange((f) => f.filter((x) => x.id !== id))
  }

  return (
    <div className="space-y-2">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <Label className="text-muted-foreground">附加字段</Label>
        <Button type="button" variant="outline" size="sm" onClick={add}>
          <Plus className="h-3.5 w-3.5" />
          添加字段
        </Button>
      </div>
      {fields.length === 0 ? (
        <p className="text-xs text-muted-foreground">
          表单只包含必填项。{hint ?? '其余参数通过「添加字段」加入请求体，例如 temperature、size、negative_prompt。'}
        </p>
      ) : (
        <div className="space-y-2">
          {fields.map((f) => (
            <div key={f.id} className="flex flex-wrap items-center gap-2">
              <Input
                value={f.key}
                onChange={(e) => patch(f.id, { key: e.target.value })}
                placeholder="字段名"
                className="w-36 font-mono text-xs"
              />
              <Select
                value={f.type}
                onValueChange={(v) =>
                  patch(f.id, {
                    type: v as FieldType,
                    // A boolean row defaults to true.
                    ...(v === 'boolean' && !f.value ? { value: 'true' } : {}),
                  })
                }
              >
                <SelectTrigger size="sm" className="w-24"><SelectValue /></SelectTrigger>
                <SelectContent>
                  {FIELD_TYPES.map((t) => (
                    <SelectItem key={t.value} value={t.value}>{t.label}</SelectItem>
                  ))}
                </SelectContent>
              </Select>
              {f.type === 'boolean' ? (
                <Select value={f.value || 'true'} onValueChange={(v) => patch(f.id, { value: v })}>
                  <SelectTrigger size="sm" className="w-24"><SelectValue /></SelectTrigger>
                  <SelectContent>
                    <SelectItem value="true">true</SelectItem>
                    <SelectItem value="false">false</SelectItem>
                  </SelectContent>
                </Select>
              ) : f.type === 'json' ? (
                <Input
                  value={f.value}
                  onChange={(e) => patch(f.id, { value: e.target.value })}
                  placeholder='例如 {"a":1} 或 [1,2]'
                  className="w-56 font-mono text-xs"
                />
              ) : (
                <Input
                  value={f.value}
                  onChange={(e) => patch(f.id, { value: e.target.value })}
                  placeholder={f.type === 'number' ? '数字' : '值'}
                  inputMode={f.type === 'number' ? 'decimal' : undefined}
                  className="w-56 text-xs"
                />
              )}
              <Button
                type="button"
                variant="ghost"
                size="icon-sm"
                onClick={() => remove(f.id)}
                aria-label={`删除字段 ${f.key || ''}`}
              >
                <X className="h-3.5 w-3.5" />
              </Button>
            </div>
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

function ChatPanel({ model, onExchange }: { model: string; onExchange: (e: Exchange) => void }) {
  const [input, setInput] = React.useState('')
  const [turns, setTurns] = React.useState<ChatTurn[]>([])
  const [busy, setBusy] = React.useState(false)
  const [stream, setStream] = React.useState(true)
  const [fields, setFields] = React.useState<ExtraField[]>([])
  const [fieldErrors, setFieldErrors] = React.useState<string[]>([])
  const abortRef = React.useRef<AbortController | null>(null)

  async function send() {
    const text = input.trim()
    if (!text || busy) return
    const { out: extra, errors } = collect(fields, RESERVED.chat ?? [])
    if (errors.length > 0) {
      setFieldErrors(errors)
      return
    }
    setFieldErrors([])
    setBusy(true)
    const started = performance.now()
    const history = [...turns, { role: 'user', content: text }].map((m) => ({
      role: m.role,
      content: m.content,
    }))
    const payload = {
      model,
      ...(stream ? { stream: true } : {}),
      messages: history,
      ...extra,
    }
    setTurns((t) => [...t, { role: 'user', content: text }])
    setInput('')
    onExchange({ path: '/v1/chat/completions', request: payload, response: undefined })

    try {
      if (stream) {
        const full = await streamChat(payload, (partial) => {
          setTurns((t) => {
            const last = t[t.length - 1]
            if (last?.role === 'assistant') {
              return [...t.slice(0, -1), { ...last, content: partial }]
            }
            return [...t, { role: 'assistant', content: partial }]
          })
        })
        onExchange({
          path: '/v1/chat/completions',
          request: payload,
          response: { stream: true, content: full },
          note: 'SSE 流式，已合并为完整文本',
        })
      } else {
        const res = (await api.playgroundProxy('/v1/chat/completions', payload)) as {
          choices?: { message?: { content?: string } }[]
        }
        const reply = res.choices?.[0]?.message?.content ?? '(空响应)'
        setTurns((t) => [...t, { role: 'assistant', content: reply }])
        onExchange({ path: '/v1/chat/completions', request: payload, response: res })
      }
      setTurns((t) => {
        const last = t[t.length - 1]
        if (last?.role === 'assistant' && last.ms === undefined) {
          return [...t.slice(0, -1), { ...last, ms: Math.round(performance.now() - started) }]
        }
        return t
      })
    } catch (err) {
      const message = err instanceof ApiError ? err.message : String(err)
      toast.error(message)
      setTurns((t) => [...t, { role: 'assistant', content: '⚠️ ' + message }])
      onExchange({ path: '/v1/chat/completions', request: payload, error: message })
    } finally {
      setBusy(false)
    }
  }

  async function streamChat(
    payload: unknown, onDelta: (full: string) => void,
  ): Promise<string> {
    abortRef.current?.abort()
    const ac = new AbortController()
    abortRef.current = ac
    const res = await fetch('/api/playground/stream', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', 'X-Requested-With': 'egw' },
      credentials: 'same-origin',
      body: JSON.stringify({ path: '/v1/chat/completions', payload }),
      signal: ac.signal,
    })
    if (!res.ok) {
      const raw = await res.text()
      let parsed: unknown = null
      try {
        parsed = JSON.parse(raw)
      } catch {
        /* not JSON: fall through to the raw text */
      }
      throw new Error(errorMessage(parsed, raw.trim() || `流式请求失败 (${res.status})`))
    }
    if (!res.body) throw new Error(`流式请求失败 (${res.status})`)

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
        const data = line.slice(5).trim()
        if (data === '[DONE]') return full
        try {
          const json = JSON.parse(data)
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
    return full
  }

  return (
    <Card className="flex flex-col">
      <CardHeader className="flex-row items-center justify-between space-y-0">
        <div>
          <CardTitle>对话</CardTitle>
          <CardDescription>必填：消息内容</CardDescription>
        </div>
        <label className="flex cursor-pointer items-center gap-2 text-xs text-muted-foreground">
          <input type="checkbox" checked={stream} onChange={(e) => setStream(e.target.checked)} />
          流式
        </label>
      </CardHeader>
      <CardContent className="flex flex-col">
        <div className="max-h-[45vh] min-h-[220px] space-y-3 overflow-y-auto pr-1">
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
        <div className="mt-4 space-y-2">
          <ExtraFields
            fields={fields}
            onChange={setFields}
            hint="其余参数通过「添加字段」加入请求体，例如 temperature、max_tokens、top_p。"
          />
          {fieldErrors.length > 0 && (
            <p className="text-xs text-red-600 dark:text-red-400">{fieldErrors.join('；')}</p>
          )}
        </div>
      </CardContent>
    </Card>
  )
}

// ---- image ----

/** A task object, whether it came back from create or from a poll. */
interface TaskJob {
  id: string
  status: string
  progress?: number
  duration?: number
  /** Every artifact the task produced; the gateway resolves the final links. */
  result?: string[]
  error?: { code?: string; message?: string }
}

const TERMINAL = ['completed', 'failed', 'canceled', 'expired']


function ImagePanel({ model, onExchange }: { model: string; onExchange: (e: Exchange) => void }) {
  const [prompt, setPrompt] = React.useState('')
  const [fields, setFields] = React.useState<ExtraField[]>([])
  const [fieldErrors, setFieldErrors] = React.useState<string[]>([])
  const [busy, setBusy] = React.useState(false)
  const [job, setJob] = React.useState<TaskJob | null>(null)
  const [images, setImages] = React.useState<string[]>([])
  const [elapsed, setElapsed] = React.useState(0)
  const timer = React.useRef<ReturnType<typeof setInterval> | null>(null)
  // When the current request started, for the elapsed label.
  const startedAt = React.useRef(0)
  // The create payload, shown in the preview while polling.
  const created = React.useRef<unknown>(null)

  const stop = React.useCallback(() => {
    if (timer.current) clearInterval(timer.current)
    timer.current = null
  }, [])

  // Stop polling on unmount.
  React.useEffect(() => stop, [stop])

  // Tick the elapsed label once a second while a generate is in flight; the
  // polling timer only fires every 3s, which is too coarse for a clock.
  React.useEffect(() => {
    if (!busy) return
    const t = setInterval(() => {
      setElapsed(Math.round(performance.now() - startedAt.current))
    }, 1000)
    return () => clearInterval(t)
  }, [busy])

  async function poll(id: string) {
    try {
      const res = (await api.imageTask(id)) as TaskJob
      setJob(res)
      if (res.result && res.result.length > 0) setImages(res.result)
      onExchange({
        path: `/v1/images/generations/${id}`,
        request: created.current,
        response: res,
        note: 'GET 轮询任务状态',
      })
      if (TERMINAL.includes(res.status)) {
        stop()
        setElapsed(Math.round(performance.now() - startedAt.current))
        setBusy(false)
      }
    } catch (err) {
      stop()
      setBusy(false)
      const message = err instanceof ApiError ? err.message : String(err)
      toast.error(message)
      onExchange({ path: `/v1/images/generations/${id}`, request: created.current, error: message })
    }
  }

  async function generate() {
    const { out: extra, errors } = collect(fields, RESERVED.image ?? [])
    if (errors.length > 0) {
      setFieldErrors(errors)
      return
    }
    setFieldErrors([])
    stop()
    setBusy(true)
    setImages([])
    setJob(null)
    setElapsed(0)
    startedAt.current = performance.now()
    const payload = { model, prompt, ...extra }
    created.current = payload
    onExchange({ path: '/v1/images/generations', request: payload, response: undefined })
    try {
      const res = (await api.playgroundProxy('/v1/images/generations', payload)) as TaskJob
      // The gateway always answers with a task: an async upstream returns an
      // id to poll, a synchronous one comes back already completed.
      setJob(res)
      onExchange({ path: '/v1/images/generations', request: payload, response: res, note: '创建任务' })
      if (TERMINAL.includes(res.status)) {
        // Nothing to poll: this call was the whole generation.
        if (res.result && res.result.length > 0) setImages(res.result)
        setElapsed(Math.round(performance.now() - startedAt.current))
        setBusy(false)
        return
      }
      if (!res.id) throw new Error('任务响应缺少 id')
      // Poll on an interval until the task reaches a terminal status. The
      // interval is not stopped here: it owns the rest of the request.
      timer.current = setInterval(() => void poll(res.id), 3000)
    } catch (err) {
      stop()
      setBusy(false)
      const message = err instanceof ApiError ? err.message : String(err)
      toast.error(message)
      onExchange({
        path: '/v1/images/generations',
        request: payload,
        error: message,
      })
    }
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle>图片生成</CardTitle>
        <CardDescription>必填：提示词。异步模型返回任务，完成后结果在 result 里</CardDescription>
      </CardHeader>
      <CardContent className="space-y-4">
        <div className="space-y-1.5">
          <Label>提示词</Label>
          <Textarea
            value={prompt}
            onChange={(e) => setPrompt(e.target.value)}
            rows={3}
            placeholder="描述你想生成的图片"
          />
        </div>
        <ExtraFields
          fields={fields}
          onChange={setFields}
          hint="其余参数通过「添加字段」加入请求体，例如 size、n、negative_prompt、quality。"
        />
        {fieldErrors.length > 0 && (
          <p className="text-xs text-red-600 dark:text-red-400">{fieldErrors.join('；')}</p>
        )}
        <div className="flex items-center gap-3">
          <Button onClick={generate} disabled={busy || !prompt.trim()}>
            {busy ? '生成中…' : '生成'}
          </Button>
          {elapsed > 0 && <span className="text-xs text-muted-foreground">{formatDuration(elapsed)}</span>}
        </div>
        {job && job.status !== 'completed' && (
          <div className="space-y-2 rounded-md border p-3 text-sm">
            <div className="flex items-center justify-between">
              <span className="font-mono text-xs">{job.id}</span>
              <Badge variant={
                job.status === 'failed' || job.status === 'expired' ? 'danger' : 'warning'
              }>
                {job.status}
              </Badge>
            </div>
            {typeof job.progress === 'number' && (
              <div className="h-1.5 overflow-hidden rounded-full bg-muted">
                <div className="h-full bg-primary" style={{ width: `${job.progress}%` }} />
              </div>
            )}
            {job.error && (
              <div className="text-xs text-red-600 dark:text-red-400">
                {job.error.code}: {job.error.message}
              </div>
            )}
          </div>
        )}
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

function SpeechPanel({ model, onExchange }: { model: string; onExchange: (e: Exchange) => void }) {
  const [text, setText] = React.useState('')
  const [fields, setFields] = React.useState<ExtraField[]>([])
  const [fieldErrors, setFieldErrors] = React.useState<string[]>([])
  const [busy, setBusy] = React.useState(false)
  const [audioURL, setAudioURL] = React.useState('')

  async function synth() {
    const { out: extra, errors } = collect(fields, RESERVED.speech ?? [])
    if (errors.length > 0) {
      setFieldErrors(errors)
      return
    }
    setFieldErrors([])
    setBusy(true)
    const payload = { model, input: text, ...extra }
    onExchange({ path: '/v1/audio/speech', request: payload, response: undefined })
    try {
      // Speech returns binary audio, read from the raw proxy as a blob.
      const res = await fetch('/api/playground/stream', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', 'X-Requested-With': 'egw' },
        credentials: 'same-origin',
        body: JSON.stringify({ path: '/v1/audio/speech', payload }),
      })
      if (!res.ok) {
        const raw = await res.text()
        let parsed: unknown = null
        try {
          parsed = JSON.parse(raw)
        } catch {
          /* not JSON: fall through to the raw text */
        }
        throw new Error(errorMessage(parsed, raw.trim() || `语音合成失败 (${res.status})`))
      }
      const blob = await res.blob()
      setAudioURL(URL.createObjectURL(blob))
      onExchange({
        path: '/v1/audio/speech',
        request: payload,
        response: {
          content_type: res.headers.get('Content-Type') || blob.type || 'application/octet-stream',
          bytes: blob.size,
        },
        note: '二进制音频，以下为响应头摘要',
      })
    } catch (err) {
      const message = err instanceof ApiError ? err.message : String(err)
      toast.error(message)
      onExchange({ path: '/v1/audio/speech', request: payload, error: message })
    } finally {
      setBusy(false)
    }
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle>语音合成</CardTitle>
        <CardDescription>必填：文本。返回二进制音频</CardDescription>
      </CardHeader>
      <CardContent className="space-y-4">
        <div className="space-y-1.5">
          <Label>文本</Label>
          <Textarea
            value={text}
            onChange={(e) => setText(e.target.value)}
            rows={3}
            placeholder="输入要合成的文本"
          />
        </div>
        <ExtraFields
          fields={fields}
          onChange={setFields}
          hint="其余参数通过「添加字段」加入请求体，例如 voice、format、speed。"
        />
        {fieldErrors.length > 0 && (
          <p className="text-xs text-red-600 dark:text-red-400">{fieldErrors.join('；')}</p>
        )}
        <Button onClick={synth} disabled={busy || !text.trim()}>
          {busy ? '合成中…' : '合成'}
        </Button>
        {audioURL && <audio controls src={audioURL} className="w-full" />}
      </CardContent>
    </Card>
  )
}

// ---- embedding ----

function EmbeddingPanel({ model, onExchange }: { model: string; onExchange: (e: Exchange) => void }) {
  const [text, setText] = React.useState('')
  const [fields, setFields] = React.useState<ExtraField[]>([])
  const [fieldErrors, setFieldErrors] = React.useState<string[]>([])
  const [busy, setBusy] = React.useState(false)
  const [vec, setVec] = React.useState<number[]>([])
  const [usage, setUsage] = React.useState<number | null>(null)

  async function embed() {
    const { out: extra, errors } = collect(fields, RESERVED.embedding ?? [])
    if (errors.length > 0) {
      setFieldErrors(errors)
      return
    }
    setFieldErrors([])
    setBusy(true)
    const payload = { model, input: text, ...extra }
    onExchange({ path: '/v1/embeddings', request: payload, response: undefined })
    try {
      const res = (await api.playgroundProxy('/v1/embeddings', payload)) as {
        data?: { embedding?: number[] }[]
        usage?: { total_tokens?: number }
      }
      const arr = res.data?.[0]?.embedding ?? []
      if (arr.length === 0) {
        onExchange({ path: '/v1/embeddings', request: payload, response: res, note: '响应中没有向量' })
        throw new Error('响应中没有向量')
      }
      setVec(arr)
      setUsage(res.usage?.total_tokens ?? null)
      onExchange({ path: '/v1/embeddings', request: payload, response: res })
    } catch (err) {
      const message = err instanceof ApiError ? err.message : String(err)
      toast.error(message)
      onExchange({ path: '/v1/embeddings', request: payload, error: message })
    } finally {
      setBusy(false)
    }
  }

  const max = Math.max(1, ...vec.map(Math.abs))

  return (
    <Card>
      <CardHeader>
        <CardTitle>向量</CardTitle>
        <CardDescription>必填：输入文本。展示前 64 维，按幅值着色</CardDescription>
      </CardHeader>
      <CardContent className="space-y-4">
        <div className="space-y-1.5">
          <Label>输入文本</Label>
          <Textarea
            value={text}
            onChange={(e) => setText(e.target.value)}
            rows={2}
            placeholder="输入需要向量化的文本"
          />
        </div>
        <ExtraFields
          fields={fields}
          onChange={setFields}
          hint="其余参数通过「添加字段」加入请求体，例如 dimensions、encoding_format。"
        />
        {fieldErrors.length > 0 && (
          <p className="text-xs text-red-600 dark:text-red-400">{fieldErrors.join('；')}</p>
        )}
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

function VideoPanel({ model, onExchange }: { model: string; onExchange: (e: Exchange) => void }) {
  const [prompt, setPrompt] = React.useState('')
  const [fields, setFields] = React.useState<ExtraField[]>([])
  const [fieldErrors, setFieldErrors] = React.useState<string[]>([])
  const [busy, setBusy] = React.useState(false)
  const [job, setJob] = React.useState<TaskJob | null>(null)
  const timer = React.useRef<ReturnType<typeof setInterval> | null>(null)
  // The create payload, shown in the preview while polling.
  const created = React.useRef<unknown>(null)

  const stop = React.useCallback(() => {
    if (timer.current) clearInterval(timer.current)
    timer.current = null
  }, [])

  // Stop polling on unmount.
  React.useEffect(() => stop, [stop])

  async function poll(id: string) {
    try {
      const res = (await api.video(id)) as TaskJob
      setJob(res)
      onExchange({
        path: `/v1/videos/${id}`,
        request: created.current,
        response: res,
        note: 'GET 轮询任务状态',
      })
      if (TERMINAL.includes(res.status)) {
        stop()
        setBusy(false)
      }
    } catch (err) {
      stop()
      setBusy(false)
      const message = err instanceof ApiError ? err.message : String(err)
      toast.error(message)
      onExchange({ path: `/v1/videos/${id}`, request: created.current, error: message })
    }
  }

  async function create() {
    const { out: extra, errors } = collect(fields, RESERVED.video ?? [])
    if (errors.length > 0) {
      setFieldErrors(errors)
      return
    }
    setFieldErrors([])
    stop()
    setBusy(true)
    setJob(null)
    const payload = { model, prompt, ...extra }
    created.current = payload
    onExchange({ path: '/v1/videos', request: payload, response: undefined })
    try {
      // The gateway always answers with a task; the upstream behind it may be
      // synchronous or asynchronous.
      const res = (await api.playgroundProxy('/v1/videos', payload)) as TaskJob
      setJob(res)
      onExchange({ path: '/v1/videos', request: payload, response: res })
      if (TERMINAL.includes(res.status)) {
        // Nothing to poll: this call was the whole generation.
        setBusy(false)
        return
      }
      if (!res.id) throw new Error('任务响应缺少 id')
      // Poll until the task reaches a terminal status.
      timer.current = setInterval(() => void poll(res.id), 3000)
    } catch (err) {
      stop()
      const message = err instanceof ApiError ? err.message : String(err)
      toast.error(message)
      onExchange({ path: '/v1/videos', request: payload, error: message })
      setBusy(false)
    }
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle>视频生成</CardTitle>
        <CardDescription>必填：提示词。创建异步任务，网关后台轮询状态</CardDescription>
      </CardHeader>
      <CardContent className="space-y-4">
        <div className="space-y-1.5">
          <Label>提示词</Label>
          <Textarea
            value={prompt}
            onChange={(e) => setPrompt(e.target.value)}
            rows={3}
            placeholder="描述你想生成的视频"
          />
        </div>
        <ExtraFields
          fields={fields}
          onChange={setFields}
          hint="其余参数通过「添加字段」加入请求体，例如 duration、size、negative_prompt。"
        />
        {fieldErrors.length > 0 && (
          <p className="text-xs text-red-600 dark:text-red-400">{fieldErrors.join('；')}</p>
        )}
        <div className="flex items-center gap-3">
          <Button onClick={create} disabled={busy || !prompt.trim()}>
            {busy ? '生成中…' : '创建任务'}
          </Button>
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
            {job.result && job.result.length > 0 && (
              <div className="space-y-2">
                {job.result.map((src, i) => (
                  <div key={src + i} className="space-y-1">
                    <video src={src} controls className="max-h-80 w-full rounded-md" />
                    <a
                      href={src}
                      target="_blank"
                      rel="noreferrer"
                      className="block truncate text-xs text-muted-foreground underline"
                    >
                      {src}
                    </a>
                  </div>
                ))}
              </div>
            )}
          </div>
        )}
      </CardContent>
    </Card>
  )
}

// ---- moderation ----

function ModerationPanel({ model, onExchange }: { model: string; onExchange: (e: Exchange) => void }) {
  const [text, setText] = React.useState('')
  const [fields, setFields] = React.useState<ExtraField[]>([])
  const [fieldErrors, setFieldErrors] = React.useState<string[]>([])
  const [busy, setBusy] = React.useState(false)

  async function run() {
    const { out: extra, errors } = collect(fields, RESERVED.moderation ?? [])
    if (errors.length > 0) {
      setFieldErrors(errors)
      return
    }
    setFieldErrors([])
    setBusy(true)
    const payload = { model, input: text, ...extra }
    onExchange({ path: '/v1/moderations', request: payload, response: undefined })
    try {
      const res = (await api.playgroundProxy('/v1/moderations', payload)) as Record<string, unknown>
      onExchange({ path: '/v1/moderations', request: payload, response: res })
    } catch (err) {
      const message = err instanceof ApiError ? err.message : String(err)
      toast.error(message)
      onExchange({ path: '/v1/moderations', request: payload, error: message })
    } finally {
      setBusy(false)
    }
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle>内容审核</CardTitle>
        <CardDescription>必填：待审核文本。返回各分类的得分</CardDescription>
      </CardHeader>
      <CardContent className="space-y-4">
        <div className="space-y-1.5">
          <Label>待审核文本</Label>
          <Textarea
            value={text}
            onChange={(e) => setText(e.target.value)}
            rows={3}
            placeholder="输入需要审核的文本"
          />
        </div>
        <ExtraFields
          fields={fields}
          onChange={setFields}
          hint="其余参数通过「添加字段」加入请求体。"
        />
        {fieldErrors.length > 0 && (
          <p className="text-xs text-red-600 dark:text-red-400">{fieldErrors.join('；')}</p>
        )}
        <Button onClick={run} disabled={busy || !text.trim()}>{busy ? '检测中…' : '检测'}</Button>
      </CardContent>
    </Card>
  )
}
