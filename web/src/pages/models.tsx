import * as React from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import { RotateCw, Search } from 'lucide-react'
import { PageHeader } from '@/components/page-header'
import { DataTable, type Column } from '@/components/data-table/data-table'
import { StatusBadge } from '@/components/common/status-badge'
import { RefreshButton } from '@/components/common/refresh-button'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Switch } from '@/components/ui/switch'
import { IconButton } from '@/components/common/icon-button'
import {
  Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle,
} from '@/components/ui/sheet'
import { api } from '@/lib/endpoints'
import { ApiError } from '@/lib/api'
import { useDebouncedCallback } from '@/hooks/use-debounce'
import type { Breaker, ModelView } from '@/types/api'

// Model overview: one row per declared model. A name shared by several
// providers appears once per provider.
//
// Clicking a row opens the model's endpoints in a drawer. Each endpoint is a
// circuit breaker key, so the drawer is where an operator reads why a model
// stopped serving and resets it once the upstream has recovered.
export function ModelsPage() {
  const qc = useQueryClient()
  const { t } = useTranslation(['models', 'common'])
  const [q, setQ] = React.useState('')
  // The filter runs against the whole model list on every keystroke, so the
  // effective needle trails the input by a short debounce.
  const [needle, setNeedle] = React.useState('')
  const applyQ = useDebouncedCallback(setNeedle, 200)
  const [openKey, setOpenKey] = React.useState<string | null>(null)

  const models = useQuery({ queryKey: ['models'], queryFn: () => api.models() })
  const breakers = useQuery({ queryKey: ['breakers'], queryFn: api.breakers })

  const rows = React.useMemo(() => {
    const all = models.data ?? []
    const trimmed = needle.trim().toLowerCase()
    return trimmed
      ? all.filter(
          (m) =>
            m.name.toLowerCase().includes(trimmed) ||
            m.id.toLowerCase().includes(trimmed) ||
            m.provider_id.toLowerCase().includes(trimmed),
        )
      : all
  }, [models.data, needle])

  // Providers offering each visible name.
  const targetsByName = React.useMemo(() => {
    const m = new Map<string, number>()
    for (const v of models.data ?? []) {
      if (!v.enabled || !v.provider_ok) continue
      const k = v.name.toLowerCase()
      m.set(k, (m.get(k) ?? 0) + 1)
    }
    return m
  }, [models.data])

  // Breaker rows keyed by provider/model/endpoint, so a row's tripped state
  // can be shown without a second request per model.
  const breakerBy = React.useMemo(() => {
    const m = new Map<string, Breaker>()
    for (const b of breakers.data ?? []) {
      m.set(b.provider_id + '/' + b.model_id + '/' + b.endpoint, b)
    }
    return m
  }, [breakers.data])

  const toggle = useMutation({
    mutationFn: ({ m, enabled }: { m: ModelView; enabled: boolean }) =>
      api.patchModel(m.provider_id, m.id, { enabled }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ['models'] })
      qc.invalidateQueries({ queryKey: ['playground-models'] })
    },
    onError: (e) => toast.error(e instanceof ApiError ? e.message : t('updatedFailed')),
  })

  const columns: Column<ModelView>[] = [
    {
      key: 'name',
      header: t('columns.name'),
      cell: (m) => (
        <div>
          <div className="font-mono text-sm font-medium">{m.name}</div>
          {m.alias && (
            <div className="text-xs text-muted-foreground">
              {t('columns.originalName', { id: m.id })}
            </div>
          )}
        </div>
      ),
    },
    {
      key: 'provider',
      header: t('columns.provider'),
      cell: (m) => (
        <div>
          <div className="text-sm">{m.provider_name || m.provider_id}</div>
          <div className="font-mono text-xs text-muted-foreground">{m.upstream_id}</div>
        </div>
      ),
    },
    { key: 'kind', header: t('columns.kind'), cell: (m) => <Badge variant="outline">{m.kind}</Badge> },
    {
      key: 'endpoints',
      header: t('columns.endpoints'),
      cell: (m) => <EndpointSummary model={m} breakerBy={breakerBy} />,
    },
    {
      key: 'targets',
      header: t('columns.targets'),
      align: 'right',
      cell: (m) => {
        const n = targetsByName.get(m.name.toLowerCase()) ?? 0
        return n > 1 ? (
          <Badge variant="success">{t('columns.providersWith', { count: n })}</Badge>
        ) : (
          <span className="text-xs text-muted-foreground">{n || 0}</span>
        )
      },
    },
    {
      key: 'routing',
      header: t('columns.routing'),
      align: 'right',
      cell: (m) => (
        <span className="font-mono text-xs text-muted-foreground">
          {m.weight} / {m.priority}
        </span>
      ),
    },
    {
      key: 'enabled',
      header: t('columns.enabled'),
      cell: (m) => (
        <Switch
          checked={m.enabled && m.provider_ok}
          disabled={!m.provider_ok}
          onCheckedChange={(v) => toggle.mutate({ m, enabled: v })}
        />
      ),
    },
  ]

  const open = (models.data ?? []).find((m) => rowKey(m) === openKey) ?? null

  return (
    <div>
      <PageHeader title={t('title')} description={t('description')} />

      <div className="mb-4 flex flex-wrap items-center gap-2">
        <div className="relative w-64">
          <Search className="absolute left-2.5 top-2.5 h-3.5 w-3.5 text-muted-foreground" />
          <Input
            value={q}
            onChange={(e) => {
              setQ(e.target.value)
              applyQ(e.target.value)
            }}
            placeholder={t('searchPlaceholder')}
            className="pl-8"
          />
        </div>
        <RefreshButton
          pending={models.isFetching || breakers.isFetching}
          onClick={() => {
            models.refetch()
            breakers.refetch()
          }}
        />
        <span className="text-xs text-muted-foreground">
          {t('summary', {
            models: rows.length,
            names: new Set((models.data ?? []).map((m) => m.name.toLowerCase())).size,
          })}
        </span>
      </div>

      <DataTable
        columns={columns}
        rows={rows}
        loading={models.isLoading}
        empty={t('empty')}
        rowKey={rowKey}
        onRowClick={(m) => setOpenKey(rowKey(m))}
      />

      <Sheet open={open !== null} onOpenChange={(o) => !o && setOpenKey(null)}>
        <SheetContent className="w-full overflow-y-auto px-6 pb-6 sm:max-w-xl">
          {open && (
            <ModelDrawer
              model={open}
              breakerBy={breakerBy}
              refreshPending={breakers.isFetching}
              onRefresh={() => {
                models.refetch()
                breakers.refetch()
              }}
            />
          )}
        </SheetContent>
      </Sheet>
    </div>
  )
}

