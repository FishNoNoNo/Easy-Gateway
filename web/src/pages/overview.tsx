import * as React from 'react'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import {
  Activity, Cpu, DollarSign, Gauge, HardDrive, RotateCw,
  Timer, Zap,
} from 'lucide-react'
import { PageHeader } from '@/components/page-header'
import { StatCard } from '@/components/common/stat-card'
import { RefreshButton } from '@/components/common/refresh-button'
import { EChart } from '@/components/charts/echart'
import { useChartPalette, type ChartPalette } from '@/components/charts/theme'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { Badge } from '@/components/ui/badge'
import { StatusBadge } from '@/components/common/status-badge'
import { api } from '@/lib/endpoints'
import {
  formatCompact, formatDuration, formatNumber, formatPercent, formatUsd,
} from '@/lib/format'
import type { Overview, SeriesBucket } from '@/types/api'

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
    heatmap: raw.heatmap ?? [],
    flows: raw.flows ?? [],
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
            <RefreshButton pending={isFetching} onClick={() => refetch()} />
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
                <CardTitle>{t('charts.latency')}</CardTitle>
                <CardDescription>{t('charts.latencyDesc')}</CardDescription>
              </CardHeader>
              <CardContent>
                <LatencyChart data={data} />
              </CardContent>
            </Card>
          </div>

          <div className="mt-4 grid gap-4 lg:grid-cols-3">
            <Card className="lg:col-span-2">
              <CardHeader>
                <CardTitle>{t('charts.tokenFlow')}</CardTitle>
                <CardDescription>{t('charts.tokenFlowDesc')}</CardDescription>
              </CardHeader>
              <CardContent>
                <TokenFlowChart data={data} />
              </CardContent>
            </Card>
            <TokenBreakdown data={data} />
          </div>

          <div className="mt-4">
            <Card>
              <CardHeader>
                <CardTitle>{t('charts.tokenTrend')}</CardTitle>
                <CardDescription>
                  {t('charts.tokenTrendDesc')} ·{' '}
                  {range === '24h' ? t('byHour') : t('byDay')}
                </CardDescription>
              </CardHeader>
              <CardContent>
                <TokenTrendChart data={data} />
              </CardContent>
            </Card>
          </div>

          <div className="mt-4 grid gap-4 lg:grid-cols-3">
            <Card className="lg:col-span-2">
              <CardHeader>
                <CardTitle>{t('charts.heatmap')}</CardTitle>
                <CardDescription>{t('charts.heatmapDesc')}</CardDescription>
              </CardHeader>
              <CardContent>
                <ActivityHeatmap data={data} />
              </CardContent>
            </Card>
            <Card>
              <CardHeader>
                <CardTitle>{t('charts.kinds')}</CardTitle>
                <CardDescription>{t('charts.kindsDesc')}</CardDescription>
              </CardHeader>
              <CardContent>
                <KindDonut data={data} />
              </CardContent>
            </Card>
          </div>

          <div className="mt-4 grid gap-4 lg:grid-cols-2">
            <Card>
              <CardHeader>
                <CardTitle>{t('charts.models')}</CardTitle>
                <CardDescription>{t('charts.modelsDesc')}</CardDescription>
              </CardHeader>
              <CardContent>
                <ModelStackedChart data={data} />
              </CardContent>
            </Card>
            <Card>
              <CardHeader>
                <CardTitle>{t('charts.modelScatter')}</CardTitle>
                <CardDescription>{t('charts.modelScatterDesc')}</CardDescription>
              </CardHeader>
              <CardContent>
                <ModelScatterChart data={data} />
              </CardContent>
            </Card>
          </div>

          {data.flows.length > 0 && (
            <div className="mt-4 grid gap-4 lg:grid-cols-3">
              <Card className="lg:col-span-2">
                <CardHeader>
                  <CardTitle>{t('charts.flows')}</CardTitle>
                  <CardDescription>{t('charts.flowsDesc')}</CardDescription>
                </CardHeader>
                <CardContent>
                  <FlowSankey data={data} />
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
          )}

          <div className="mt-4 grid gap-4 lg:grid-cols-2">
            <Card>
              <CardHeader>
                <CardTitle>{t('charts.providers')}</CardTitle>
                <CardDescription>{t('charts.providersDesc')}</CardDescription>
              </CardHeader>
              <CardContent>
                <ProviderHealthChart data={data} />
              </CardContent>
            </Card>
            <Card>
              <CardHeader>
                <CardTitle>{t('charts.costShare')}</CardTitle>
                <CardDescription>{t('charts.costShareDesc')}</CardDescription>
              </CardHeader>
              <CardContent>
                <ModelCostTreemap data={data} />
              </CardContent>
            </Card>
          </div>

          <div className="mt-4 grid gap-4 lg:grid-cols-2">
            {data.top_users.length > 0 ? <TopUsersTable data={data} /> : <FailuresCard data={data} />}
            <BreakersCard data={data} />
          </div>

          <div className="mt-4 grid gap-4 lg:grid-cols-2">
            <TopModelsTable data={data} />
            <ProviderTable data={data} />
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

// ---- shared option helpers ----

function axisStyle(c: ChartPalette) {
  return {
    axisLabel: { fontSize: 10, color: c.axis },
    axisLine: { lineStyle: { color: c.line } },
    axisTick: { show: false },
  }
}

