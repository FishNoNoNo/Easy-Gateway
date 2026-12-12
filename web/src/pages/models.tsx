import * as React from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useNavigate } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import { Layers, Search } from 'lucide-react'
import { PageHeader } from '@/components/page-header'
import { DataTable, type Column } from '@/components/data-table/data-table'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Switch } from '@/components/ui/switch'
import { api } from '@/lib/endpoints'
import { ApiError } from '@/lib/api'
import type { ModelView } from '@/types/api'

// Model overview: one row per declared model. A name shared by several
// providers appears once per provider.
export function ModelsPage() {
  const qc = useQueryClient()
  const navigate = useNavigate()
  const { t } = useTranslation(['models', 'common'])
  const [q, setQ] = React.useState('')

  const models = useQuery({ queryKey: ['models'], queryFn: () => api.models() })

  const rows = React.useMemo(() => {
    const all = models.data ?? []
    const needle = q.trim().toLowerCase()
    return needle
      ? all.filter(
          (m) =>
            m.name.toLowerCase().includes(needle) ||
            m.id.toLowerCase().includes(needle) ||
            m.provider_id.toLowerCase().includes(needle),
        )
      : all
  }, [models.data, q])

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

  return (
    <div>
      <PageHeader title={t('title')} description={t('description')} />

      <div className="mb-4 flex flex-wrap items-center gap-2">
        <div className="relative w-64">
          <Search className="absolute left-2.5 top-2.5 h-3.5 w-3.5 text-muted-foreground" />
          <Input
            value={q}
            onChange={(e) => setQ(e.target.value)}
            placeholder={t('searchPlaceholder')}
            className="pl-8"
          />
        </div>
        <Button variant="outline" size="sm" onClick={() => models.refetch()}>
          <Layers className="mr-1 h-3.5 w-3.5" />
          {t('refresh')}
        </Button>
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
        rowKey={(m) => m.provider_id + '/' + m.id}
        onRowClick={() => navigate('/providers')}
      />
    </div>
  )
}
