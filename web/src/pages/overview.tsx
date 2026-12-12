import * as React from 'react'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import {
  Activity, Coins, Cpu, DollarSign, Gauge, HardDrive, RefreshCw, RotateCw,
  Timer, Zap,
} from 'lucide-react'
import { PageHeader } from '@/components/page-header'
import { StatCard } from '@/components/common/stat-card'
import { EChart } from '@/components/charts/echart'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { Badge } from '@/components/ui/badge'
import { StatusBadge } from '@/components/common/status-badge'
import { api } from '@/lib/endpoints'
import {
  formatCompact, formatDuration, formatNumber, formatPercent, formatUsd,
} from '@/lib/format'
import type { Overview } from '@/types/api'

type Range = '24h' | '7d' | '30d'
const RANGES: Range[] = ['24h', '7d', '30d']

export function OverviewPage() {
  const { t } = useTranslation(['overview', 'common'])
  const [range, setRange] = React.useState<Range>('24h')
  const { data: raw, isLoading, refetch, isFetching } = useQuery({
    queryKey: ['overview', range],
    queryFn: () => api.overview(range),
  })
  // Empty slices may arrive as null; children can assume arrays.
  const data = raw && {
    ...raw,
    series: raw.series ?? [],
    top_models: raw.top_models ?? [],
    top_failures: raw.top_failures ?? [],
    kinds: raw.kinds ?? [],
    error_scopes: raw.error_scopes ?? [],
    latency: raw.latency ?? [],
    providers: raw.providers ?? [],
    top_users: raw.top_users ?? [],
    breakers: raw.breakers ?? [],
    routing: raw.routing ?? [],
  }

  return (
    <div>
      <PageHeader
        title={t('title')}
        description={t('description')}
        actions={
          <>
            <div className="flex rounded-md border p-0.5">
              {RANGES.map((r) => (
                <Button
                  key={r}
                  size="sm"
                  variant={range === r ? 'secondary' : 'ghost'}
                  onClick={() => setRange(r)}
                >
                  {t(`range.${r}`)}
                </Button>
              ))}
            </div>
            <Button variant="outline" size="sm" onClick={() => refetch()} disabled={isFetching}>
              <RefreshCw className={`h-3.5 w-3.5 ${isFetching ? 'animate-spin' : ''}`} />
              {t('common:action.refresh')}
            </Button>
          </>
        }
      />

      {isLoading || !data ? (
        <div className="grid gap-4 sm:grid-cols-2 xl:grid-cols-4">
          {Array.from({ length: 8 }).map((_, i) => (
            <Skeleton key={i} className="h-28" />
          ))}
        </div>
      ) : (
        <>
          <SummaryCards data={data} />

          <div className="mt-4 grid gap-4 lg:grid-cols-3">
            <Card className="lg:col-span-2">
              <CardHeader>
                <CardTitle>{t('charts.trend')}</CardTitle>
                <CardDescription>
                  {t('charts.trendDesc')} ·{' '}
                  {range === '24h' ? t('byHour') : t('byDay')}
                </CardDescription>
              </CardHeader>
              <CardContent>
                <TrendChart data={data} />
              </CardContent>
            </Card>
            <Card>
              <CardHeader>
                <CardTitle>{t('charts.models')}</CardTitle>
                <CardDescription>{t('charts.modelsDesc')}</CardDescription>
              </CardHeader>
              <CardContent>
                <ModelBarChart data={data} />
              </CardContent>
            </Card>
          </div>

          <div className="mt-4 grid gap-4 lg:grid-cols-3">
            <Card>
              <CardHeader>
                <CardTitle>{t('charts.kinds')}</CardTitle>
                <CardDescription>{t('charts.kindsDesc')}</CardDescription>
              </CardHeader>
              <CardContent>
                <KindDonut data={data} />
              </CardContent>
            </Card>
            <Card>
              <CardHeader>
                <CardTitle>{t('charts.latency')}</CardTitle>
                <CardDescription>{t('charts.latencyDesc')}</CardDescription>
              </CardHeader>
              <CardContent>
                <LatencyChart data={data} />
              </CardContent>
            </Card>
            <Card>
              <CardHeader>
                <CardTitle>{t('charts.errors')}</CardTitle>
                <CardDescription>{t('charts.errorsDesc')}</CardDescription>
              </CardHeader>
              <CardContent>
                <ScopeChart data={data} />
              </CardContent>
            </Card>
          </div>

          <div className="mt-4 grid gap-4 lg:grid-cols-2">
            <TopModelsTable data={data} />
            <ProviderTable data={data} />
          </div>

          <div className="mt-4 grid gap-4 lg:grid-cols-2">
            {data.top_users.length > 0 ? <TopUsersTable data={data} /> : <FailuresCard data={data} />}
            <BreakersCard data={data} />
          </div>
        </>
      )}
    </div>
  )
}