function splitLine(c: ChartPalette) {
  return { lineStyle: { color: c.line } }
}

function shortTime(t: string) {
  return t.replace('T', ' ').slice(5, 16)
}

// tokenParts builds the five-part token decomposition for one bucket.
function tokenParts(b: SeriesBucket) {
  const fresh = Math.max(0, b.input_tokens - b.cached_tokens - b.cache_write_tokens)
  const visibleOut = Math.max(0, b.output_tokens - b.reasoning_tokens)
  return {
    freshInput: fresh,
    cacheRead: b.cached_tokens,
    cacheWrite: b.cache_write_tokens,
    output: visibleOut,
    reasoning: b.reasoning_tokens,
  }
}

// ---- token flow sankey ----

// TokenFlowChart shows where the total token volume goes: total → the two
// input/output groups → the five named parts. Link width is token count, so
// the cache and reasoning shares are visible as ribbon thickness rather than
// as numbers in a table.
function TokenFlowChart({ data }: { data: Overview }) {
  const { t } = useTranslation('overview')
  const c = useChartPalette()
  const s = data.summary
  const total = s.input_tokens + s.output_tokens
  const fresh = Math.max(0, s.input_tokens - s.cached_tokens - s.cache_write_tokens)
  const visibleOut = Math.max(0, s.output_tokens - s.reasoning_tokens)

  const option = React.useMemo(() => {
    const nodes = [
      { name: t('cards.tokenBreakdown.total'), itemStyle: { color: c.axis } },
      { name: t('cards.tokenBreakdown.inputGroup'), itemStyle: { color: c.primary } },
      { name: t('cards.tokenBreakdown.outputGroup'), itemStyle: { color: c.info } },
      { name: t('cards.tokenBreakdown.input'), itemStyle: { color: c.tokens['--token-input'] } },
      { name: t('cards.tokenBreakdown.cacheRead'), itemStyle: { color: c.tokens['--token-cache-read'] } },
      { name: t('cards.tokenBreakdown.cacheWrite'), itemStyle: { color: c.tokens['--token-cache-write'] } },
      { name: t('cards.tokenBreakdown.output'), itemStyle: { color: c.tokens['--token-output'] } },
      { name: t('cards.tokenBreakdown.reasoning'), itemStyle: { color: c.tokens['--token-reasoning'] } },
    ]
    const totalName = nodes[0].name
    const inputName = nodes[1].name
    const outputName = nodes[2].name
    const links = [
      { source: totalName, target: inputName, value: s.input_tokens },
      { source: totalName, target: outputName, value: s.output_tokens },
      { source: inputName, target: nodes[3].name, value: fresh },
      { source: inputName, target: nodes[4].name, value: s.cached_tokens },
      { source: inputName, target: nodes[5].name, value: s.cache_write_tokens },
      { source: outputName, target: nodes[6].name, value: visibleOut },
      { source: outputName, target: nodes[7].name, value: s.reasoning_tokens },
    ].filter((l) => l.value > 0)
    return {
      tooltip: {
        trigger: 'item' as const,
        formatter: (p: unknown) => {
          const d = p as { dataType?: string; name?: string; value?: number; data?: { source?: string; target?: string } }
          if (d.dataType === 'edge' && d.data) {
            return `${d.data.source} → ${d.data.target}<br/><b>${formatNumber(d.value ?? 0)}</b> (${formatPercent((d.value ?? 0) / (total || 1))})`
          }
          return `${d.name ?? ''}<br/><b>${formatNumber(d.value ?? 0)}</b>`
        },
      },
      series: [
        {
          type: 'sankey' as const,
          left: 8, right: 130, top: 8, bottom: 8,
          nodeWidth: 12,
          nodeGap: 10,
          layoutIterations: 32,
          emphasis: { focus: 'adjacency' as const },
          label: { fontSize: 11, color: c.axis },
          lineStyle: { color: 'gradient' as const, curveness: 0.5, opacity: 0.32 },
          data: nodes,
          links,
        },
      ],
    }
  }, [data, t, c, fresh, visibleOut])

  if (total === 0) return <Empty text={t('cards.tokenBreakdown.noTokens')} />
  return <EChart option={option} height={260} />
}

// ---- token breakdown list ----

