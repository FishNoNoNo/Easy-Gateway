import * as React from 'react'
import { useQuery } from '@tanstack/react-query'
import { Activity, DollarSign, Timer, Zap } from 'lucide-react'
import { PageHeader } from '@/components/page-header'
import { StatCard } from '@/components/common/stat-card'
import { EChart } from '@/components/charts/echart'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { StatusBadge } from '@/components/common/status-badge'
import { api } from '@/lib/endpoints'
import { formatDuration, formatNumber, formatPercent, formatUsd } from '@/lib/format'
import type { Overview } from '@/types/api'

type Range = '24h' | '7d' | '30d'
const ranges: { v: Range; label: string }[] = [
  { v: '24h', label: '24 小时' },
  { v: '7d', label: '7 天' },
  { v: '30d', label: '30 天' },
]

export function OverviewPage() {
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
    breakers: raw.breakers ?? [],
    routing: raw.routing ?? [],
  }

  return (
    <div>
      <PageHeader
        title="概览"
        description="用量、成本与健康状态"
        actions={
          <>
            <div className="flex rounded-md border p-0.5">
              {ranges.map((r) => (
                <Button
                  key={r.v}
                  size="sm"
                  variant={range === r.v ? 'secondary' : 'ghost'}
                  onClick={() => setRange(r.v)}
                >
                  {r.label}
                </Button>
              ))}
            </div>
            <Button variant="outline" size="sm" onClick={() => refetch()} disabled={isFetching}>
              刷新
            </Button>
          </>
        }
      />

      {isLoading || !data ? (
        <div className="grid gap-4 sm:grid-cols-2 xl:grid-cols-4">
          {Array.from({ length: 4 }).map((_, i) => (
            <Skeleton key={i} className="h-28" />
          ))}
        </div>
      ) : (
        <>
          <div className="grid gap-4 sm:grid-cols-2 xl:grid-cols-4">
            <StatCard
              label="请求数"
              value={formatNumber(data.summary.requests)}
              hint={`失败 ${formatNumber(data.summary.failed)}`}
              icon={<Activity className="h-4 w-4" />}
            />
            <StatCard
              label="成功率"
              value={formatPercent(data.summary.success_rate)}
              hint={`平均延迟 ${formatDuration(Math.round(data.summary.avg_latency_ms))}`}
              icon={<Timer className="h-4 w-4" />}
            />
            <StatCard
              label="吞吐"
              value={data.summary.throughput_rps.toFixed(2) + ' rps'}
              hint={`输入 ${formatNumber(data.summary.input_tokens)} / 输出 ${formatNumber(data.summary.output_tokens)} tokens`}
              icon={<Zap className="h-4 w-4" />}
            />
            <StatCard
              label="成本"
              value={formatUsd(data.summary.cost_micros)}
              hint={`共 ${formatNumber(data.summary.requests)} 次请求`}
              icon={<DollarSign className="h-4 w-4" />}
            />
          </div>

          <div className="mt-4 grid gap-4 lg:grid-cols-3">
            <Card className="lg:col-span-2">
              <CardHeader>
                <CardTitle>请求趋势</CardTitle>
                <CardDescription>按{range === '24h' ? '小时' : '天'}分桶</CardDescription>
              </CardHeader>
              <CardContent>
                <TrendChart data={data} />
              </CardContent>
            </Card>
            <Card>
              <CardHeader>
                <CardTitle>成本分布</CardTitle>
                <CardDescription>按模型</CardDescription>
              </CardHeader>
              <CardContent>
                <DistributionChart data={data} />
              </CardContent>
            </Card>
          </div>

          <div className="mt-4 grid gap-4 lg:grid-cols-2">
            <Card>
              <CardHeader>
                <CardTitle>失败 Top</CardTitle>
                <CardDescription>按模型与供应商聚合</CardDescription>
              </CardHeader>
              <CardContent>
                {data.top_failures.length === 0 ? (
                  <Empty text="暂无失败" />
                ) : (
                  <ul className="divide-y text-sm">
                    {data.top_failures.map((f) => (
                      <li
                        key={f.public_model + f.provider_id}
                        className="flex items-center justify-between py-2"
                      >
                        <div className="min-w-0">
                          <div className="truncate font-medium">{f.public_model}</div>
                          <div className="text-xs text-muted-foreground">
                            {f.provider_id} · {f.error_code || '未知错误'}
                          </div>
                        </div>
                        <span className="tabular-nums text-muted-foreground">{f.count}</span>
                      </li>
                    ))}
                  </ul>
                )}
              </CardContent>
            </Card>
            <Card>
              <CardHeader>
                <CardTitle>端点熔断</CardTitle>
                <CardDescription>进程内状态，重启清零</CardDescription>
              </CardHeader>
              <CardContent>
                {data.breakers.length === 0 ? (
                  <Empty text="所有端点均为 closed" />
                ) : (
                  <ul className="divide-y text-sm">
                    {data.breakers.map((b) => (
                      <li
                        key={b.provider_id + b.model_id + b.endpoint}
                        className="flex items-center justify-between py-2"
                      >
                        <div className="min-w-0">
                          <div className="truncate">
                            {b.provider_id} / {b.model_id}
                          </div>
                          <div className="truncate text-xs text-muted-foreground">{b.endpoint}</div>
                        </div>
                        <div className="flex items-center gap-2">
                          <span className="text-xs text-muted-foreground">
                            {formatPercent(b.failure_rate, 0)}
                          </span>
                          <StatusBadge status={b.state} />
                        </div>
                      </li>
                    ))}
                  </ul>
                )}
              </CardContent>
            </Card>
          </div>
        </>
      )}
    </div>
  )
}