// ---- summary cards ----

function SummaryCards({ data }: { data: Overview }) {
  const { t } = useTranslation(['overview'])
  const s = data.summary
  const per1k = s.requests > 0 ? (s.cost_micros / s.requests) * 1000 : 0
  const retryRate = s.requests > 0 ? s.retried_requests / s.requests : 0

  return (
    <div className="grid gap-4 sm:grid-cols-2 xl:grid-cols-4">
      <StatCard
        label={t('cards.requests')}
        value={formatNumber(s.requests)}
        hint={t('cards.requestsHint', {
          failed: formatNumber(s.failed), pending: formatNumber(s.pending),
        })}
        icon={<Activity className="h-4 w-4" />}
      />
      <StatCard
        label={t('cards.successRate')}
        value={formatPercent(s.success_rate)}
        hint={t('cards.successHint', {
          avg: formatDuration(Math.round(s.avg_latency_ms)),
          max: formatDuration(Math.round(s.max_latency_ms)),
        })}
        icon={<Timer className="h-4 w-4" />}
      />
      <StatCard
        label={t('cards.throughput')}
        value={s.throughput_rps.toFixed(2) + ' rps'}
        hint={t('cards.throughputHint', { rps: s.throughput_rps.toFixed(2) })}
        icon={<Zap className="h-4 w-4" />}
      />
      <StatCard
        label={t('cards.cost')}
        value={formatUsd(s.cost_micros)}
        hint={t('cards.costHint', { per1k: formatUsd(Math.round(per1k), 4) })}
        icon={<DollarSign className="h-4 w-4" />}
      />
      <StatCard
        label={t('cards.tokens')}
        value={formatCompact(s.input_tokens + s.output_tokens)}
        hint={t('cards.tokensHint', {
          input: formatCompact(s.input_tokens), output: formatCompact(s.output_tokens),
        })}
        icon={<Cpu className="h-4 w-4" />}
      />
      <StatCard
        label={t('cards.cache')}
        value={formatPercent(s.cache_hit_rate)}
        hint={t('cards.cacheHint', {
          cached: formatCompact(s.cached_tokens), input: formatCompact(s.input_tokens),
        })}
        icon={<HardDrive className="h-4 w-4" />}
      />
      <StatCard
        label={t('cards.latency')}
        value={s.avg_ttfb_ms > 0 ? formatDuration(Math.round(s.avg_ttfb_ms)) : '—'}
        hint={t('cards.latencyHint', {
          ttfb: s.avg_ttfb_ms > 0 ? formatDuration(Math.round(s.avg_ttfb_ms)) : '—',
          avg: formatDuration(Math.round(s.avg_latency_ms)),
        })}
        icon={<Gauge className="h-4 w-4" />}
      />
      <StatCard
        label={t('cards.retry')}
        value={formatPercent(retryRate)}
        hint={t('cards.retryHint', {
          retried: formatNumber(s.retried_requests), attempts: formatNumber(s.retry_attempts),
        })}
        icon={<RotateCw className="h-4 w-4" />}
      />
    </div>
  )
}

// ---- charts ----

// ECharts paints to a canvas and cannot resolve CSS variables, so the palette
// is read from the document.
function chartColors() {
  const css = getComputedStyle(document.documentElement)
  const read = (n: string, fallback: string) => css.getPropertyValue(n).trim() || fallback
  return {
    primary: read('--chart-1', '#16a34a'),
    info: read('--chart-2', '#0ea5e9'),
    warn: read('--chart-3', '#f59e0b'),
    violet: read('--chart-4', '#8b5cf6'),
    danger: read('--chart-5', '#ef4444'),
    axis: read('--muted-foreground', '#6b7280'),
    line: read('--border', '#e5e7eb'),
  }
}

// palette cycles the chart tokens for categorical series.
function palette(c: ReturnType<typeof chartColors>) {
  return [c.primary, c.info, c.warn, c.violet, c.danger]
}