// TokenBreakdown is the legend/table view of the token-flow chart: every part
// keeps its own figure and share even where a ribbon is too thin to read.
function TokenBreakdown({ data }: { data: Overview }) {
  const { t } = useTranslation('overview')
  const c = useChartPalette()
  const s = data.summary
  const total = s.input_tokens + s.output_tokens
  const share = (n: number) => (total > 0 ? n / total : 0)

  const groups = React.useMemo(() => {
    const freshInput = Math.max(0, s.input_tokens - s.cached_tokens - s.cache_write_tokens)
    const visibleOutput = Math.max(0, s.output_tokens - s.reasoning_tokens)
    return [
      {
        key: 'input',
        label: t('cards.tokenBreakdown.inputGroup'),
        total: s.input_tokens,
        parts: [
          {
            key: 'input', color: c.tokens['--token-input'], value: freshInput,
            label: t('cards.tokenBreakdown.input'), hint: t('cards.tokenBreakdown.inputHint'),
          },
          {
            key: 'cacheRead', color: c.tokens['--token-cache-read'], value: s.cached_tokens,
            label: t('cards.tokenBreakdown.cacheRead'), hint: t('cards.tokenBreakdown.cacheReadHint'),
          },
          {
            key: 'cacheWrite', color: c.tokens['--token-cache-write'], value: s.cache_write_tokens,
            label: t('cards.tokenBreakdown.cacheWrite'), hint: t('cards.tokenBreakdown.cacheWriteHint'),
          },
        ],
      },
      {
        key: 'output',
        label: t('cards.tokenBreakdown.outputGroup'),
        total: s.output_tokens,
        parts: [
          {
            key: 'output', color: c.tokens['--token-output'], value: visibleOutput,
            label: t('cards.tokenBreakdown.output'), hint: t('cards.tokenBreakdown.outputHint'),
          },
          {
            key: 'reasoning', color: c.tokens['--token-reasoning'], value: s.reasoning_tokens,
            label: t('cards.tokenBreakdown.reasoning'), hint: t('cards.tokenBreakdown.reasoningHint'),
          },
        ],
      },
    ]
  }, [s, t, c])

  return (
    <Card>
      <CardHeader>
        <CardTitle>{t('cards.tokenBreakdown.title')}</CardTitle>
        <CardDescription>{t('cards.tokenBreakdown.description')}</CardDescription>
      </CardHeader>
      <CardContent>
        {total === 0 ? (
          <div className="py-8 text-center text-sm text-muted-foreground">
            {t('cards.tokenBreakdown.noTokens')}
          </div>
        ) : (
          <div>
            <div className="text-xs font-medium text-muted-foreground">{t('cards.tokenBreakdown.total')}</div>
            <div className="mt-1 text-3xl font-semibold tracking-tight">{formatCompact(total)}</div>
            <div className="mt-1 text-xs tabular-nums text-muted-foreground">
              {t('cards.tokenBreakdown.inOut', {
                input: formatCompact(s.input_tokens), output: formatCompact(s.output_tokens),
              })}
            </div>
            <div className="mt-4 divide-y">
              {groups.map((g) => (
                <div key={g.key} className="py-2">
                  <div className="flex items-center justify-between gap-3 pb-1 text-xs font-medium text-muted-foreground">
                    <span>{g.label}</span>
                    <span className="tabular-nums">
                      {formatNumber(g.total)} · {formatPercent(share(g.total))}
                    </span>
                  </div>
                  <ul className="text-sm">
                    {g.parts.map((p) => (
                      <li key={p.key} className="flex items-center justify-between gap-3 py-1.5">
                        <div className="flex min-w-0 items-center gap-2">
                          <span
                            className="h-2.5 w-2.5 shrink-0 rounded-full"
                            style={{ backgroundColor: p.color }}
                          />
                          <div className="min-w-0">
                            <div className="truncate">{p.label}</div>
                            <div className="text-xs text-muted-foreground">{p.hint}</div>
                          </div>
                        </div>
                        <div className="shrink-0 text-right tabular-nums">
                          <div>{formatNumber(p.value)}</div>
                          <div className="text-xs text-muted-foreground">{formatPercent(share(p.value))}</div>
                        </div>
                      </li>
                    ))}
                  </ul>
                </div>
              ))}
            </div>
          </div>
        )}
      </CardContent>
    </Card>
  )
}

// ---- trend ----

// TrendChart stacks success and failure requests per bucket and overlays cost
// on its own chart. Two y-scales are never mixed on one axis pair; cost is a
// separate line panel so latency/throughput never share a scale with money.
function TrendChart({ data }: { data: Overview }) {
  const { t } = useTranslation('overview')
  const c = useChartPalette()
  const option = React.useMemo(() => ({
    tooltip: {
      trigger: 'axis' as const,
      axisPointer: { type: 'shadow' as const },
    },
    legend: { right: 0, top: 0, textStyle: { fontSize: 11, color: c.axis }, itemWidth: 12, itemHeight: 8 },
    grid: [
      { left: 8, right: 16, top: 30, height: '46%', containLabel: true },
      { left: 8, right: 16, top: '70%', bottom: 8, containLabel: true },
    ],
    xAxis: [
      {
        type: 'category' as const,
        gridIndex: 0,
        data: data.series.map((s) => shortTime(s.t)),
        ...axisStyle(c),
        axisLabel: { show: false },
      },
      {
        type: 'category' as const,
        gridIndex: 1,
        data: data.series.map((s) => shortTime(s.t)),
        ...axisStyle(c),
      },
    ],
    yAxis: [
      {
        type: 'value' as const, gridIndex: 0,
        axisLabel: { fontSize: 10, color: c.axis, formatter: (v: number) => formatCompact(v) },
        splitLine: splitLine(c),
      },
      {
        type: 'value' as const, gridIndex: 1,
        axisLabel: { fontSize: 10, color: c.axis, formatter: (v: number) => formatUsd(Math.round(v * 1e6)) },
        splitLine: splitLine(c),
      },
    ],
    series: [
      {
        name: t('charts.seriesSuccess'),
        type: 'bar' as const,
        stack: 'req',
        barMaxWidth: 18,
        itemStyle: { color: c.good },
        emphasis: { focus: 'series' as const },
        data: data.series.map((s) => s.count - s.error),
      },
      {
        name: t('charts.seriesErrors'),
        type: 'bar' as const,
        stack: 'req',
        barMaxWidth: 18,
        itemStyle: { color: c.danger, borderRadius: [3, 3, 0, 0] },
        emphasis: { focus: 'series' as const },
        data: data.series.map((s) => s.error),
      },
      {
        name: t('charts.seriesCost'),
        type: 'line' as const,
        xAxisIndex: 1, yAxisIndex: 1,
        smooth: true, showSymbol: false,
        lineStyle: { width: 2, color: c.primary },
        itemStyle: { color: c.primary },
        areaStyle: { color: c.primary, opacity: 0.1 },
        data: data.series.map((s) => +(s.cost_micros / 1e6).toFixed(6)),
      },
    ],
  }), [data, t, c])
  if (data.series.length === 0) return <Empty />
  return <EChart option={option} height={340} />
}