function rowKey(m: ModelView) {
  return m.provider_id + '/' + m.id
}

// EndpointSummary condenses a model's failover chain into the table cell: the
// endpoint count, plus a warning when any of its circuits is not closed.
function EndpointSummary({
  model, breakerBy,
}: {
  model: ModelView
  breakerBy: Map<string, Breaker>
}) {
  const { t } = useTranslation('models')
  const per = model.endpoints.map((ep) =>
    breakerBy.get(model.provider_id + '/' + model.id + '/' + ep.key))
  const tripped = per.filter((b) => b && b.state !== 'closed').length
  if (model.endpoints.length === 0) {
    return <span className="text-xs text-muted-foreground">—</span>
  }
  return (
    <div className="flex items-center gap-1.5">
      <span className="font-mono text-xs text-muted-foreground">
        {t('endpointCount', { count: model.endpoints.length })}
      </span>
      {tripped > 0 && (
        <Badge variant="danger">{t('endpointsTripped', { count: tripped })}</Badge>
      )}
    </div>
  )
}

// ModelDrawer lists one model's endpoints with their breaker detail. A reset
// clears every endpoint circuit of this provider/model in one call, because a
// recovered upstream usually heals all of them together.
function ModelDrawer({
  model, breakerBy, refreshPending, onRefresh,
}: {
  model: ModelView
  breakerBy: Map<string, Breaker>
  refreshPending: boolean
  onRefresh: () => void
}) {
  const qc = useQueryClient()
  const { t } = useTranslation(['models', 'common'])

  const reset = useMutation({
    mutationFn: () => api.resetBreakers({ provider_id: model.provider_id, model_id: model.id }),
    onSuccess: (res) => {
      toast.success(t('breakerReset', { count: res.reset }))
      qc.invalidateQueries({ queryKey: ['breakers'] })
    },
    onError: (e) => toast.error(e instanceof ApiError ? e.message : t('breakerResetFailed')),
  })

  const anyTripped = model.endpoints.some((ep) => {
    const b = breakerBy.get(model.provider_id + '/' + model.id + '/' + ep.key)
    return b && b.state !== 'closed'
  })

  return (
    <>
      <SheetHeader>
        <SheetTitle>
          <span className="font-mono">{model.name}</span>
        </SheetTitle>
        <SheetDescription>
          {t('drawer.providerLine', {
            provider: model.provider_name || model.provider_id,
            upstream: model.upstream_id,
          })}
        </SheetDescription>
      </SheetHeader>

      <section className="mt-6 grid grid-cols-3 gap-3 text-sm">
        <div>
          <div className="text-xs text-muted-foreground">{t('drawer.kind')}</div>
          <div>{model.kind}</div>
        </div>
        <div>
          <div className="text-xs text-muted-foreground">{t('columns.routing')}</div>
          <div className="font-mono">{model.weight} / {model.priority}</div>
        </div>
        <div>
          <div className="text-xs text-muted-foreground">{t('drawer.status')}</div>
          <div>
            <Switch
              checked={model.enabled && model.provider_ok}
              disabled={!model.provider_ok}
              onCheckedChange={(v) => {
                void api.patchModel(model.provider_id, model.id, { enabled: v })
                  .then(() => {
                    qc.invalidateQueries({ queryKey: ['models'] })
                    qc.invalidateQueries({ queryKey: ['playground-models'] })
                  })
                  .catch((e) => toast.error(e instanceof ApiError ? e.message : t('updatedFailed')))
              }}
            />
          </div>
        </div>
      </section>

      <section className="mt-8">
        <div className="mb-3 flex items-center justify-between">
          <div>
            <h4 className="text-sm font-medium">{t('drawer.endpoints')}</h4>
            <p className="text-xs text-muted-foreground">{t('drawer.endpointsHint')}</p>
          </div>
          <div className="flex items-center gap-1">
            <RefreshButton pending={refreshPending} onClick={onRefresh} />
            <Button
              variant="outline"
              size="sm"
              disabled={reset.isPending || model.endpoints.length === 0}
              onClick={() => reset.mutate()}
            >
              <RotateCw className="mr-1 h-3.5 w-3.5" />
              {t('resetBreaker')}
            </Button>
          </div>
        </div>

        {model.endpoints.length === 0 ? (
          <p className="rounded-md border border-dashed px-3 py-4 text-center text-xs text-muted-foreground">
            {t('drawer.noEndpoints')}
          </p>
        ) : (
          <ul className="divide-y rounded-md border text-sm">
            {model.endpoints.map((ep, i) => {
              const b = breakerBy.get(model.provider_id + '/' + model.id + '/' + ep.key)
              return (
                <li key={ep.key} className="px-3 py-2.5">
                  <div className="flex items-start justify-between gap-3">
                    <div className="min-w-0">
                      <div className="flex items-center gap-2">
                        <span className="text-xs text-muted-foreground">#{i + 1}</span>
                        <span className="font-mono text-xs">{ep.name || ep.key}</span>
                      </div>
                      <div className="mt-1 truncate text-xs text-muted-foreground">
                        {/* An omitted format means the adapter left it default;
                            non-chat kinds never declare one. Show only what the
                            adapter actually wrote. */}
                        {[ep.method || 'POST', ep.format, ep.path].filter(Boolean).join(' · ')}
                      </div>
                    </div>
                    <div className="flex shrink-0 items-center gap-2">
                      {b && (
                        <span className="text-xs text-muted-foreground">
                          {t('drawer.fails', { n: b.consecutive_fails })}
                        </span>
                      )}
                      <StatusBadge status={b ? b.state : 'closed'} />
                    </div>
                  </div>
                </li>
              )
            })}
          </ul>
        )}

        {anyTripped && (
          <p className="mt-3 text-xs text-muted-foreground">{t('drawer.resetHint')}</p>
        )}
      </section>
    </>
  )
}