function TrendChart({ data }: { data: Overview }) {
  const { t } = useTranslation('overview')
  const option = React.useMemo(() => {
    const c = chartColors()
    const axisStyle = {
      axisLabel: { fontSize: 10, color: c.axis },
      axisLine: { lineStyle: { color: c.line } },
      splitLine: { lineStyle: { color: c.line } },
    }
    return {
      tooltip: { trigger: 'axis' as const },
      legend: { right: 0, top: 0, textStyle: { fontSize: 11 }, itemWidth: 12, itemHeight: 8 },
      grid: { left: 8, right: 8, top: 36, bottom: 8, containLabel: true },
      xAxis: {
        type: 'category' as const,
        boundaryGap: false,
        data: data.series.map((s) => s.t.replace('T', ' ').slice(5, 16)),
        ...axisStyle,
      },
      yAxis: [
        { type: 'value' as const, ...axisStyle, splitLine: { lineStyle: { color: c.line } } },
        {
          type: 'value' as const, ...axisStyle, splitLine: { show: false },
        },
      ],
      series: [
        {
          name: t('charts.seriesRequests'),
          type: 'line' as const, smooth: true, showSymbol: false,
          areaStyle: { opacity: 0.12 },
          data: data.series.map((s) => s.count),
          itemStyle: { color: c.primary },
        },
        {
          name: t('charts.seriesErrors'),
          type: 'line' as const, smooth: true, showSymbol: false,
          data: data.series.map((s) => s.error),
          itemStyle: { color: c.danger },
        },
        {
          name: t('charts.seriesCost'),
          type: 'line' as const, smooth: true, showSymbol: false, yAxisIndex: 1,
          data: data.series.map((s) => +(s.cost_micros / 1e6).toFixed(6)),
          itemStyle: { color: c.info },
        },
        {
          name: t('charts.seriesLatency'),
          type: 'line' as const, smooth: true, showSymbol: false, yAxisIndex: 1,
          data: data.series.map((s) => Math.round(s.avg_latency_ms)),
          itemStyle: { color: c.warn },
        },
      ],
    }
  }, [data, t])
  return <EChart option={option} height={300} />
}

function ModelBarChart({ data }: { data: Overview }) {
  const option = React.useMemo(() => {
    const c = chartColors()
    const models = [...data.top_models].reverse() // ECharts draws bottom-up
    return {
      tooltip: { trigger: 'axis' as const, axisPointer: { type: 'shadow' as const } },
      grid: { left: 8, right: 24, top: 8, bottom: 8, containLabel: true },
      xAxis: {
        type: 'value' as const,
        axisLabel: { fontSize: 10, color: c.axis },
        splitLine: { lineStyle: { color: c.line } },
      },
      yAxis: {
        type: 'category' as const,
        data: models.map((m) => m.public_model),
        axisLabel: { fontSize: 10, color: c.axis, width: 120, overflow: 'truncate' as const },
        axisLine: { lineStyle: { color: c.line } },
      },
      series: [
        {
          type: 'bar' as const,
          barMaxWidth: 18,
          itemStyle: { color: c.primary, borderRadius: [0, 4, 4, 0] },
          label: { show: true, position: 'right' as const, fontSize: 10, color: c.axis },
          data: models.map((m) => m.count),
        },
      ],
    }
  }, [data])
  if (data.top_models.length === 0) return <Empty />
  return <EChart option={option} height={300} />
}

function KindDonut({ data }: { data: Overview }) {
  const { t } = useTranslation('overview')
  const option = React.useMemo(() => {
    const c = chartColors()
    const colors = palette(c)
    return {
      tooltip: { trigger: 'item' as const },
      legend: { bottom: 0, left: 'center', textStyle: { fontSize: 10, color: c.axis }, itemWidth: 10, itemHeight: 10 },
      series: [
        {
          type: 'pie' as const,
          radius: ['46%', '70%'],
          center: ['50%', '44%'],
          avoidLabelOverlap: true,
          itemStyle: { borderColor: 'transparent', borderWidth: 2 },
          label: { show: false },
          data: data.kinds.map((k, i) => ({
            name: t(`common:kind.${k.kind}`, { defaultValue: k.kind }),
            value: k.count,
            itemStyle: { color: colors[i % colors.length] },
          })),
        },
      ],
    }
  }, [data, t])
  if (data.kinds.length === 0) return <Empty />
  return <EChart option={option} height={300} />
}