// ---- token trend ----

// TokenTrendChart stacks the same five parts per bucket. Input and output
// share one y-axis (tokens); switching to share mode shows the mix as 100%.
function TokenTrendChart({ data }: { data: Overview }) {
  const { t } = useTranslation('overview')
  const c = useChartPalette()
  const [mode, setMode] = React.useState<'abs' | 'share'>('abs')

  const option = React.useMemo(() => {
    const parts = [
      { key: 'input', label: t('cards.tokenBreakdown.input'), color: c.tokens['--token-input'], pick: (p: ReturnType<typeof tokenParts>) => p.freshInput },
      { key: 'cacheRead', label: t('cards.tokenBreakdown.cacheRead'), color: c.tokens['--token-cache-read'], pick: (p: ReturnType<typeof tokenParts>) => p.cacheRead },
      { key: 'cacheWrite', label: t('cards.tokenBreakdown.cacheWrite'), color: c.tokens['--token-cache-write'], pick: (p: ReturnType<typeof tokenParts>) => p.cacheWrite },
      { key: 'output', label: t('cards.tokenBreakdown.output'), color: c.tokens['--token-output'], pick: (p: ReturnType<typeof tokenParts>) => p.output },
      { key: 'reasoning', label: t('cards.tokenBreakdown.reasoning'), color: c.tokens['--token-reasoning'], pick: (p: ReturnType<typeof tokenParts>) => p.reasoning },
    ]
    const partsByBucket = data.series.map(tokenParts)
    const shareMode = mode === 'share'
    return {
      tooltip: {
        trigger: 'axis' as const,
        axisPointer: { type: 'shadow' as const },
        valueFormatter: (v: number) => (shareMode ? formatPercent(v) : formatNumber(v)),
      },
      legend: { right: 0, top: 0, textStyle: { fontSize: 11, color: c.axis }, itemWidth: 12, itemHeight: 8 },
      grid: { left: 8, right: 16, top: 36, bottom: 8, containLabel: true },
      xAxis: {
        type: 'category' as const,
        data: data.series.map((b) => shortTime(b.t)),
        ...axisStyle(c),
      },
      yAxis: {
        type: 'value' as const, max: shareMode ? 1 : undefined,
        axisLabel: {
          fontSize: 10, color: c.axis,
          formatter: (v: number) => (shareMode ? formatPercent(v, 0) : formatCompact(v)),
        },
        splitLine: splitLine(c),
      },
      series: parts.map((p) => {
        const raw = partsByBucket.map(p.pick)
        const values = shareMode
          ? raw.map((v, i) => {
              const total = parts.reduce((n, q) => n + q.pick(partsByBucket[i]), 0)
              return total > 0 ? v / total : 0
            })
          : raw
        return {
          name: p.label,
          type: 'bar' as const,
          stack: 'tokens',
          barMaxWidth: 18,
          itemStyle: { color: p.color, borderColor: 'transparent', borderWidth: 0 },
          emphasis: { focus: 'series' as const },
          data: values,
        }
      }),
    }
  }, [data, t, c, mode])

  if (data.series.length === 0) return <Empty />
  return (
    <div>
      <div className="mb-1 flex justify-end gap-1">
        {(['abs', 'share'] as const).map((m) => (
          <Button
            key={m}
            size="sm"
            variant={mode === m ? 'secondary' : 'ghost'}
            className="h-7 px-2 text-xs"
            onClick={() => setMode(m)}
          >
            {t(`charts.tokenTrendMode.${m}`)}
          </Button>
        ))}
      </div>
      <EChart option={option} height={300} />
    </div>
  )
}

// ---- model mix ----

