import * as React from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { toast } from 'sonner'
import { PageHeader } from '@/components/page-header'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import { Label } from '@/components/ui/label'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { Skeleton } from '@/components/ui/skeleton'
import { api } from '@/lib/endpoints'
import { ApiError } from '@/lib/api'
import { formatTime } from '@/lib/format'

export function SettingsPage() {
  const qc = useQueryClient()
  const settings = useQuery({ queryKey: ['settings'], queryFn: api.settings })
  const fx = useQuery({ queryKey: ['fx'], queryFn: () => api.fx().catch(() => null) })

  if (settings.isLoading) return <Skeleton className="h-96" />

  return (
    <div>
      <PageHeader title="设置" description="全局配置与汇率" />
      <Tabs defaultValue="billing">
        <TabsList>
          <TabsTrigger value="billing">计费</TabsTrigger>
          <TabsTrigger value="raw">高级（JSON）</TabsTrigger>
        </TabsList>

        <TabsContent value="billing" className="mt-4">
          <FxCard current={fx.data ?? null} onSaved={() => qc.invalidateQueries({ queryKey: ['fx'] })} />
        </TabsContent>

        <TabsContent value="raw" className="mt-4">
          <RawSettings
            value={settings.data ?? {}}
            onSaved={() => qc.invalidateQueries({ queryKey: ['settings'] })}
          />
        </TabsContent>
      </Tabs>
    </div>
  )
}

function FxCard({
  current, onSaved,
}: {
  current: { base: string; quote: string; rate: number; captured_at: string } | null
  onSaved: () => void
}) {
  const [base, setBase] = React.useState(current?.base ?? 'USD')
  const [quote, setQuote] = React.useState(current?.quote ?? 'CNY')
  const [rate, setRate] = React.useState<number>(current?.rate ?? 0)

  React.useEffect(() => {
    if (current) setRate(current.rate)
  }, [current])

  const save = useMutation({
    mutationFn: () => api.putFX({ base, quote, rate }),
    onSuccess: () => {
      toast.success('汇率已保存')
      onSaved()
    },
    onError: (e) => toast.error(e instanceof ApiError ? e.message : '保存失败'),
  })

  return (
    <Card>
      <CardHeader>
        <CardTitle>汇率</CardTitle>
        <CardDescription>内部账目只存 USD 微单位；汇率仅用于展示与价格折算</CardDescription>
      </CardHeader>
      <CardContent className="space-y-4">
        <div className="flex flex-wrap items-end gap-3">
          <div className="space-y-1.5">
            <Label>基准</Label>
            <Input value={base} onChange={(e) => setBase(e.target.value.toUpperCase())} className="w-24" />
          </div>
          <div className="space-y-1.5">
            <Label>报价</Label>
            <Input value={quote} onChange={(e) => setQuote(e.target.value.toUpperCase())} className="w-24" />
          </div>
          <div className="space-y-1.5">
            <Label>1 {base} = ? {quote}</Label>
            <Input
              type="number"
              step="0.0001"
              value={rate}
              onChange={(e) => setRate(Number(e.target.value))}
              className="w-40"
            />
          </div>
          <Button onClick={() => save.mutate()} disabled={save.isPending || rate <= 0}>
            保存
          </Button>
        </div>
        {current && (
          <p className="text-xs text-muted-foreground">
            当前：1 {current.base} = {current.rate} {current.quote} · 更新于 {formatTime(current.captured_at)}
          </p>
        )}
      </CardContent>
    </Card>
  )
}

function RawSettings({ value, onSaved }: { value: Record<string, unknown>; onSaved: () => void }) {
  const [text, setText] = React.useState(() => JSON.stringify(value, null, 2))
  const [error, setError] = React.useState('')

  const save = useMutation({
    mutationFn: (parsed: Record<string, unknown>) => api.patchSettings(parsed),
    onSuccess: () => {
      toast.success('已保存')
      onSaved()
    },
    onError: (e) => toast.error(e instanceof ApiError ? e.message : '保存失败'),
  })

  function submit() {
    setError('')
    try {
      const parsed = JSON.parse(text)
      if (typeof parsed !== 'object' || Array.isArray(parsed) || parsed === null) {
        throw new Error('必须是 JSON 对象')
      }
      save.mutate(parsed)
    } catch (e) {
      setError((e as Error).message)
    }
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle>全局设置</CardTitle>
        <CardDescription>结构化表单尚未覆盖的键值放在这里；保存前请确认 JSON 合法</CardDescription>
      </CardHeader>
      <CardContent className="space-y-3">
        <Textarea
          value={text}
          onChange={(e) => setText(e.target.value)}
          rows={16}
          className="font-mono text-xs"
        />
        {error && <p className="text-xs text-red-600">{error}</p>}
        <Button onClick={submit} disabled={save.isPending}>保存</Button>
      </CardContent>
    </Card>
  )
}