function LatencyChart({ data }: { data: Overview }) {
  const option = React.useMemo(() => {
    const c = chartColors()
    // Label each bucket by its upper bound; the last one is the open tail.
    const labels = data.latency.map((b, i) =>
      b.upper_ms === 0 ? `≥${data.latency[i - 1]?.upper_ms ?? 0}ms` : `<${b.upper_ms}ms`,
    )
    return {
      tooltip: { trigger: 'axis' as const, axisPointer: { type: 'shadow' as const } },
      grid: { left: 8, right: 8, top: 16, bottom: 8, containLabel: true },
      xAxis: {
        type: 'category' as const,
        data: labels,
        axisLabel: { fontSize: 9, color: c.axis, interval: 0, rotate: 0 },
        axisLine: { lineStyle: { color: c.line } },
      },
      yAxis: {
        type: 'value' as const,
        axisLabel: { fontSize: 10, color: c.axis },
        splitLine: { lineStyle: { color: c.line } },
      },
      series: [
        {
          type: 'bar' as const,
          barMaxWidth: 36,
          itemStyle: { color: c.info, borderRadius: [4, 4, 0, 0] },
          data: data.latency.map((b) => b.count),
        },
      ],
    }
  }, [data])
  if (data.latency.length === 0) return <Empty />
  return <EChart option={option} height={300} />
}

function ScopeChart({ data }: { data: Overview }) {
  const { t } = useTranslation('overview')
  const option = React.useMemo(() => {
    const c = chartColors()
    const colors = palette(c)
    return {
      tooltip: { trigger: 'item' as const },
      legend: { bottom: 0, left: 'center', textStyle: { fontSize: 10, color: c.axis }, itemWidth: 10, itemHeight: 10 },
      series: [
        {
          type: 'pie' as const,
          radius: ['46%', '70%'],
          center: ['50%', '44%'],
          label: { show: false },
          itemStyle: { borderColor: 'transparent', borderWidth: 2 },
          data: data.error_scopes.map((s, i) => ({
            name: t(`app:scope.${s.scope || 'unknown'}`, { defaultValue: s.scope || '—' }),
            value: s.count,
            itemStyle: { color: colors[i % colors.length] },
          })),
        },
      ],
    }
  }, [data, t])
  if (data.error_scopes.length === 0) return <Empty text={t('tables.noFailures')} />
  return <EChart option={option} height={300} />
}

// ---- tables ----

function TopModelsTable({ data }: { data: Overview }) {
  const { t } = useTranslation('overview')
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t('tables.topModels')}</CardTitle>
        <CardDescription>{t('tables.topModelsDesc')}</CardDescription>
      </CardHeader>
      <CardContent>
        {data.top_models.length === 0 ? (
          <Empty />
        ) : (
          <table className="w-full text-sm">
            <thead>
              <tr className="border-b text-xs text-muted-foreground">
                <th className="pb-2 text-left font-medium">{t('columns.model')}</th>
                <th className="pb-2 text-right font-medium">{t('columns.requests')}</th>
                <th className="hidden pb-2 text-right font-medium sm:table-cell">{t('columns.tokens')}</th>
                <th className="hidden pb-2 text-right font-medium md:table-cell">{t('columns.latency')}</th>
                <th className="pb-2 text-right font-medium">{t('columns.cost')}</th>
              </tr>
            </thead>
            <tbody className="divide-y">
              {data.top_models.map((m) => (
                <tr key={m.public_model}>
                  <td className="max-w-[10rem] truncate py-2 font-mono text-xs" title={m.public_model}>
                    {m.public_model}
                  </td>
                  <td className="py-2 text-right tabular-nums">{formatNumber(m.count)}</td>
                  <td className="hidden py-2 text-right text-xs tabular-nums text-muted-foreground sm:table-cell">
                    {formatCompact(m.input_tokens)} / {formatCompact(m.output_tokens)}
                  </td>
                  <td className="hidden py-2 text-right text-xs tabular-nums text-muted-foreground md:table-cell">
                    {formatDuration(Math.round(m.avg_latency_ms))}
                  </td>
                  <td className="py-2 text-right tabular-nums">{formatUsd(m.cost_micros, 4)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </CardContent>
    </Card>
  )
}

function ProviderTable({ data }: { data: Overview }) {
  const { t } = useTranslation('overview')
  if (data.providers.length === 0) return null
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t('charts.providers')}</CardTitle>
        <CardDescription>{t('charts.providersDesc')}</CardDescription>
      </CardHeader>
      <CardContent>
        <table className="w-full text-sm">
          <thead>
            <tr className="border-b text-xs text-muted-foreground">
              <th className="pb-2 text-left font-medium">{t('columns.provider')}</th>
              <th className="pb-2 text-right font-medium">{t('columns.requests')}</th>
              <th className="pb-2 text-right font-medium">{t('columns.errors')}</th>
              <th className="hidden pb-2 text-right font-medium sm:table-cell">{t('columns.latency')}</th>
              <th className="pb-2 text-right font-medium">{t('columns.cost')}</th>
            </tr>
          </thead>
          <tbody className="divide-y">
            {data.providers.map((p) => {
              const rate = p.count > 0 ? p.errors / p.count : 0
              return (
                <tr key={p.provider_id}>
                  <td className="max-w-[10rem] truncate py-2 font-mono text-xs" title={p.provider_id}>
                    {p.provider_id}
                  </td>
                  <td className="py-2 text-right tabular-nums">{formatNumber(p.count)}</td>
                  <td className="py-2 text-right tabular-nums">
                    <span className={rate > 0 ? 'text-red-600 dark:text-red-400' : 'text-muted-foreground'}>
                      {formatPercent(rate)}
                    </span>
                  </td>
                  <td className="hidden py-2 text-right text-xs tabular-nums text-muted-foreground sm:table-cell">
                    {formatDuration(Math.round(p.avg_latency_ms))}
                  </td>
                  <td className="py-2 text-right tabular-nums">{formatUsd(p.cost_micros, 4)}</td>
                </tr>
              )
            })}
          </tbody>
        </table>
      </CardContent>
    </Card>
  )
}

function TopUsersTable({ data }: { data: Overview }) {
  const { t } = useTranslation('overview')
  const total = data.summary.requests || 1
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t('tables.users')}</CardTitle>
        <CardDescription>{t('tables.usersDesc')}</CardDescription>
      </CardHeader>
      <CardContent>
        <ul className="divide-y text-sm">
          {data.top_users.map((u) => {
            const share = u.count / total
            return (
              <li key={u.user_id} className="py-2">
                <div className="flex items-center justify-between gap-2">
                  <span className="truncate font-mono text-xs" title={u.user_id}>{u.user_id}</span>
                  <span className="shrink-0 tabular-nums text-muted-foreground">
                    {formatNumber(u.count)} · {formatPercent(share, 0)}
                  </span>
                </div>
                <div className="mt-1 h-1.5 overflow-hidden rounded-full bg-muted">
                  <div
                    className="h-full rounded-full bg-chart-1"
                    style={{ width: `${Math.max(2, Math.min(100, share * 100))}%` }}
                  />
                </div>
              </li>
            )
          })}
        </ul>
      </CardContent>
    </Card>
  )
}