// ModelStackedChart is one horizontal track per top model. Each row is a
// single bar whose segments split the chosen measure: count is one solid bar,
// tokens split into fresh input / cache read / cache write / output / reasoning,
// and cost stays one solid bar with its own formatting. Segments keep their
// token colour everywhere, so the same part reads the same across charts.
function ModelStackedChart({ data }: { data: Overview }) {
  const { t } = useTranslation('overview')
  const c = useChartPalette()
  const [metric, setMetric] = React.useState<'count' | 'tokens' | 'cost'>('count')

  const option = React.useMemo(() => {
    const models = data.top_models
    const labels = models.map((m) => m.public_model)
    const isTokens = metric === 'tokens'
    const valueOf = (m: typeof models[number]) => {
      if (metric === 'count') return m.count
      if (metric === 'cost') return +(m.cost_micros / 1e6).toFixed(6)
      return m.input_tokens + m.output_tokens
    }
    const fmt = (v: number) => (metric === 'cost' ? formatUsd(Math.round(v * 1e6)) : formatCompact(v))

    // In tokens mode each part is its own stacked series; in the other modes a
    // single series carries the model's total.
    const parts = isTokens
      ? [
          { key: 'input', label: t('cards.tokenBreakdown.input'), color: c.tokens['--token-input'], pick: (m: typeof models[number]) => Math.max(0, m.input_tokens - m.cached_tokens - m.cache_write_tokens) },
          { key: 'cacheRead', label: t('cards.tokenBreakdown.cacheRead'), color: c.tokens['--token-cache-read'], pick: (m: typeof models[number]) => m.cached_tokens },
          { key: 'cacheWrite', label: t('cards.tokenBreakdown.cacheWrite'), color: c.tokens['--token-cache-write'], pick: (m: typeof models[number]) => m.cache_write_tokens },
          { key: 'output', label: t('cards.tokenBreakdown.output'), color: c.tokens['--token-output'], pick: (m: typeof models[number]) => Math.max(0, m.output_tokens - m.reasoning_tokens) },
          { key: 'reasoning', label: t('cards.tokenBreakdown.reasoning'), color: c.tokens['--token-reasoning'], pick: (m: typeof models[number]) => m.reasoning_tokens },
        ]
      : [
          {
            key: 'total', label: t(`charts.modelMetric.${metric}`),
            color: c.primary, pick: valueOf,
          },
        ]
    const lastPart = [...parts].reverse().find((p) => models.some((m) => p.pick(m) > 0))

    return {
      tooltip: { trigger: 'axis' as const, axisPointer: { type: 'shadow' as const }, valueFormatter: fmt },
      legend: isTokens
        ? { right: 0, top: 0, textStyle: { fontSize: 11, color: c.axis }, itemWidth: 12, itemHeight: 8 }
        : { show: false },
      grid: { left: 8, right: 28, top: isTokens ? 28 : 8, bottom: 8, containLabel: true },
      xAxis: {
        type: 'value' as const,
        axisLabel: { fontSize: 10, color: c.axis, formatter: fmt },
        splitLine: splitLine(c),
      },
      yAxis: {
        type: 'category' as const, inverse: true, data: labels,
        axisLabel: { fontSize: 10, color: c.axis, width: 110, overflow: 'truncate' as const },
        axisLine: { lineStyle: { color: c.line } }, axisTick: { show: false },
      },
      series: parts.map((p) => ({
        name: p.label,
        type: 'bar' as const,
        stack: 'models',
        barMaxWidth: 16,
        itemStyle: {
          color: p.color,
          borderRadius: p.key === lastPart?.key ? [0, 4, 4, 0] : undefined,
        },
        emphasis: { focus: 'series' as const },
        data: models.map((m) => p.pick(m)),
      })),
    }
  }, [data, t, c, metric])

  if (data.top_models.length === 0) return <Empty />
  return (
    <div>
      <div className="mb-1 flex justify-end gap-1">
        {(['count', 'tokens', 'cost'] as const).map((m) => (
          <Button
            key={m}
            size="sm"
            variant={metric === m ? 'secondary' : 'ghost'}
            className="h-7 px-2 text-xs"
            onClick={() => setMetric(m)}
          >
            {t(`charts.modelMetric.${m}`)}
          </Button>
        ))}
      </div>
      <EChart option={option} height={300} />
    </div>
  )
}

// ---- model scatter ----

// ModelScatterChart puts latency on x and error rate on y, so slow-and-flaky
// models stand out top-right; bubble size is request volume.
function ModelScatterChart({ data }: { data: Overview }) {
  const { t } = useTranslation('overview')
  const c = useChartPalette()
  const option = React.useMemo(() => {
    const maxCount = Math.max(1, ...data.top_models.map((m) => m.count))
    return {
      tooltip: {
        trigger: 'item' as const,
        formatter: (p: unknown) => {
          const d = (p as { data: { name: string; value: [number, number, number]; model: typeof data.top_models[number] } }).data
          const m = d.model
          return `<b>${d.name}</b><br/>${t('columns.latency')}: ${formatDuration(Math.round(m.avg_latency_ms))}` +
            `<br/>${t('charts.errorRate')}: ${formatPercent(m.count > 0 ? m.errors / m.count : 0)}` +
            `<br/>${t('columns.requests')}: ${formatNumber(m.count)}` +
            `<br/>${t('columns.cost')}: ${formatUsd(m.cost_micros, 4)}`
        },
      },
      grid: { left: 8, right: 24, top: 16, bottom: 28, containLabel: true },
      xAxis: {
        type: 'value' as const, name: t('columns.latency'), nameLocation: 'middle' as const, nameGap: 22,
        nameTextStyle: { fontSize: 10, color: c.axis },
        axisLabel: { fontSize: 10, color: c.axis, formatter: (v: number) => formatDuration(Math.round(v)) },
        splitLine: splitLine(c),
      },
      yAxis: {
        type: 'value' as const, name: t('charts.errorRate'), nameLocation: 'middle' as const, nameGap: 34,
        nameTextStyle: { fontSize: 10, color: c.axis },
        axisLabel: { fontSize: 10, color: c.axis, formatter: (v: number) => formatPercent(v, 0) },
        splitLine: splitLine(c),
      },
      series: [
        {
          type: 'scatter' as const,
          symbolSize: (val: number[]) => 10 + (val[2] / maxCount) * 26,
          itemStyle: { color: c.primary, opacity: 0.72, borderColor: c.line, borderWidth: 1 },
          emphasis: { itemStyle: { opacity: 1 } },
          label: {
            show: true, position: 'top' as const, fontSize: 9, color: c.axis,
            formatter: (p: { name: string }) => p.name.length > 14 ? p.name.slice(0, 13) + '…' : p.name,
          },
          // Bubbles cluster in the slow corner; letting ECharts drop a label
          // that would collide keeps the plot readable instead of overprinted.
          labelLayout: { hideOverlap: true },
          data: data.top_models.map((m) => ({
            name: m.public_model,
            value: [Math.round(m.avg_latency_ms), m.count > 0 ? m.errors / m.count : 0, m.count],
            model: m,
          })),
        },
      ],
    }
  }, [data, t, c])
  if (data.top_models.length === 0) return <Empty />
  return <EChart option={option} height={300} />
}

