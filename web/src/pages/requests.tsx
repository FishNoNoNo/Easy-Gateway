import * as React from 'react'
import { useQuery } from '@tanstack/react-query'
import { useSearchParams } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { Download, Search } from 'lucide-react'
import { PageHeader } from '@/components/page-header'
import { DataTable, type Column } from '@/components/data-table/data-table'
import { StatusBadge } from '@/components/common/status-badge'
import { RefreshButton } from '@/components/common/refresh-button'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { AppDialog as Dialog } from '@/components/app-dialog'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'
import { useAuth } from '@/hooks/auth'
import { useDebouncedCallback } from '@/hooks/use-debounce'
import { api } from '@/lib/endpoints'
import { formatDuration, formatNumber, formatTime, formatUsd } from '@/lib/format'
import type { RequestRow, User } from '@/types/api'

const STATUSES = ['success', 'error', 'pending'] as const

export function RequestsPage() {
  const { auth } = useAuth()
  const { t } = useTranslation(['requests', 'common'])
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
    // Functional form: two debounced boxes can fire before the next render, and
    // each must build on the other's write rather than the pre-typing URL.
    setSP((prev) => {
      const next = new URLSearchParams(prev)
      if (v) next.set(k, v)
      else next.delete(k)
      return next
    }, { replace: true })
    setPage(1)
  }

  // The free-text filters are typed locally and pushed to the URL after a
  // pause. Writing the URL on every keystroke would otherwise navigate and
  // refetch the list per character.
  const urlQ = sp.get('q') ?? ''
  const urlModel = sp.get('model') ?? ''
  const [q, setQ] = React.useState(urlQ)
  const [model, setModel] = React.useState(urlModel)
  // Values this page last pushed; anything else in the URL came from a link or
  // the back button and must replace the drafts, not be overwritten by them.
  const pushed = React.useRef({ q: urlQ, model: urlModel })

  const pushQ = useDebouncedCallback((v: string) => {
    pushed.current.q = v
    setFilter('q', v)
  }, 300)
  const pushModel = useDebouncedCallback((v: string) => {
    pushed.current.model = v
    setFilter('model', v)
  }, 300)

  React.useEffect(() => {
    if (urlQ !== pushed.current.q) {
      pushed.current.q = urlQ
      pushQ.cancel()
      setQ(urlQ)
    }
    if (urlModel !== pushed.current.model) {
      pushed.current.model = urlModel
      pushModel.cancel()
      setModel(urlModel)
    }
  }, [urlQ, urlModel, pushQ, pushModel])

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
    { key: 'time', header: t('columns.time'), cell: (r) => <span className="whitespace-nowrap text-xs">{formatTime(r.created_at)}</span> },
    {
      key: 'model',
      header: t('columns.model'),
      cell: (r) => (
        <div>
          <div className="font-mono text-xs">{r.public_model}</div>
          <div className="text-[10px] text-muted-foreground">{r.provider_id || '—'}</div>
        </div>
      ),
    },
    { key: 'status', header: t('columns.status'), cell: (r) => <StatusBadge status={r.status} /> },
    {
      key: 'tokens',
      header: t('columns.tokens'),
      align: 'right',
      cell: (r) => (
        <div className="tabular-nums text-xs">
          <div>{formatNumber(r.input_tokens)} / {formatNumber(r.output_tokens)}</div>
          {r.cached_tokens > 0 && (
            <div className="text-[10px] text-emerald-600 dark:text-emerald-400">
              {t('columns.cached', { n: formatNumber(r.cached_tokens) })}
            </div>
          )}
        </div>
      ),
    },
    { key: 'cost', header: t('columns.cost'), align: 'right', cell: (r) => <span className="tabular-nums">{formatUsd(r.cost_micros, 6)}</span> },
    {
      key: 'ttfb',
      header: t('columns.ttfb'),
      align: 'right',
      cell: (r) => <span className="tabular-nums text-xs">{r.ttfb_ms ? formatDuration(r.ttfb_ms) : '—'}</span>,
    },
    { key: 'latency', header: t('columns.latency'), align: 'right', cell: (r) => <span className="tabular-nums text-xs">{formatDuration(r.latency_ms)}</span> },
    { key: 'stream', header: t('columns.stream'), align: 'right', cell: (r) => <span className="text-xs">{r.stream ? t('common:units.yes') : t('common:units.no')}</span> },
    {
      key: 'trace',
      header: t('columns.trace'),
      cell: (r) => <span className="block max-w-[140px] truncate font-mono text-[10px] text-muted-foreground">{r.trace_id}</span>,
    },
  ]

  // Export follows the boxes, not the debounced URL, so a click right after
  // typing still exports the visible filters.
  const exportURL = api.exportRequestsURL({
    q: q.trim() || undefined, model: model.trim() || undefined,
    status: filter.status || undefined, user_id: filter.user_id || undefined,
    gateway_key_id: filter.gateway_key_id || undefined,
    provider_id: filter.provider_id || undefined,
    from: filter.from || undefined, to: filter.to || undefined,
  })

  return (
    <div>
      <PageHeader
        title={t('title')}
        description={t('description')}
        actions={
          <>
            <RefreshButton
              pending={requests.isFetching}
              onClick={() => {
                requests.refetch()
                if (isAdmin) users.refetch()
                if (userFilter !== '') keys.refetch()
              }}
            />
            <Button variant="outline" size="sm" asChild={false} onClick={() => (window.location.href = exportURL)}>
              <Download className="mr-1 h-3.5 w-3.5" />
              {t('export')}
            </Button>
          </>
        }
      />

      <div className="mb-4 flex flex-wrap items-center gap-2">
        <div className="relative w-56">
          <Search className="absolute left-2.5 top-2.5 h-3.5 w-3.5 text-muted-foreground" />
          <Input
            value={q}
            onChange={(e) => {
              setQ(e.target.value)
              pushQ(e.target.value)
            }}
            placeholder={t('searchPlaceholder')}
            className="pl-8"
          />
        </div>
        <Input
          value={model}
          onChange={(e) => {
            setModel(e.target.value)
            pushModel(e.target.value)
          }}
          placeholder={t('exactModel')}
          className="w-44"
        />
        <Select value={filter.status || 'all'} onValueChange={(v) => setFilter('status', v === 'all' ? '' : v)}>
          <SelectTrigger className="w-32"><SelectValue placeholder={t('allStatuses')} /></SelectTrigger>
          <SelectContent>
            <SelectItem value="all">{t('allStatuses')}</SelectItem>
            {STATUSES.map((s) => (
              <SelectItem key={s} value={s}>{t(`common:status.${s}`)}</SelectItem>
            ))}
          </SelectContent>
        </Select>
        {isAdmin && (
          <Select
            value={userFilter || 'all'}
            onValueChange={(v) => setUser(v === 'all' ? 'all' : v)}
          >
            <SelectTrigger className="w-52"><SelectValue placeholder={t('allUsers')} /></SelectTrigger>
            <SelectContent>
              <SelectItem value="all">{t('allUsers')}</SelectItem>
              {(users.data?.items ?? []).map((u: User) => (
                <SelectItem key={u.id} value={u.id}>
                  {u.email}
                  {u.id === auth.userID && <span className="text-xs text-muted-foreground">{t('me')}</span>}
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
            <SelectTrigger className="w-52"><SelectValue placeholder={t('allKeys')} /></SelectTrigger>
            <SelectContent>
              <SelectItem value="all">{t('allKeys')}</SelectItem>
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
              aria-label={t('startDate')}
            />
          </TooltipTrigger>
          <TooltipContent>{t('startDate')}</TooltipContent>
        </Tooltip>
        <Tooltip>
          <TooltipTrigger asChild>
            <Input
              type="date"
              value={filter.to}
              onChange={(e) => setFilter('to', e.target.value)}
              className="w-40"
              aria-label={t('endDate')}
            />
          </TooltipTrigger>
          <TooltipContent>{t('endDate')}</TooltipContent>
        </Tooltip>
      </div>

      <DataTable
        columns={columns}
        rows={requests.data?.items ?? []}
        loading={requests.isLoading}
        empty={t('empty')}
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
  const { t } = useTranslation(['requests', 'common'])
  const detail = useQuery({ queryKey: ['request', id], queryFn: () => api.requestDetail(id) })
  const d = detail.data

  return (
    <Dialog open onClose={onClose} title={t('detailTitle', { id })} width={720}>
      {detail.isLoading && <div className="py-8 text-center text-sm text-muted-foreground">{t('common:state.loading')}</div>}
      {detail.isError && <div className="py-8 text-center text-sm text-red-600">{t('common:state.error')}</div>}
      {d && (
        <>
          <dl className="grid grid-cols-2 gap-x-6 gap-y-2 text-sm">
            <Row label={t('detail.trace')} value={<code className="text-xs">{d.trace_id}</code>} />
            <Row label={t('detail.project')} value={d.public_model} />
            <Row label={t('detail.provider')} value={`${d.provider_id || '—'} / ${d.model_id || '—'}`} />
            <Row label={t('detail.key')} value={<code className="text-xs">{d.gateway_key_id || '—'}</code>} />
            <Row label={t('detail.status')} value={<StatusBadge status={d.status} />} />
            <Row label={t('detail.http')} value={d.http_status} />
            <Row label={t('detail.stream')} value={d.stream ? t('common:units.yes') : t('common:units.no')} />
            <Row label={t('detail.retries')} value={d.retry_count} />
            <Row label={t('detail.latency')} value={formatDuration(d.latency_ms)} />
            <Row label={t('detail.ttfb')} value={d.ttfb_ms ? formatDuration(d.ttfb_ms) : '—'} />
            <Row label={t('detail.inputTokens')} value={formatNumber(d.input_tokens)} />
            <Row label={t('detail.outputTokens')} value={formatNumber(d.output_tokens)} />
            <Row label={t('detail.cache')} value={`${formatNumber(d.cached_tokens)} / ${formatNumber(d.cache_write_tokens)}`} />
            <Row label={t('detail.cost')} value={formatUsd(d.cost_micros, 6)} />
            <Row label={t('detail.billing')} value={d.billing_state} />
            <Row label={t('detail.created')} value={formatTime(d.created_at)} />
            <Row label={t('detail.finished')} value={formatTime(d.finished_at)} />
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
                {t('detail.errorBody')}
              </div>
              <pre className="max-h-64 overflow-auto whitespace-pre-wrap break-all rounded-md bg-muted p-3 text-[11px]">
                {d.error_body}
              </pre>
            </div>
          )}
          {d.price_snapshot != null && (
            <JsonBlock title={t('detail.priceSnapshot')} value={d.price_snapshot} />
          )}
          {d.units_json != null && (
            <JsonBlock title={t('detail.units')} value={d.units_json} />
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
