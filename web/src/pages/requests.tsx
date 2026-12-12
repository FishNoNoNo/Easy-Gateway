import * as React from 'react'
import { useQuery } from '@tanstack/react-query'
import { useSearchParams } from 'react-router-dom'
import { Download, Search } from 'lucide-react'
import { PageHeader } from '@/components/page-header'
import { DataTable, type Column } from '@/components/data-table/data-table'
import { StatusBadge } from '@/components/common/status-badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Badge } from '@/components/ui/badge'
import { AppDialog as Dialog } from '@/components/app-dialog'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'
import { useAuth } from '@/hooks/auth'
import { api } from '@/lib/endpoints'
import { formatDuration, formatNumber, formatTime, formatUsd } from '@/lib/format'
import type { RequestRow, User } from '@/types/api'

const STATUSES = [
  { v: 'success', label: '成功' },
  { v: 'error', label: '失败' },
  { v: 'pending', label: '处理中' },
]

export function RequestsPage() {
  const { auth } = useAuth()
  const isAdmin = auth.role === 'admin'
  const [sp, setSP] = useSearchParams()
  const [page, setPage] = React.useState(1)
  const [pageSize, setPageSize] = React.useState(20)
  const [detailID, setDetailID] = React.useState<number | null>(null)

  // "全部用户" is stored as an explicit sentinel rather than by dropping the
  // param: a missing param means "not chosen yet", which defaults to the
  // signed-in account for everyone, admins included.
  const userParam = sp.get('user_id')
  const userFilter = userParam === 'all' ? '' : (userParam ?? auth.userID)
  // A key filter only means something inside one account, so it is ignored
  // while everyone is shown; the server still pins a non-admin to their own
  // scope regardless.
  const keyFilter = userFilter === '' ? '' : (sp.get('gateway_key_id') ?? '')

  const filter = {
    q: sp.get('q') ?? '',
    model: sp.get('model') ?? '',
    status: sp.get('status') ?? '',
    // Admins start on their own records rather than everyone's; "全部用户"
    // stays one click away.
    user_id: userFilter,
    gateway_key_id: keyFilter,
    provider_id: sp.get('provider_id') ?? '',
    from: sp.get('from') ?? '',
    to: sp.get('to') ?? '',
  }

  const setFilter = (k: string, v: string) => {
    const next = new URLSearchParams(sp)
    if (v) next.set(k, v)
    else next.delete(k)
    setSP(next, { replace: true })
    setPage(1)
  }

  // Switching the owner drops the key filter: those rows could not exist, and
  // silently showing an empty table is worse than starting clean.
  const setUser = (v: string) => {
    const next = new URLSearchParams(sp)
    if (v) next.set('user_id', v)
    else next.delete('user_id')
    next.delete('gateway_key_id')
    setSP(next, { replace: true })
    setPage(1)
  }

  // Only administrators may enumerate users; anyone else is pinned to
  // themselves server-side and needs no selector.
  const users = useQuery({
    queryKey: ['users', 'all'],
    queryFn: () => api.users({ page_size: 500 }),
    enabled: isAdmin,
  })

  // The key selector needs the owner's keys. A non-admin asking without a
  // user_id gets exactly their own keys, which is what the card is for.
  const keys = useQuery({
    queryKey: ['gateway-keys', 'all', userFilter],
    queryFn: () => api.allApiKeys(userFilter || undefined),
    enabled: userFilter !== '',
  })

  const requests = useQuery({
    queryKey: ['requests', page, pageSize, filter],
    queryFn: () =>
      api.requests({
        page, page_size: pageSize,
        q: filter.q || undefined,
        model: filter.model || undefined,
        status: filter.status || undefined,
        user_id: filter.user_id || undefined,
        gateway_key_id: filter.gateway_key_id || undefined,
        provider_id: filter.provider_id || undefined,
        from: filter.from || undefined,
        to: filter.to || undefined,
      }),
  })

  const columns: Column<RequestRow>[] = [
    { key: 'time', header: '时间', cell: (r) => <span className="whitespace-nowrap text-xs">{formatTime(r.created_at)}</span> },
    {
      key: 'model',
      header: '模型',
      cell: (r) => (
        <div>
          <div className="font-mono text-xs">{r.public_model}</div>
          <div className="text-[10px] text-muted-foreground">{r.provider_id || '—'}</div>
        </div>
      ),
    },
    { key: 'status', header: '状态', cell: (r) => <StatusBadge status={r.status} /> },
    {
      key: 'tokens',
      header: 'Token',
      align: 'right',
      cell: (r) => (
        <div className="tabular-nums text-xs">
          <div>{formatNumber(r.input_tokens)} / {formatNumber(r.output_tokens)}</div>
          {r.cached_tokens > 0 && (
            <div className="text-[10px] text-emerald-600 dark:text-emerald-400">
              缓存 {formatNumber(r.cached_tokens)}
            </div>
          )}
        </div>
      ),
    },
    { key: 'cost', header: '成本', align: 'right', cell: (r) => <span className="tabular-nums">{formatUsd(r.cost_micros, 6)}</span> },
    {
      key: 'ttfb',
      header: '首字',
      align: 'right',
      cell: (r) => <span className="tabular-nums text-xs">{r.ttfb_ms ? formatDuration(r.ttfb_ms) : '—'}</span>,
    },
    { key: 'latency', header: '耗时', align: 'right', cell: (r) => <span className="tabular-nums text-xs">{formatDuration(r.latency_ms)}</span> },
    { key: 'stream', header: '流式', align: 'right', cell: (r) => <span className="text-xs">{r.stream ? '是' : '否'}</span> },
    {
      key: 'trace',
      header: 'Trace',
      cell: (r) => <span className="block max-w-[140px] truncate font-mono text-[10px] text-muted-foreground">{r.trace_id}</span>,
    },
  ]

  const exportURL = api.exportRequestsURL({
    q: filter.q || undefined, model: filter.model || undefined,
    status: filter.status || undefined, user_id: filter.user_id || undefined,
    gateway_key_id: filter.gateway_key_id || undefined,
    provider_id: filter.provider_id || undefined,
    from: filter.from || undefined, to: filter.to || undefined,
  })

  return (
    <div>
      <PageHeader
        title="调用记录"
        description="每一次请求的用量、成本与错误"
        actions={
          <Button variant="outline" size="sm" asChild={false} onClick={() => (window.location.href = exportURL)}>
            <Download className="mr-1 h-3.5 w-3.5" />
            导出 CSV
          </Button>
        }
      />

      <div className="mb-4 flex flex-wrap items-center gap-2">
        <div className="relative w-56">
          <Search className="absolute left-2.5 top-2.5 h-3.5 w-3.5 text-muted-foreground" />
          <Input
            value={filter.q}
            onChange={(e) => setFilter('q', e.target.value)}
            placeholder="模型或 trace id"
            className="pl-8"
          />
        </div>
        <Input
          value={filter.model}
          onChange={(e) => setFilter('model', e.target.value)}
          placeholder="精确模型名"
          className="w-44"
        />
        <Select value={filter.status || 'all'} onValueChange={(v) => setFilter('status', v === 'all' ? '' : v)}>
          <SelectTrigger className="w-32"><SelectValue placeholder="全部状态" /></SelectTrigger>
          <SelectContent>
            <SelectItem value="all">全部状态</SelectItem>
            {STATUSES.map((s) => (
              <SelectItem key={s.v} value={s.v}>{s.label}</SelectItem>
            ))}
          </SelectContent>
        </Select>
        {isAdmin && (
          <Select
            value={userFilter || 'all'}
            onValueChange={(v) => setUser(v === 'all' ? 'all' : v)}
          >
            <SelectTrigger className="w-52"><SelectValue placeholder="全部用户" /></SelectTrigger>
            <SelectContent>
              <SelectItem value="all">全部用户</SelectItem>
              {(users.data?.items ?? []).map((u: User) => (
                <SelectItem key={u.id} value={u.id}>
                  {u.email}
                  {u.id === auth.userID && <span className="text-xs text-muted-foreground">（我）</span>}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        )}
        {/* Keys belong to one account, so the selector only appears once an
            owner is chosen; "全部用户" has no meaningful key list. */}
        {userFilter !== '' && (
          <Select
            value={filter.gateway_key_id || 'all'}
            onValueChange={(v) => setFilter('gateway_key_id', v === 'all' ? '' : v)}
          >
            <SelectTrigger className="w-52"><SelectValue placeholder="全部密钥" /></SelectTrigger>
            <SelectContent>
              <SelectItem value="all">全部密钥</SelectItem>
              {(keys.data ?? []).map((k) => (
                <SelectItem key={k.id} value={k.id}>
                  {k.name || k.id}
                  <span className="ml-1 font-mono text-xs text-muted-foreground">{k.prefix}…</span>
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        )}
        <Tooltip>
          <TooltipTrigger asChild>
            <Input
              type="date"
              value={filter.from}
              onChange={(e) => setFilter('from', e.target.value)}
              className="w-40"
              aria-label="开始日期"
            />
          </TooltipTrigger>
          <TooltipContent>开始日期</TooltipContent>
        </Tooltip>
        <Tooltip>
          <TooltipTrigger asChild>
            <Input
              type="date"
              value={filter.to}
              onChange={(e) => setFilter('to', e.target.value)}
              className="w-40"
              aria-label="结束日期"
            />
          </TooltipTrigger>
          <TooltipContent>结束日期</TooltipContent>
        </Tooltip>
      </div>

      <DataTable
        columns={columns}
        rows={requests.data?.items ?? []}
        loading={requests.isLoading}
        empty="没有符合条件的调用记录"
        rowKey={(r) => r.id}
        onRowClick={(r) => setDetailID(r.id)}
        page={page}
        pageSize={pageSize}
        total={requests.data?.total ?? 0}
        onPage={setPage}
        onPageSize={(n) => { setPageSize(n); setPage(1) }}
      />

      {detailID !== null && (
        <RequestDetailDialog id={detailID} onClose={() => setDetailID(null)} />
      )}
    </div>
  )
}

// RequestDetailDialog loads the full record on demand; the list omits the heavy
// JSON fields.
function RequestDetailDialog({ id, onClose }: { id: number; onClose: () => void }) {
  const detail = useQuery({ queryKey: ['request', id], queryFn: () => api.requestDetail(id) })
  const d = detail.data

  return (
    <Dialog open onClose={onClose} title={`请求 #${id}`} width={720}>
      {detail.isLoading && <div className="py-8 text-center text-sm text-muted-foreground">加载中…</div>}
      {detail.isError && <div className="py-8 text-center text-sm text-red-600">加载失败</div>}
      {d && (
        <>
          <dl className="grid grid-cols-2 gap-x-6 gap-y-2 text-sm">
            <Row label="Trace" value={<code className="text-xs">{d.trace_id}</code>} />
            <Row label="项目" value={d.public_model} />
            <Row label="供应商 / 模型" value={`${d.provider_id || '—'} / ${d.model_id || '—'}`} />
            <Row label="密钥" value={<code className="text-xs">{d.gateway_key_id || '—'}</code>} />
            <Row label="状态" value={<StatusBadge status={d.status} />} />
            <Row label="HTTP" value={d.http_status} />
            <Row label="流式" value={d.stream ? '是' : '否'} />
            <Row label="重试次数" value={d.retry_count} />
            <Row label="耗时" value={formatDuration(d.latency_ms)} />
            <Row label="首字" value={d.ttfb_ms ? formatDuration(d.ttfb_ms) : '—'} />
            <Row label="Token 输入" value={formatNumber(d.input_tokens)} />
            <Row label="Token 输出" value={formatNumber(d.output_tokens)} />
            <Row label="缓存读 / 写" value={`${formatNumber(d.cached_tokens)} / ${formatNumber(d.cache_write_tokens)}`} />
            <Row label="成本" value={formatUsd(d.cost_micros, 6)} />
            <Row label="计费状态" value={d.billing_state} />
            <Row label="创建" value={formatTime(d.created_at)} />
            <Row label="完成" value={formatTime(d.finished_at)} />
          </dl>
          {d.error_code && (
            <div className="mt-4 rounded-md border border-red-500/30 bg-red-500/5 p-3">
              <div className="text-xs font-medium text-red-600 dark:text-red-400">
                {d.error_code} · {d.error_scope}
              </div>
              <div className="mt-1 whitespace-pre-wrap text-xs">{d.error_msg}</div>
            </div>
          )}
          {d.error_body && (
            <div className="mt-4">
              <div className="mb-1 text-xs font-medium text-muted-foreground">
                上游原始响应体
              </div>
              <pre className="max-h-64 overflow-auto whitespace-pre-wrap break-all rounded-md bg-muted p-3 text-[11px]">
                {d.error_body}
              </pre>
            </div>
          )}
          {d.price_snapshot != null && (
            <JsonBlock title="价格快照" value={d.price_snapshot} />
          )}
          {d.units_json != null && (
            <JsonBlock title="自定义用量" value={d.units_json} />
          )}
        </>
      )}
    </Dialog>
  )
}

// JsonBlock renders a JSON value pretty-printed.
function JsonBlock({ title, value }: { title: string; value: unknown }) {
  return (
    <div className="mt-4">
      <div className="mb-1 text-xs font-medium text-muted-foreground">{title}</div>
      <pre className="max-h-48 overflow-auto rounded-md bg-muted p-3 text-[11px]">
        {JSON.stringify(value, null, 2)}
      </pre>
    </div>
  )
}

function Row({ label, value }: { label: string; value: React.ReactNode }) {
  return (
    <div className="flex flex-col">
      <dt className="text-xs text-muted-foreground">{label}</dt>
      <dd className="tabular-nums">{value}</dd>
    </div>
  )
}