// ---- activity heatmap ----

const WEEKDAYS = ['Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat', 'Sun']

// ActivityHeatmap is weekday (rows) × hour (columns), counting requests over
// the backend's fixed 30-day window. One hue, light→dark.
function ActivityHeatmap({ data }: { data: Overview }) {
  const { t } = useTranslation('overview')
  const c = useChartPalette()
  const option = React.useMemo(() => {
    const cells: Array<[number, number, number]> = []
    let max = 0
    for (const cell of data.heatmap) {
      // Convert Go's 0=Sunday weekday to Monday-first rows for display.
      const row = (cell.weekday + 6) % 7
      cells.push([cell.hour, row, cell.count])
      if (cell.count > max) max = cell.count
    }
    return {
      tooltip: {
        trigger: 'item' as const,
        formatter: (p: unknown) => {
          const d = (p as { value: [number, number, number] }).value
          return `${WEEKDAYS[d[1]]} ${String(d[0]).padStart(2, '0')}:00 UTC<br/><b>${formatNumber(d[2])}</b> ${t('columns.requests')}`
        },
      },
      // Room for the hour labels plus the horizontal colour ramp beneath them.
      grid: { left: 34, right: 12, top: 8, bottom: 64, containLabel: true },
      xAxis: {
        type: 'category' as const,
        data: Array.from({ length: 24 }, (_, h) => String(h).padStart(2, '0')),
        // Every third hour keeps the labels legible at 24 columns; the tooltip
        // still names the exact hour of any cell.
        axisLabel: { fontSize: 9, color: c.axis, interval: 2 },
        axisLine: { show: false },
        axisTick: { show: false },
        splitArea: { show: false },
      },
      yAxis: {
        type: 'category' as const,
        inverse: true,
        data: WEEKDAYS,
        axisLabel: { fontSize: 10, color: c.axis },
        axisLine: { show: false },
        axisTick: { show: false },
      },
      visualMap: {
        min: 0, max: Math.max(1, max),
        calculable: false,
        orient: 'horizontal' as const,
        left: 'center', bottom: 4,
        // ECharts itemWidth is the bar's short side and itemHeight its long
        // side even when horizontal: the group is rotated, so the long side
        // becomes the horizontal length and itemWidth the thickness.
        itemWidth: 12, itemHeight: 160,
        inRange: { color: c.heat },
        textStyle: { fontSize: 10, color: c.axis },
      },
      series: [
        {
          type: 'heatmap' as const,
          data: cells,
          itemStyle: { borderColor: 'transparent', borderWidth: 2, borderRadius: 3 },
          emphasis: { itemStyle: { borderColor: c.axis, borderWidth: 1 } },
          progressive: 0,
        },
      ],
    }
  }, [data, t, c])
  if (data.heatmap.length === 0) return <Empty />
  return <EChart option={option} height={240} />
}

// ---- donuts ----

function KindDonut({ data }: { data: Overview }) {
  const { t } = useTranslation('overview')
  const c = useChartPalette()
  const option = React.useMemo(() => ({
    tooltip: { trigger: 'item' as const, valueFormatter: (v: number) => formatNumber(v) },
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
          itemStyle: { color: c.slots[i % c.slots.length] },
        })),
      },
    ],
  }), [data, t, c])
  if (data.kinds.length === 0) return <Empty />
  const total = data.kinds.reduce((n, k) => n + k.count, 0)
  return (
    <div className="relative">
      <EChart option={option} height={300} />
      {/* Total in the ring's hole: a plain DOM overlay keeps it crisp and
          avoids a dummy zero-radius series ECharts would render oddly. */}
      <div className="pointer-events-none absolute left-1/2 top-[44%] -translate-x-1/2 -translate-y-1/2 text-center">
        <div className="text-lg font-semibold tabular-nums">{formatCompact(total)}</div>
        <div className="text-[10px] text-muted-foreground">{t('columns.requests')}</div>
      </div>
    </div>
  )
}

// ---- latency histogram ----

