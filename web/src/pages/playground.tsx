import * as React from 'react'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import {
  AudioLines, Image as ImageIcon, Languages, MessageSquare, Mic, Plus, Send, Shapes, Sparkles, Square, Video, X,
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
const KINDS: { kind: Kind; icon: typeof MessageSquare }[] = [
  { kind: 'chat', icon: MessageSquare },
  { kind: 'image', icon: ImageIcon },
  { kind: 'speech', icon: AudioLines },
  { kind: 'transcription', icon: Mic },
  { kind: 'translation', icon: Languages },
  { kind: 'embedding', icon: Shapes },
  { kind: 'video', icon: Video },
  { kind: 'moderation', icon: Sparkles },
]

export function PlaygroundPage() {
  const { t } = useTranslation(['playground', 'common'])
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

  const kindLabel = (k: Kind) => t(`common:kind.${k}`, { defaultValue: k })

  return (
    <div>
      <PageHeader
        title={t('title')}
        description={t('description')}
      />

      <div className="mb-4 flex flex-wrap gap-1 rounded-lg border bg-card p-1">
        {KINDS.map(({ kind: k, icon: Icon }) => {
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
              {kindLabel(k)}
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
              <TooltipContent>{t('noModelsOfKind')}</TooltipContent>
            </Tooltip>
          ) : (
            button
          )
        })}
      </div>

      {available.length === 0 ? (
        <Card>
          <CardContent className="py-16 text-center text-sm text-muted-foreground">
            {t('empty', { kind: kindLabel(kind) })}
            <br />
            {t('emptyHint')}
          </CardContent>
        </Card>
      ) : (
        <div className="space-y-4">
          <ModelPicker models={available} value={model} onChange={setModel} />
          {kind === 'chat' && <ChatPanel model={model} onExchange={setExchange} />}
          {kind === 'image' && <ImagePanel model={model} onExchange={setExchange} />}
          {kind === 'speech' && <SpeechPanel model={model} onExchange={setExchange} />}
          {kind === 'transcription' && (
            <AudioUploadPanel model={model} path="/v1/audio/transcriptions" onExchange={setExchange} />
          )}
          {kind === 'translation' && (
            <AudioUploadPanel model={model} path="/v1/audio/translations" onExchange={setExchange} />
          )}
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
  const { t } = useTranslation('playground')
  const selected = models.find((m) => m.name === value)
  return (
    <div className="flex flex-wrap items-center gap-3">
      <div className="w-64">
        <Select value={value} onValueChange={onChange}>
          <SelectTrigger><SelectValue placeholder={t('selectModel')} /></SelectTrigger>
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

function formatJSON(v: unknown, waiting: string): string {
  if (v === undefined) return waiting
  if (typeof v === 'string') return v
  try {
    return JSON.stringify(v, null, 2)
  } catch {
    return String(v)
  }
}

function ExchangeView({ exchange }: { exchange: Exchange | null }) {
  const { t } = useTranslation('playground')
  return (
    <Card>
      <CardHeader className="flex-row items-center justify-between space-y-0">
        <div>
          <CardTitle>{t('preview.title')}</CardTitle>
          <CardDescription>{t('preview.desc')}</CardDescription>
        </div>
        {exchange && (
          <Badge variant={exchange.error ? 'danger' : exchange.response === undefined ? 'warning' : 'success'}>
            {exchange.error
              ? t('preview.error')
              : exchange.response === undefined
                ? t('preview.requesting')
                : 'OK'}
          </Badge>
        )}
      </CardHeader>
      <CardContent>
        {!exchange ? (
          <p className="py-6 text-center text-sm text-muted-foreground">
            {t('preview.empty')}
          </p>
        ) : (
          <div className="grid gap-3 lg:grid-cols-2">
            <div className="min-w-0">
              <div className="mb-1 font-mono text-[11px] text-muted-foreground">POST {exchange.path}</div>
              <pre className="max-h-72 overflow-auto rounded-md bg-muted p-3 text-[11px] leading-relaxed">
                {formatJSON(exchange.request, t('preview.waiting'))}
              </pre>
            </div>
            <div className="min-w-0">
              <div className="mb-1 font-mono text-[11px] text-muted-foreground">
                {t('preview.response')}{exchange.note ? ` · ${exchange.note}` : ''}
              </div>
              <pre
                className={cn(
                  'max-h-72 overflow-auto rounded-md bg-muted p-3 text-[11px] leading-relaxed',
                  exchange.error && 'text-red-600 dark:text-red-400',
                )}
              >
                {exchange.error ? exchange.error : formatJSON(exchange.response, t('preview.waiting'))}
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

const FIELD_TYPES: FieldType[] = ['string', 'number', 'boolean', 'json']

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
function collect(
  fields: ExtraField[],
  reserved: string[],
  msg: (key: string, k: 'errReserved' | 'errNumber' | 'errJSON') => string,
): {
  out: Record<string, unknown>
  errors: string[]
} {
  const out: Record<string, unknown> = {}
  const errors: string[] = []
  for (const f of fields) {
    const key = f.key.trim()
    if (!key) continue
    if (reserved.includes(key)) {
      errors.push(msg(key, 'errReserved'))
      continue
    }
    switch (f.type) {
      case 'number': {
        const n = Number(f.value)
        if (f.value.trim() === '' || Number.isNaN(n)) {
          errors.push(msg(key, 'errNumber'))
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
          errors.push(msg(key, 'errJSON'))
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
  const { t } = useTranslation('playground')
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
        <Label className="text-muted-foreground">{t('fields.title')}</Label>
        <Button type="button" variant="outline" size="sm" onClick={add}>
          <Plus className="h-3.5 w-3.5" />
          {t('fields.add')}
        </Button>
      </div>
      {fields.length === 0 ? (
        <p className="text-xs text-muted-foreground">
          {hint ?? t('fields.hintDefault')}
        </p>
      ) : (
        <div className="space-y-2">
          {fields.map((f) => (
            <div key={f.id} className="flex flex-wrap items-center gap-2">
              <Input
                value={f.key}
                onChange={(e) => patch(f.id, { key: e.target.value })}
                placeholder={t('fields.keyPlaceholder')}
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
                  {FIELD_TYPES.map((ft) => (
                    <SelectItem key={ft} value={ft}>{t(`fields.type.${ft}`)}</SelectItem>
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
                  placeholder={t('fields.jsonPlaceholder')}
                  className="w-56 font-mono text-xs"
                />
              ) : (
                <Input
                  value={f.value}
                  onChange={(e) => patch(f.id, { value: e.target.value })}
                  placeholder={f.type === 'number'
                    ? t('fields.numberPlaceholder')
                    : t('fields.valuePlaceholder')}
                  inputMode={f.type === 'number' ? 'decimal' : undefined}
                  className="w-56 text-xs"
                />
              )}
              <Button
                type="button"
                variant="ghost"
                size="icon-sm"
                onClick={() => remove(f.id)}
                aria-label={t('fields.removeAria', { key: f.key || '' })}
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
  const { t } = useTranslation('playground')
  const [input, setInput] = React.useState('')
  const [turns, setTurns] = React.useState<ChatTurn[]>([])
  const [busy, setBusy] = React.useState(false)
  const [stream, setStream] = React.useState(true)
  const [fields, setFields] = React.useState<ExtraField[]>([])
  const [fieldErrors, setFieldErrors] = React.useState<string[]>([])
  const abortRef = React.useRef<AbortController | null>(null)

  const collectMsg = (key: string, k: 'errReserved' | 'errNumber' | 'errJSON') =>
    t(`fields.${k}`, { key })

  async function send() {
    const text = input.trim()
    if (!text || busy) return
    const { out: extra, errors } = collect(fields, RESERVED.chat ?? [], collectMsg)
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
    setTurns((ts) => [...ts, { role: 'user', content: text }])
    setInput('')
    onExchange({ path: '/v1/chat/completions', request: payload, response: undefined })

    try {
      if (stream) {
        const full = await streamChat(payload, (partial) => {
          setTurns((ts) => {
            const last = ts[ts.length - 1]
            if (last?.role === 'assistant') {
              return [...ts.slice(0, -1), { ...last, content: partial }]
            }
            return [...ts, { role: 'assistant', content: partial }]
          })
        })
        onExchange({
          path: '/v1/chat/completions',
          request: payload,
          response: { stream: true, content: full },
          note: t('chat.noteStream'),
        })
      } else {
        const res = (await api.playgroundProxy('/v1/chat/completions', payload)) as {
          choices?: { message?: { content?: string } }[]
        }
        const reply = res.choices?.[0]?.message?.content ?? t('chat.emptyResponse')
        setTurns((ts) => [...ts, { role: 'assistant', content: reply }])
        onExchange({ path: '/v1/chat/completions', request: payload, response: res })
      }
      setTurns((ts) => {
        const last = ts[ts.length - 1]
        if (last?.role === 'assistant' && last.ms === undefined) {
          return [...ts.slice(0, -1), { ...last, ms: Math.round(performance.now() - started) }]
        }
        return ts
      })
    } catch (err) {
      const message = err instanceof ApiError ? err.message : String(err)
      toast.error(message)
      setTurns((ts) => [...ts, { role: 'assistant', content: '⚠️ ' + message }])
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
      throw new Error(errorMessage(
        parsed, raw.trim() || t('streamFailed', { status: res.status })),
      )
    }
    if (!res.body) throw new Error(t('streamFailed', { status: res.status }))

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
          <CardTitle>{t('chat.title')}</CardTitle>
          <CardDescription>{t('chat.desc')}</CardDescription>
        </div>
        <label className="flex cursor-pointer items-center gap-2 text-xs text-muted-foreground">
          <input type="checkbox" checked={stream} onChange={(e) => setStream(e.target.checked)} />
          {t('chat.stream')}
        </label>
      </CardHeader>
      <CardContent className="flex flex-col">
        <div className="max-h-[45vh] min-h-[220px] space-y-3 overflow-y-auto pr-1">
          {turns.length === 0 && (
            <div className="py-10 text-center text-sm text-muted-foreground">
              {t('chat.placeholder')}
            </div>
          )}
          {turns.map((turn, i) => (
            <div key={i} className={cn('flex', turn.role === 'user' ? 'justify-end' : 'justify-start')}>
              <div
                className={cn(
                  'max-w-[75%] whitespace-pre-wrap rounded-lg px-3 py-2 text-sm',
                  turn.role === 'user'
                    ? 'bg-primary text-primary-foreground'
                    : 'bg-muted text-foreground',
                )}
              >
                {turn.content}
                {turn.ms !== undefined && (
                  <div className="mt-1 text-[10px] opacity-60">{formatDuration(turn.ms)}</div>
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
            placeholder={t('chat.inputPlaceholder')}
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
            hint={t('fields.hintChat')}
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
  const { t } = useTranslation('playground')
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

  const collectMsg = (key: string, k: 'errReserved' | 'errNumber' | 'errJSON') =>
    t(`fields.${k}`, { key })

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
    const tick = setInterval(() => {
      setElapsed(Math.round(performance.now() - startedAt.current))
    }, 1000)
    return () => clearInterval(tick)
  }, [busy])

  async function poll(id: string) {
    try {
      const res = (await api.imageTask(id)) as TaskJob
      setJob(res)
      if (res.result && res.result.length > 0) setImages(res.result)
      onExchange({
        path: `/v1/images/${id}`,
        request: created.current,
        response: res,
        note: t('image.pollNote'),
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
      onExchange({ path: `/v1/images/${id}`, request: created.current, error: message })
    }
  }

  async function generate() {
    const { out: extra, errors } = collect(fields, RESERVED.image ?? [], collectMsg)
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
    onExchange({ path: '/v1/images', request: payload, response: undefined })
    try {
      const res = (await api.playgroundProxy('/v1/images', payload)) as TaskJob
      // The gateway always answers with a task: an async upstream returns an
      // id to poll, a synchronous one comes back already completed.
      setJob(res)
      onExchange({ path: '/v1/images', request: payload, response: res, note: t('image.createNote') })
      if (TERMINAL.includes(res.status)) {
        // Nothing to poll: this call was the whole generation.
        if (res.result && res.result.length > 0) setImages(res.result)
        setElapsed(Math.round(performance.now() - startedAt.current))
        setBusy(false)
        return
      }
      if (!res.id) throw new Error(t('image.missingID'))
      // Poll on an interval until the task reaches a terminal status. The
      // interval is not stopped here: it owns the rest of the request.
      timer.current = setInterval(() => void poll(res.id), 3000)
    } catch (err) {
      stop()
      setBusy(false)
      const message = err instanceof ApiError ? err.message : String(err)
      toast.error(message)
      onExchange({
        path: '/v1/images',
        request: payload,
        error: message,
      })
    }
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle>{t('image.title')}</CardTitle>
        <CardDescription>{t('image.desc')}</CardDescription>
      </CardHeader>
      <CardContent className="space-y-4">
        <div className="space-y-1.5">
          <Label>{t('image.prompt')}</Label>
          <Textarea
            value={prompt}
            onChange={(e) => setPrompt(e.target.value)}
            rows={3}
            placeholder={t('image.promptPlaceholder')}
          />
        </div>
        <ExtraFields
          fields={fields}
          onChange={setFields}
          hint={t('fields.hintImage')}
        />
        {fieldErrors.length > 0 && (
          <p className="text-xs text-red-600 dark:text-red-400">{fieldErrors.join('；')}</p>
        )}
        <div className="flex items-center gap-3">
          <Button onClick={generate} disabled={busy || !prompt.trim()}>
            {busy ? t('image.generating') : t('image.generate')}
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
                alt={t('image.resultAlt', { n: i + 1 })}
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
  const { t } = useTranslation('playground')
  const [text, setText] = React.useState('')
  const [fields, setFields] = React.useState<ExtraField[]>([])
  const [fieldErrors, setFieldErrors] = React.useState<string[]>([])
  const [busy, setBusy] = React.useState(false)
  const [audioURL, setAudioURL] = React.useState('')

  const collectMsg = (key: string, k: 'errReserved' | 'errNumber' | 'errJSON') =>
    t(`fields.${k}`, { key })

  async function synth() {
    const { out: extra, errors } = collect(fields, RESERVED.speech ?? [], collectMsg)
    if (errors.length > 0) {
      setFieldErrors(errors)
      return
    }
    setFieldErrors([])
    setBusy(true)
    const payload = { model, input: text, ...extra }
    onExchange({ path: '/v1/audio/speech', request: payload, response: undefined })
    try {
      // Speech can return binary audio (OpenAI shape) or a JSON document with
      // an audio URL/data (DashScope shape); the Content-Type picks the path.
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
        throw new Error(errorMessage(
          parsed, raw.trim() || t('speech.failed', { status: res.status })),
        )
      }
      const contentType = res.headers.get('Content-Type') || ''
      if (contentType.includes('json')) {
        const data = (await res.json()) as Record<string, unknown>
        const src = audioSource(data)
        if (src) setAudioURL(src)
        onExchange({
          path: '/v1/audio/speech',
          request: payload,
          response: data,
          note: t('speech.noteJSON'),
        })
        return
      }
      const blob = await res.blob()
      setAudioURL(URL.createObjectURL(blob))
      onExchange({
        path: '/v1/audio/speech',
        request: payload,
        response: {
          content_type: contentType || blob.type || 'application/octet-stream',
          bytes: blob.size,
        },
        note: t('speech.note'),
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
        <CardTitle>{t('speech.title')}</CardTitle>
        <CardDescription>{t('speech.desc')}</CardDescription>
      </CardHeader>
      <CardContent className="space-y-4">
        <div className="space-y-1.5">
          <Label>{t('speech.text')}</Label>
          <Textarea
            value={text}
            onChange={(e) => setText(e.target.value)}
            rows={3}
            placeholder={t('speech.textPlaceholder')}
          />
        </div>
        <ExtraFields
          fields={fields}
          onChange={setFields}
          hint={t('fields.hintSpeech')}
        />
        {fieldErrors.length > 0 && (
          <p className="text-xs text-red-600 dark:text-red-400">{fieldErrors.join('；')}</p>
        )}
        <Button onClick={synth} disabled={busy || !text.trim()}>
          {busy ? t('speech.synthing') : t('speech.synth')}
        </Button>
        {audioURL && <audio controls src={audioURL} className="w-full" />}
      </CardContent>
    </Card>
  )
}

/** audioSource digs the playable audio out of the audio envelope's result:
 *  result.audio.url / result.audio.data, the convention's suggested keys. */
function audioSource(data: Record<string, unknown>): string {
  const result = data.result as { audio?: { url?: string; data?: string } } | undefined
  const src = result && result.audio
  if (src?.url) return src.url
  if (src?.data) return `data:audio/wav;base64,${src.data}`
  return ''
}

/** fileToDataURI reads a browser File as a data URI for audio_urls. */
function fileToDataURI(file: File): Promise<string> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader()
    reader.onload = () => resolve(String(reader.result || ''))
    reader.onerror = () => reject(reader.error || new Error('failed to read file'))
    reader.readAsDataURL(file)
  })
}

// ---- transcription / translation ----

function AudioUploadPanel({
  model, path, onExchange,
}: {
  model: string
  /** Public endpoint to call: /v1/audio/transcriptions or /v1/audio/translations. */
  path: string
  onExchange: (e: Exchange) => void
}) {
  const { t } = useTranslation('playground')
  // The two kinds share this panel; the strings differ by which one is shown.
  const key = path.endsWith('/translations') ? 'translation' : 'transcription'
  const [file, setFile] = React.useState<File | null>(null)
  const [fields, setFields] = React.useState<ExtraField[]>([])
  const [fieldErrors, setFieldErrors] = React.useState<string[]>([])
  const [busy, setBusy] = React.useState(false)
  const [text, setText] = React.useState('')
  const inputRef = React.useRef<HTMLInputElement | null>(null)

  const collectMsg = (k: string, kind: 'errReserved' | 'errNumber' | 'errJSON') =>
    t(`fields.${kind}`, { key: k })

  async function run() {
    if (!file) {
      setFieldErrors([t(`${key}.noFile`)])
      return
    }
    const { out: extra, errors } = collect(fields, ['model', 'audio_urls'], collectMsg)
    if (errors.length > 0) {
      setFieldErrors(errors)
      return
    }
    setFieldErrors([])
    setBusy(true)
    setText('')
    let summary: Record<string, unknown> = { model }
    try {
      const audioURL = await fileToDataURI(file)
      const payload = { model, audio_urls: [audioURL], ...extra }
      summary = { model, audio_urls: [file.name], ...extra }
      onExchange({ path, request: summary, response: undefined })
      const res = (await api.playgroundProxy(path, payload)) as Record<string, unknown>
      const result = (res.result || {}) as Record<string, unknown>
      setText(typeof result.text === 'string' ? result.text : '')
      onExchange({ path, request: summary, response: res })
    } catch (err) {
      const message = err instanceof ApiError ? err.message : String(err)
      toast.error(message)
      onExchange({ path, request: summary, error: message })
    } finally {
      setBusy(false)
    }
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle>{t(`${key}.title`)}</CardTitle>
        <CardDescription>{t(`${key}.desc`)}</CardDescription>
      </CardHeader>
      <CardContent className="space-y-4">
        <div className="space-y-1.5">
          <Label>{t(`${key}.file`)}</Label>
          <div className="flex items-center gap-2">
            <input
              ref={inputRef}
              type="file"
              accept="audio/*"
              className="hidden"
              onChange={(e) => setFile(e.target.files?.[0] ?? null)}
            />
            <Button type="button" variant="outline" size="sm" onClick={() => inputRef.current?.click()}>
              {t(`${key}.chooseFile`)}
            </Button>
            <span className="truncate text-xs text-muted-foreground">
              {file ? file.name : t(`${key}.noFileChosen`)}
            </span>
          </div>
        </div>
        <ExtraFields
          fields={fields}
          onChange={setFields}
          hint={t(`fields.hintDialog${key === 'translation' ? 'Translation' : 'Transcription'}`)}
        />
        {fieldErrors.length > 0 && (
          <p className="text-xs text-red-600 dark:text-red-400">{fieldErrors.join('；')}</p>
        )}
        <Button onClick={run} disabled={busy || !file}>
          {busy ? t(`${key}.running`) : t(`${key}.run`)}
        </Button>
        {text && (
          <div className="space-y-1">
            <Label>{t(`${key}.result`)}</Label>
            <pre className="max-h-60 overflow-auto whitespace-pre-wrap rounded-md bg-muted p-3 text-sm">
              {text}
            </pre>
          </div>
        )}
      </CardContent>
    </Card>
  )
}

// ---- embedding ----

function EmbeddingPanel({ model, onExchange }: { model: string; onExchange: (e: Exchange) => void }) {
  const { t } = useTranslation('playground')
  const [text, setText] = React.useState('')
  const [fields, setFields] = React.useState<ExtraField[]>([])
  const [fieldErrors, setFieldErrors] = React.useState<string[]>([])
  const [busy, setBusy] = React.useState(false)
  const [vec, setVec] = React.useState<number[]>([])
  const [usage, setUsage] = React.useState<number | null>(null)

  const collectMsg = (key: string, k: 'errReserved' | 'errNumber' | 'errJSON') =>
    t(`fields.${k}`, { key })

  async function embed() {
    const { out: extra, errors } = collect(fields, RESERVED.embedding ?? [], collectMsg)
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
        onExchange({ path: '/v1/embeddings', request: payload, response: res, note: t('embedding.noVector') })
        throw new Error(t('embedding.noVector'))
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
        <CardTitle>{t('embedding.title')}</CardTitle>
        <CardDescription>{t('embedding.desc')}</CardDescription>
      </CardHeader>
      <CardContent className="space-y-4">
        <div className="space-y-1.5">
          <Label>{t('embedding.input')}</Label>
          <Textarea
            value={text}
            onChange={(e) => setText(e.target.value)}
            rows={2}
            placeholder={t('embedding.inputPlaceholder')}
          />
        </div>
        <ExtraFields
          fields={fields}
          onChange={setFields}
          hint={t('fields.hintEmbedding')}
        />
        {fieldErrors.length > 0 && (
          <p className="text-xs text-red-600 dark:text-red-400">{fieldErrors.join('；')}</p>
        )}
        <div className="flex items-center gap-3">
          <Button onClick={embed} disabled={busy || !text.trim()}>
            {busy ? t('embedding.running') : t('embedding.run')}
          </Button>
          {vec.length > 0 && (
            <span className="text-xs text-muted-foreground">
              {t('embedding.dims', { n: vec.length })}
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
  const { t } = useTranslation('playground')
  const [prompt, setPrompt] = React.useState('')
  const [fields, setFields] = React.useState<ExtraField[]>([])
  const [fieldErrors, setFieldErrors] = React.useState<string[]>([])
  const [busy, setBusy] = React.useState(false)
  const [job, setJob] = React.useState<TaskJob | null>(null)
  const timer = React.useRef<ReturnType<typeof setInterval> | null>(null)
  // The create payload, shown in the preview while polling.
  const created = React.useRef<unknown>(null)

  const collectMsg = (key: string, k: 'errReserved' | 'errNumber' | 'errJSON') =>
    t(`fields.${k}`, { key })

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
        note: t('image.pollNote'),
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
    const { out: extra, errors } = collect(fields, RESERVED.video ?? [], collectMsg)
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
      if (!res.id) throw new Error(t('image.missingID'))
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
        <CardTitle>{t('video.title')}</CardTitle>
        <CardDescription>{t('video.desc')}</CardDescription>
      </CardHeader>
      <CardContent className="space-y-4">
        <div className="space-y-1.5">
          <Label>{t('video.prompt')}</Label>
          <Textarea
            value={prompt}
            onChange={(e) => setPrompt(e.target.value)}
            rows={3}
            placeholder={t('video.promptPlaceholder')}
          />
        </div>
        <ExtraFields
          fields={fields}
          onChange={setFields}
          hint={t('fields.hintVideo')}
        />
        {fieldErrors.length > 0 && (
          <p className="text-xs text-red-600 dark:text-red-400">{fieldErrors.join('；')}</p>
        )}
        <div className="flex items-center gap-3">
          <Button onClick={create} disabled={busy || !prompt.trim()}>
            {busy ? t('video.creating') : t('video.create')}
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
  const { t } = useTranslation('playground')
  const [text, setText] = React.useState('')
  const [fields, setFields] = React.useState<ExtraField[]>([])
  const [fieldErrors, setFieldErrors] = React.useState<string[]>([])
  const [busy, setBusy] = React.useState(false)

  const collectMsg = (key: string, k: 'errReserved' | 'errNumber' | 'errJSON') =>
    t(`fields.${k}`, { key })

  async function run() {
    const { out: extra, errors } = collect(fields, RESERVED.moderation ?? [], collectMsg)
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
        <CardTitle>{t('moderation.title')}</CardTitle>
        <CardDescription>{t('moderation.desc')}</CardDescription>
      </CardHeader>
      <CardContent className="space-y-4">
        <div className="space-y-1.5">
          <Label>{t('moderation.text')}</Label>
          <Textarea
            value={text}
            onChange={(e) => setText(e.target.value)}
            rows={3}
            placeholder={t('moderation.textPlaceholder')}
          />
        </div>
        <ExtraFields
          fields={fields}
          onChange={setFields}
          hint={t('fields.hintModeration')}
        />
        {fieldErrors.length > 0 && (
          <p className="text-xs text-red-600 dark:text-red-400">{fieldErrors.join('；')}</p>
        )}
        <Button onClick={run} disabled={busy || !text.trim()}>
          {busy ? t('moderation.checking') : t('moderation.check')}
        </Button>
      </CardContent>
    </Card>
  )
}