function Empty({ text }: { text: string }) {
  return <div className="py-10 text-center text-sm text-muted-foreground">{text}</div>
}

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

function TrendChart({ data }: { data: Overview }) {
  const option = React.useMemo(() => {
    const c = chartColors()
    return {
      tooltip: { trigger: 'axis' as const },
      legend: { right: 0, top: 0, textStyle: { fontSize: 11 } },
      grid: { left: 8, right: 8, top: 32, bottom: 8, containLabel: true },
      xAxis: {
        type: 'category' as const,
        data: data.series.map((s) => s.t.replace('T', ' ').slice(5, 16)),
        axisLabel: { fontSize: 10, color: c.axis },
        axisLine: { lineStyle: { color: c.line } },
      },
      yAxis: [
        {
          type: 'value' as const,
          axisLabel: { fontSize: 10, color: c.axis },
          splitLine: { lineStyle: { color: c.line } },
        },
        {
          type: 'value' as const,
          axisLabel: { fontSize: 10, color: c.axis },
          splitLine: { show: false },
        },
      ],
      series: [
        {
          name: '请求',
          type: 'line' as const,
          smooth: true,
          showSymbol: data.series.length <= 2,
          symbolSize: 6,
          areaStyle: { opacity: 0.15 },
          data: data.series.map((s) => s.count),
          itemStyle: { color: c.primary },
        },
        {
          name: '失败',
          type: 'line' as const,
          smooth: true,
          showSymbol: data.series.length <= 2,
          symbolSize: 6,
          data: data.series.map((s) => s.error),
          itemStyle: { color: c.danger },
        },
        {
          name: '成本(USD)',
          type: 'line' as const,
          smooth: true,
          showSymbol: data.series.length <= 2,
          symbolSize: 6,
          yAxisIndex: 1,
          data: data.series.map((s) => +(s.cost_micros / 1e6).toFixed(6)),
          itemStyle: { color: c.info },
        },
      ],
    }
  }, [data])
  return <EChart option={option} height={280} />
}

function DistributionChart({ data }: { data: Overview }) {
  const option = React.useMemo(() => {
    const c = chartColors()
    const models = [...data.top_models].reverse() // ECharts draws bottom-up
    return {
      tooltip: { trigger: 'axis' as const, axisPointer: { type: 'shadow' as const } },
      grid: { left: 8, right: 16, top: 8, bottom: 8, containLabel: true },
      xAxis: {
        type: 'value' as const,
        axisLabel: { fontSize: 10, color: c.axis },
        splitLine: { lineStyle: { color: c.line } },
      },
      yAxis: {
        type: 'category' as const,
        data: models.map((m) => m.public_model),
        axisLabel: { fontSize: 10, color: c.axis },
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
  if (data.top_models.length === 0) return <Empty text="暂无数据" />
  return <EChart option={option} height={280} />
}