function LatencyChart({ data }: { data: Overview }) {
  const { t } = useTranslation('overview')
  const c = useChartPalette()
  const option = React.useMemo(() => {
    const labels = data.latency.map((b, i) =>
      b.upper_ms === 0 ? `≥${data.latency[i - 1]?.upper_ms ?? 0}ms` : `<${b.upper_ms}ms`,
    )
    // Semantic colour by band: fast buckets green, tail red.
    const colors = [c.good, c.good, c.info, c.warn, c.warn, c.danger]
    return {
      tooltip: {
        trigger: 'axis' as const,
        axisPointer: { type: 'shadow' as const },
        valueFormatter: (v: number) => formatNumber(v) + ' ' + t('columns.requests'),
      },
      grid: { left: 8, right: 8, top: 16, bottom: 8, containLabel: true },
      xAxis: {
        type: 'category' as const,
        data: labels,
        axisLabel: { fontSize: 9, color: c.axis, interval: 0 },
        axisLine: { lineStyle: { color: c.line } },
      },
      yAxis: {
        type: 'value' as const,
        axisLabel: { fontSize: 10, color: c.axis, formatter: (v: number) => formatCompact(v) },
        splitLine: splitLine(c),
      },
      series: [
        {
          type: 'bar' as const,
          barMaxWidth: 36,
          itemStyle: {
            borderRadius: [4, 4, 0, 0],
            color: (p: { dataIndex: number }) => colors[Math.min(p.dataIndex, colors.length - 1)],
          },
          data: data.latency.map((b) => b.count),
        },
      ],
    }
  }, [data, t, c])
  if (data.latency.length === 0) return <Empty />
  return <EChart option={option} height={340} />
}

// ---- flows sankey ----

// FlowSankey is user → model → provider. The top few names on each layer
// stay individual; the tail folds into one "Other" node so the diagram stays
// readable. Edge width is the request count. Admin-only data: `flows` is empty
// for a scoped non-admin, so the card is simply not rendered.
function FlowSankey({ data }: { data: Overview }) {
  const { t } = useTranslation('overview')
  const c = useChartPalette()
  const option = React.useMemo(() => {
    const flows = [...data.flows].sort((a, b) => b.count - a.count)
    const other = t('charts.other')
    // The top N names on a layer, in first-seen order (flows are already
    // sorted by count). Once N are chosen, every remaining name folds into
    // one "Other" node.
    const topOf = (pick: (f: (typeof flows)[number]) => string, n: number) => {
      const out = new Set<string>()
      for (const f of flows) {
        const key = pick(f)
        if (out.has(key)) continue
        if (out.size >= n) break
        out.add(key)
      }
      return out
    }
    const topUsers = topOf((f) => f.user_id || '—', 5)
    const topModels = topOf((f) => f.public_model, 5)
    const topProviders = topOf((f) => f.provider_id, 5)

    // Node ids carry their layer so a user, model and provider that share a
    // name never collide in the sankey's global name space.
    const idOf = (layer: 'u' | 'm' | 'p', name: string) => `${layer}:${name}`
    const layerOf = (id: string) => id.slice(0, 1)
    const nameOf = (id: string) => id.slice(2)

    const linkMap = new Map<string, number>()
    const nodeIds = new Set<string>()
    const addLink = (a: string, b: string, v: number) => {
      linkMap.set(`${a}|${b}`, (linkMap.get(`${a}|${b}`) ?? 0) + v)
      nodeIds.add(a); nodeIds.add(b)
    }
    for (const f of flows) {
      const u = f.user_id || '—'
      const m = topModels.has(f.public_model) ? f.public_model : other
      const p = topProviders.has(f.provider_id) ? f.provider_id : other
      addLink(idOf('u', topUsers.has(u) ? u : other), idOf('m', m), f.count)
      addLink(idOf('m', m), idOf('p', p), f.count)
    }

    const nodes = [...nodeIds].map((id) => {
      const layer = layerOf(id)
      const base = layer === 'u' ? c.slots[0] : layer === 'm' ? c.slots[1] : c.slots[2]
      return {
        name: id,
        itemStyle: { color: base, opacity: nameOf(id) === other ? 0.45 : 1 },
        label: { formatter: nameOf(id) },
      }
    })
    const links = [...linkMap.entries()].map(([k, v]) => {
      const [a, b] = k.split('|')
      return { source: a, target: b, value: v }
    })

    return {
      tooltip: {
        trigger: 'item' as const,
        formatter: (p: unknown) => {
          const d = p as { dataType?: string; name?: string; value?: number; data?: { source?: string; target?: string } }
          if (d.dataType === 'edge' && d.data) {
            return `${nameOf(d.data.source ?? '')} → ${nameOf(d.data.target ?? '')}<br/>` +
              `<b>${formatNumber(d.value ?? 0)}</b> ${t('columns.requests')}`
          }
          return `${nameOf(d.name ?? '')}<br/><b>${formatNumber(d.value ?? 0)}</b> ${t('columns.requests')}`
        },
      },
      series: [
        {
          type: 'sankey' as const,
          // Leave room on the left for the first layer's labels and on the
          // right for the last layer's, so names are not clipped by the canvas.
          left: 130, right: 140, top: 12, bottom: 12,
          nodeWidth: 10,
          nodeGap: 8,
          layoutIterations: 32,
          emphasis: { focus: 'adjacency' as const },
          label: { fontSize: 10, color: c.axis },
          lineStyle: { color: 'gradient' as const, curveness: 0.5, opacity: 0.3 },
          data: nodes,
          links,
        },
      ],
    }
  }, [data, t, c])
  if (data.flows.length === 0) return <Empty />
  return <EChart option={option} height={340} />
}