function FailuresCard({ data }: { data: Overview }) {
  const { t } = useTranslation('overview')
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t('tables.failures')}</CardTitle>
        <CardDescription>{t('tables.failuresDesc')}</CardDescription>
      </CardHeader>
      <CardContent>
        {data.top_failures.length === 0 ? (
          <Empty text={t('tables.noFailures')} />
        ) : (
          <ul className="divide-y text-sm">
            {data.top_failures.map((f) => (
              <li key={f.public_model + f.provider_id} className="flex items-center justify-between py-2">
                <div className="min-w-0">
                  <div className="truncate font-medium">{f.public_model}</div>
                  <div className="text-xs text-muted-foreground">
                    {f.provider_id} · {f.error_code || '—'}
                  </div>
                </div>
                <Badge variant="danger" className="tabular-nums">{f.count}</Badge>
              </li>
            ))}
          </ul>
        )}
      </CardContent>
    </Card>
  )
}

function BreakersCard({ data }: { data: Overview }) {
  const { t } = useTranslation('overview')
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t('tables.breakers')}</CardTitle>
        <CardDescription>{t('tables.breakersDesc')}</CardDescription>
      </CardHeader>
      <CardContent>
        {data.breakers.length === 0 ? (
          <Empty text={t('tables.allClosed')} />
        ) : (
          <ul className="divide-y text-sm">
            {data.breakers.map((b) => (
              <li
                key={b.provider_id + b.model_id + b.endpoint}
                className="flex items-center justify-between py-2"
              >
                <div className="min-w-0">
                  <div className="truncate">{b.provider_id} / {b.model_id}</div>
                  <div className="truncate text-xs text-muted-foreground">{b.endpoint}</div>
                </div>
                <div className="flex items-center gap-2">
                  <span className="text-xs text-muted-foreground">{formatPercent(b.failure_rate, 0)}</span>
                  <StatusBadge status={b.state} />
                </div>
              </li>
            ))}
          </ul>
        )}
      </CardContent>
    </Card>
  )
}

function Empty({ text }: { text?: string }) {
  const { t } = useTranslation('common')
  return (
    <div className="grid h-[300px] place-items-center text-center text-sm text-muted-foreground">
      {text ?? t('state.empty')}
    </div>
  )
}