// ---- error scopes ----

function ScopeChart({ data }: { data: Overview }) {
  const { t } = useTranslation('overview')
  const c = useChartPalette()
  const option = React.useMemo(() => ({
    tooltip: { trigger: 'item' as const, valueFormatter: (v: number) => formatNumber(v) },
    legend: { bottom: 0, left: 'center', textStyle: { fontSize: 10, color: c.axis }, itemWidth: 10, itemHeight: 10 },
    series: [
      {
        type: 'pie' as const,
        radius: ['46%', '70%'],
        center: ['50%', '44%'],
        label: { show: false },
        itemStyle: { borderColor: 'transparent', borderWidth: 2 },
        data: data.error_scopes.map((s, i) => ({
          name: t(`overview:scope.${s.scope || 'unknown'}`, { defaultValue: s.scope || '—' }),
          value: s.count,
          itemStyle: { color: c.slots[i % c.slots.length] },
        })),
      },
    ],
  }), [data, t, c])
  if (data.error_scopes.length === 0) return <Empty text={t('tables.noFailures')} />
  const total = data.error_scopes.reduce((n, s) => n + s.count, 0)
  return (
    <div className="relative">
      <EChart option={option} height={340} />
      <div className="pointer-events-none absolute left-1/2 top-[44%] -translate-x-1/2 -translate-y-1/2 text-center">
        <div className="text-lg font-semibold tabular-nums">{formatCompact(total)}</div>
        <div className="text-[10px] text-muted-foreground">{t('columns.errors')}</div>
      </div>
    </div>
  )
}

// ---- providers ----

// ProviderHealthChart is a 100% stacked horizontal bar per provider: the green
// share is successful and the red share failed. The request count is part of
// the category label so the bar length reads as a rate and the label reads the
// volume, with no second axis.
function ProviderHealthChart({ data }: { data: Overview }) {
  const { t } = useTranslation('overview')
  const c = useChartPalette()
  const option = React.useMemo(() => {
    const providers = [...data.providers].reverse()
    const labels = providers.map((p) => `${p.provider_id} · ${formatNumber(p.count)}`)
    return {
      tooltip: {
        trigger: 'axis' as const,
        axisPointer: { type: 'shadow' as const },
        valueFormatter: (v: number) => formatPercent(v),
      },
      legend: { show: false },
      grid: { left: 8, right: 24, top: 8, bottom: 8, containLabel: true },
      xAxis: {
        type: 'value' as const, max: 1,
        axisLabel: { fontSize: 10, color: c.axis, formatter: (v: number) => formatPercent(v, 0) },
        splitLine: splitLine(c),
      },
      yAxis: {
        type: 'category' as const, inverse: true, data: labels,
        axisLabel: { fontSize: 10, color: c.axis, width: 130, overflow: 'truncate' as const },
        axisLine: { lineStyle: { color: c.line } }, axisTick: { show: false },
      },
      series: [
        {
          name: t('charts.seriesSuccess'), type: 'bar' as const, stack: 'health', barMaxWidth: 16,
          itemStyle: { color: c.good },
          data: providers.map((p) => (p.count > 0 ? (p.count - p.errors) / p.count : 0)),
        },
        {
          name: t('charts.seriesErrors'), type: 'bar' as const, stack: 'health', barMaxWidth: 16,
          itemStyle: { color: c.danger, borderRadius: [0, 4, 4, 0] },
          data: providers.map((p) => (p.count > 0 ? p.errors / p.count : 0)),
        },
      ],
    }
  }, [data, t, c])
  if (data.providers.length === 0) return <Empty />
  return <EChart option={option} height={300} />
}

// ---- cost treemap ----

function ModelCostTreemap({ data }: { data: Overview }) {
  const { t } = useTranslation('overview')
  const c = useChartPalette()
  const option = React.useMemo(() => ({
    tooltip: { trigger: 'item' as const },
    series: [
      {
        type: 'treemap' as const,
        roam: false,
        nodeClick: false,
        breadcrumb: { show: false },
        itemStyle: { borderColor: 'transparent', borderWidth: 2, gapWidth: 2 },
        label: {
          show: true, fontSize: 10, color: c.axis,
          formatter: (p: { name: string; value: number }) =>
            `${p.name}\n${formatUsd(Math.round(p.value))}`,
        },
        levels: [
          { itemStyle: { borderWidth: 0, gapWidth: 3 } },
          { colorSaturation: [0.35, 0.65] },
        ],
        data: data.top_models
          .filter((m) => m.cost_micros > 0)
          .map((m, i) => ({
            name: m.public_model,
            value: m.cost_micros / 1e6,
            itemStyle: { color: c.slots[i % c.slots.length] },
          })),
      },
    ],
  }), [data, t, c])
  if (!data.top_models.some((m) => m.cost_micros > 0)) return <Empty />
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
    <div className="grid h-[260px] place-items-center text-center text-sm text-muted-foreground">
      {text ?? t('state.empty')}
    </div>
  )
}
