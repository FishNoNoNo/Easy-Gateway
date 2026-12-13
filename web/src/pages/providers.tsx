import * as React from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import { Plus, RefreshCw, RotateCcw, Settings2, Terminal, Trash2, Puzzle } from 'lucide-react'
import { PageHeader } from '@/components/page-header'
import { DataTable, type Column } from '@/components/data-table/data-table'
import { IconButton } from '@/components/common/icon-button'
import { RefreshButton } from '@/components/common/refresh-button'
import { StatusSwitch } from '@/components/common/status-switch'
import { StatusBadge } from '@/components/common/status-badge'
import { Button } from '@/components/ui/button'
import { Badge } from '@/components/ui/badge'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import { Skeleton } from '@/components/ui/skeleton'
import {
  Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle,
} from '@/components/ui/sheet'
import { AppDialog } from '@/components/app-dialog'
import { api } from '@/lib/endpoints'
import { ApiError } from '@/lib/api'
import { formatNumber } from '@/lib/format'
import type { ModelView, Plugin, PluginModel, Provider, ProviderKey } from '@/types/api'

export function ProvidersPage() {
  const qc = useQueryClient()
  const { t } = useTranslation(['providers', 'common'])
  const [openID, setOpenID] = React.useState<string | null>(null)
  const [errorFor, setErrorFor] = React.useState<Provider | null>(null)

  const providers = useQuery({ queryKey: ['providers'], queryFn: api.providers })
  const plugins = useQuery({ queryKey: ['plugins'], queryFn: api.plugins })
  const [creating, setCreating] = React.useState(false)

  const reload = useMutation({
    mutationFn: (id: string) => api.reloadProvider(id),
    onSuccess: () => {
      toast.success(t('reload'))
      qc.invalidateQueries({ queryKey: ['providers'] })
      qc.invalidateQueries({ queryKey: ['models'] })
      qc.invalidateQueries({ queryKey: ['provider-models'] })
      qc.invalidateQueries({ queryKey: ['plugins'] })
      // The catalogue is read from the adapter, so a reload changes it.
      qc.invalidateQueries({ queryKey: ['plugin-models'] })
      qc.invalidateQueries({ queryKey: ['playground-models'] })
    },
    onError: (e) => toast.error(e instanceof ApiError ? e.message : t('reloadFailed')),
  })

  // In-row enable/disable: only the Enabled flag moves, routing is rebuilt
  // server-side.
  const toggleEnabled = useMutation({
    mutationFn: ({ p, enabled }: { p: Provider; enabled: boolean }) =>
      api.patchProvider(p.id, { enabled }),
    onMutate: async ({ p, enabled }) => {
      await qc.cancelQueries({ queryKey: ['providers'] })
      const prev = qc.getQueryData<Provider[]>(['providers'])
      if (prev) {
        qc.setQueryData(['providers'], prev.map((row) => (row.id === p.id ? { ...row, enabled } : row)))
      }
      return { prev }
    },
    onError: (e, _vars, ctx) => {
      if (ctx?.prev) qc.setQueryData(['providers'], ctx.prev)
      toast.error(e instanceof ApiError ? e.message : t('updatedFailed'))
    },
    onSettled: () => {
      qc.invalidateQueries({ queryKey: ['providers'] })
      qc.invalidateQueries({ queryKey: ['models'] })
      qc.invalidateQueries({ queryKey: ['provider-models'] })
      qc.invalidateQueries({ queryKey: ['playground-models'] })
    },
  })

  const columns: Column<Provider>[] = [
    {
      key: 'name',
      header: t('columns.provider'),
      cell: (p) => (
        <div>
          <div className="font-medium">{p.display_name || p.id}</div>
          <div className="font-mono text-xs text-muted-foreground">{p.id}</div>
        </div>
      ),
    },
    {
      key: 'plugin',
      header: t('columns.plugin'),
      cell: (p) => <span className="font-mono text-xs">{p.plugin_id}</span>,
    },
    { key: 'models', header: t('columns.models'), align: 'right', cell: (p) => formatNumber(p.models) },
    {
      key: 'weight',
      header: t('columns.routing'),
      align: 'right',
      cell: (p) => (
        <span className="font-mono text-xs">
          {p.weight} / {p.priority}
        </span>
      ),
    },
    {
      key: 'status',
      header: t('columns.enabled'),
      cell: (p) =>
        p.load_error ? (
          <Badge variant="danger">{t('columns.loadFailed')}</Badge>
        ) : (
          <StatusSwitch
            subject={t('columns.provider')}
            checked={p.enabled}
            disabled={!p.in_memory}
            disabledReason={t('notLoadedReason')}
            pending={toggleEnabled.isPending && toggleEnabled.variables?.p.id === p.id}
            onChange={(enabled) => toggleEnabled.mutate({ p, enabled })}
          />
        ),
    },
    {
      key: 'actions',
      header: '',
      align: 'right',
      cell: (p) => (
        <div className="flex justify-end gap-1">
          <IconButton variant="ghost" size="icon-sm" label={t('actions.config')} onClick={() => setOpenID(p.id)}>
            <Settings2 className="h-3.5 w-3.5" />
          </IconButton>
          {p.load_error && (
            <IconButton variant="ghost" size="icon-sm" label={t('actions.viewError')} onClick={() => setErrorFor(p)}>
              <Terminal className="h-3.5 w-3.5" />
            </IconButton>
          )}
          <IconButton
            variant="ghost"
            size="icon-sm"
            label={t('actions.reloadAdapter')}
            onClick={() => reload.mutate(p.id)}
          >
            <RefreshCw className="h-3.5 w-3.5" />
          </IconButton>
        </div>
      ),
    },
  ]

  const open = (providers.data ?? []).find((p) => p.id === openID) ?? null

  return (
    <div>
      <PageHeader
        title={t('title')}
        description={t('description')}
        actions={
          <>
            <Button size="sm" onClick={() => setCreating(true)}>
              <Plus className="mr-1 h-3.5 w-3.5" />
              {t('add')}
            </Button>
            <RefreshButton
              pending={providers.isFetching}
              onClick={() => {
                providers.refetch()
                plugins.refetch()
              }}
            />
          </>
        }
      />

      <DataTable
        columns={columns}
        rows={providers.data ?? []}
        loading={providers.isLoading}
        empty={t('empty')}
        rowKey={(p) => p.id}
        onRowClick={(p) => setOpenID(p.id)}
      />

      <Sheet open={open !== null} onOpenChange={(o) => !o && setOpenID(null)}>
        <SheetContent className="w-full overflow-y-auto px-6 pb-6 sm:max-w-2xl">
          {open && <ProviderDrawer provider={open} />}
        </SheetContent>
      </Sheet>

      {creating && (
        <CreateProviderDialog
          plugins={plugins.data ?? []}
          onClose={() => setCreating(false)}
          onCreated={() => {
            setCreating(false)
            qc.invalidateQueries({ queryKey: ['providers'] })
            qc.invalidateQueries({ queryKey: ['models'] })
            qc.invalidateQueries({ queryKey: ['provider-models'] })
            qc.invalidateQueries({ queryKey: ['plugins'] })
            qc.invalidateQueries({ queryKey: ['playground-models'] })
          }}
        />
      )}

      <AppDialog
        open={errorFor !== null}
        onClose={() => setErrorFor(null)}
        title={t('loadErrorTitle', { id: errorFor?.id ?? '' })}
        width={720}
      >
        <pre className="max-h-96 overflow-auto whitespace-pre-wrap rounded-md bg-muted p-3 text-xs">
          {errorFor?.load_error}
        </pre>
      </AppDialog>
    </div>
  )
}

function ProviderDrawer({ provider }: { provider: Provider }) {
  const qc = useQueryClient()
  const { t } = useTranslation(['providers', 'common'])
  // This provider's added models, fetched by the resource alone instead of
  // pulling every model and filtering in the browser.
  const modelsQuery = useQuery({
    queryKey: ['provider-models', provider.id],
    queryFn: () => api.providerModels(provider.id),
  })
  const models = modelsQuery.data ?? []
  // The plugin's model catalogue, straight from the loaded adapter. It is
  // always current, even when the adapter file was just replaced.
  const catalogue = useQuery({
    queryKey: ['plugin-models', provider.plugin_id],
    queryFn: () => api.pluginModels(provider.plugin_id),
    enabled: provider.in_memory,
    retry: false,
  })
  const keys = useQuery({
    queryKey: ['provider-keys', provider.id],
    queryFn: () => api.providerKeys(provider.id),
    // Poll while any key is cooling down.
    refetchInterval: (q) => {
      const rows = q.state.data
      if (!rows?.some((k) => k.cooldown_until && new Date(k.cooldown_until).getTime() > Date.now())) {
        return false
      }
      return 15_000
    },
  })

  const [weight, setWeight] = React.useState(provider.weight)
  const [priority, setPriority] = React.useState(provider.priority)
  const [baseURL, setBaseURL] = React.useState(provider.base_url)
  const [enabled, setEnabled] = React.useState(provider.enabled)

  // Without a plugin default the instance must supply the base URL.
  const baseURLRequired = requiresBaseURL(provider.plugin_base_url)
  const baseURLMissing = baseURLRequired && !baseURL.trim()

  React.useEffect(() => {
    setWeight(provider.weight)
    setPriority(provider.priority)
    setBaseURL(provider.base_url)
    setEnabled(provider.enabled)
  }, [provider.id, provider.weight, provider.priority, provider.base_url, provider.enabled])

  const deleteProvider = useMutation({
    mutationFn: (id: string) => api.deleteProvider(id),
    onSuccess: () => {
      toast.success(t('drawer.deleted'))
      qc.invalidateQueries({ queryKey: ['providers'] })
      qc.invalidateQueries({ queryKey: ['models'] })
      qc.invalidateQueries({ queryKey: ['provider-models'] })
      qc.invalidateQueries({ queryKey: ['plugins'] })
      qc.invalidateQueries({ queryKey: ['playground-models'] })
    },
    onError: (e) => toast.error(e instanceof ApiError ? e.message : t('drawer.deleteFailed')),
  })

  const saveSettings = useMutation({
    mutationFn: () => api.patchProvider(provider.id, { weight, priority, base_url: baseURL.trim(), enabled }),
    onSuccess: () => {
      toast.success(t('drawer.saved'))
      qc.invalidateQueries({ queryKey: ['providers'] })
      qc.invalidateQueries({ queryKey: ['models'] })
      qc.invalidateQueries({ queryKey: ['provider-models'] })
      qc.invalidateQueries({ queryKey: ['playground-models'] })
    },
    onError: (e) => toast.error(e instanceof ApiError ? e.message : t('drawer.saveFailed')),
  })

  return (
    <>
      <SheetHeader>
        <SheetTitle>{provider.display_name || provider.id}</SheetTitle>
        <SheetDescription>
          {t('drawer.pluginLine', {
            plugin: provider.plugin_id,
            file: provider.plugin_file ? ` · ${provider.plugin_file}` : '',
          })}
        </SheetDescription>
      </SheetHeader>

      <section className="mt-6">
        <h4 className="mb-3 text-sm font-medium">{t('drawer.basic')}</h4>
        <div className="space-y-3">
          <div className="space-y-1.5">
            <Label htmlFor="baseurl">
              {t('drawer.baseURLOverride')}
              {baseURLRequired && <span className="ml-1 text-red-600">*</span>}
            </Label>
            <Input
              id="baseurl"
              value={baseURL}
              onChange={(e) => setBaseURL(e.target.value)}
              placeholder={
                baseURLRequired
                  ? t('drawer.baseURLRequiredPlaceholder')
                  : t('drawer.baseURLOptionalPlaceholder')
              }
              aria-invalid={baseURLMissing}
              className={baseURLMissing ? 'border-red-500 focus-visible:ring-red-500' : undefined}
            />
            <p className={baseURLMissing ? 'text-xs text-red-600 dark:text-red-400' : 'text-xs text-muted-foreground'}>
              {baseURLRequired
                ? baseURLMissing
                  ? t('drawer.baseURLRequiredMissing')
                  : t('drawer.baseURLRequiredProvided')
                : t('drawer.baseURLOptionalHint')}
            </p>
          </div>
          <div className="grid grid-cols-3 gap-3">
            <div className="space-y-1.5">
              <Label htmlFor="weight">{t('drawer.weight')}</Label>
              <Input
                id="weight"
                type="number"
                value={weight}
                onChange={(e) => setWeight(Number(e.target.value))}
              />
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="priority">{t('drawer.priority')}</Label>
              <Input
                id="priority"
                type="number"
                value={priority}
                onChange={(e) => setPriority(Number(e.target.value))}
              />
            </div>
            <div className="space-y-1.5">
              <Label>{t('drawer.enabled')}</Label>
              <div className="flex h-9 items-center">
                <Switch checked={enabled} onCheckedChange={setEnabled} />
              </div>
            </div>
          </div>
          <p className="text-xs text-muted-foreground">{t('drawer.routingHint')}</p>
          <Button
            onClick={() => saveSettings.mutate()}
            disabled={saveSettings.isPending || baseURLMissing}
          >
            {t('drawer.saveSettings')}
          </Button>
        </div>
      </section>

      <section className="mt-8">
        <div className="mb-3 flex items-center justify-between">
          <h4 className="text-sm font-medium">{t('drawer.keys')}</h4>
          <div className="flex items-center gap-2">
            <span className="text-xs text-muted-foreground">
              {t('drawer.keysCount', { count: keys.data?.length ?? 0 })}
            </span>
            <RefreshButton pending={keys.isFetching} onClick={() => keys.refetch()} />
          </div>
        </div>
        <KeyList providerID={provider.id} keys={keys.data ?? []} loading={keys.isLoading} />
      </section>

      <section className="mt-8">
        <h4 className="mb-3 text-sm font-medium">{t('drawer.models')}</h4>
        <ModelList
          provider={provider}
          models={models}
          catalogue={catalogue.data}
          catalogueLoading={catalogue.isLoading}
          catalogueError={catalogue.error}
          refreshPending={modelsQuery.isFetching || catalogue.isFetching}
          onRefresh={() => {
            modelsQuery.refetch()
            if (provider.in_memory) catalogue.refetch()
          }}
        />
      </section>

      <section className="mt-8 border-t pt-4 pb-8">
        <Button
          variant="outline"
          size="sm"
          className="text-red-600 hover:text-red-600"
          onClick={() => {
            if (confirm(t('drawer.deleteConfirm', { id: provider.id }))) {
              deleteProvider.mutate(provider.id)
            }
          }}
        >
          <Trash2 className="mr-1 h-3.5 w-3.5" />
          {t('drawer.deleteProvider')}
        </Button>
      </section>
    </>
  )
}

function KeyList({
  providerID, keys, loading,
}: {
  providerID: string
  keys: ProviderKey[]
  loading: boolean
}) {
  const qc = useQueryClient()
  const { t } = useTranslation(['providers', 'common'])
  const [adding, setAdding] = React.useState(false)
  const [label, setLabel] = React.useState('')
  const [secret, setSecret] = React.useState('')
  const [weight, setWeight] = React.useState(100)

  const refresh = () => qc.invalidateQueries({ queryKey: ['provider-keys', providerID] })

  const create = useMutation({
    mutationFn: () =>
      api.createProviderKey({ provider_id: providerID, label, secret, weight, status: 'active' }),
    onSuccess: () => {
      setAdding(false)
      setLabel('')
      setSecret('')
      toast.success(t('keys.added'))
      refresh()
    },
    onError: (e) => toast.error(e instanceof ApiError ? e.message : t('keys.addFailed')),
  })
  const reset = useMutation({
    mutationFn: (id: string) => api.resetProviderKey(id),
    onSuccess: () => {
      toast.success(t('keys.cleared'))
      refresh()
    },
    onError: (e) => toast.error(e instanceof ApiError ? e.message : t('keys.clearFailed')),
  })
  const del = useMutation({
    mutationFn: (id: string) => api.deleteProviderKey(id),
    onSuccess: refresh,
  })

  // Cooling down or disabled by the router; the same recover call clears both.
  const now = Date.now()
  const isCooling = (k: ProviderKey) =>
    !!k.cooldown_until && new Date(k.cooldown_until).getTime() > now

  if (loading) return <Skeleton className="h-16" />

  return (
    <div className="space-y-2">
      {keys.length === 0 && (
        <p className="rounded-md border border-dashed px-3 py-4 text-center text-xs text-muted-foreground">
          {t('keys.empty')}
        </p>
      )}
      {keys.map((k) => {
        const cooling = isCooling(k)
        const unavailable = cooling || k.status !== 'active'
        return (
        <div key={k.id} className="flex items-center justify-between gap-3 rounded-md border px-3 py-2 text-sm">
          <div className="min-w-0">
            <div className="flex items-center gap-2 font-medium">
              {k.label || t('keys.unnamed')}
              <StatusBadge status={cooling ? 'cooling' : k.status} />
            </div>
            <div className="text-xs text-muted-foreground">
              {t('keys.weight', { weight: k.weight })}
              {cooling && k.cooldown_until
                ? ` · ${t('keys.coolingUntil', { time: new Date(k.cooldown_until).toLocaleTimeString() })}`
                : ''}
            </div>
            {k.last_error && (
              <div className="truncate text-xs text-red-600 dark:text-red-400">{k.last_error}</div>
            )}
          </div>
          <div className="flex shrink-0 gap-1">
            {unavailable && (
              <Button
                variant="ghost"
                size="sm"
                disabled={reset.isPending}
                onClick={() => reset.mutate(k.id)}
              >
                <RotateCcw className="mr-1 h-3.5 w-3.5" />
                {cooling ? t('keys.clearCooldown') : t('keys.recover')}
              </Button>
            )}
            <Button
              variant="ghost"
              size="sm"
              onClick={() => {
                if (confirm(t('keys.deleteConfirm', { name: k.label || k.id }))) del.mutate(k.id)
              }}
            >
              <Trash2 className="h-3.5 w-3.5" />
            </Button>
          </div>
        </div>
        )
      })}

      {adding ? (
        <div className="space-y-2 rounded-md border p-3">
          <div className="grid grid-cols-2 gap-2">
            <Input value={label} onChange={(e) => setLabel(e.target.value)} placeholder={t('keys.labelPlaceholder')} />
            <Input
              type="number"
              value={weight}
              onChange={(e) => setWeight(Number(e.target.value))}
              placeholder={t('keys.weightPlaceholder')}
            />
          </div>
          <Input
            type="password"
            value={secret}
            onChange={(e) => setSecret(e.target.value)}
            placeholder={t('keys.secretPlaceholder')}
          />
          <div className="flex justify-end gap-2">
            <Button variant="outline" size="sm" onClick={() => setAdding(false)}>{t('common:action.cancel')}</Button>
            <Button size="sm" onClick={() => create.mutate()} disabled={!secret || create.isPending}>
              {t('common:action.save')}
            </Button>
          </div>
        </div>
      ) : (
        <Button variant="outline" size="sm" onClick={() => setAdding(true)}>
          <Plus className="mr-1 h-3.5 w-3.5" />
          {t('keys.add')}
        </Button>
      )}
    </div>
  )
}

// ModelList shows a provider's added models (the models table) next to the
// plugin's current catalogue. A model row exists only because the operator
// added it, so the plugin being updated never silently changes what this
// provider offers.
function ModelList({
  provider, models, catalogue, catalogueLoading, catalogueError, refreshPending, onRefresh,
}: {
  provider: Provider
  models: ModelView[]
  catalogue?: PluginModel[]
  catalogueLoading: boolean
  catalogueError: unknown
  refreshPending: boolean
  onRefresh: () => void
}) {
  const qc = useQueryClient()
  const { t } = useTranslation(['providers', 'common'])
  // Alias drafts, keyed by row. Nothing is written until the user presses
  // save, so a half-typed alias never reaches the server.
  const [drafts, setDrafts] = React.useState<Record<string, string>>({})
  const [adding, setAdding] = React.useState(false)
  // The in-progress model row, chosen from the plugin catalogue.
  const [draftID, setDraftID] = React.useState('')

  const rowKey = (m: ModelView) => m.provider_id + '/' + m.id
  const aliasOf = (m: ModelView) => drafts[rowKey(m)] ?? m.alias
  const changed = models
    .map((m) => ({ m, alias: aliasOf(m).trim() }))
    .filter(({ m, alias }) => alias !== m.alias)

  const catalogueIDs = React.useMemo(
    () => new Set((catalogue ?? []).map((c) => c.id)),
    [catalogue],
  )
  const addedIDs = React.useMemo(() => new Set(models.map((m) => m.id)), [models])
  const available = React.useMemo(
    () => (catalogue ?? []).filter((m) => !addedIDs.has(m.id)),
    [catalogue, addedIDs],
  )
  // Anything in the table the plugin no longer declares is stale: routing
  // already skips it, and the operator should remove or re-add it.
  const stale = models.filter((m) => catalogue && !catalogueIDs.has(m.id))

  const patch = useMutation({
    mutationFn: ({ m, body }: { m: ModelView; body: { enabled: boolean } }) =>
      api.patchModel(m.provider_id, m.id, body),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ['models'] })
      qc.invalidateQueries({ queryKey: ['provider-models'] })
      qc.invalidateQueries({ queryKey: ['playground-models'] })
    },
    onError: (e) => toast.error(e instanceof ApiError ? e.message : t('models.removeFailed')),
  })

  const remove = useMutation({
    mutationFn: (modelID: string) => api.removeProviderModel(provider.id, modelID),
    onSuccess: () => {
      toast.success(t('models.removed'))
      qc.invalidateQueries({ queryKey: ['models'] })
      qc.invalidateQueries({ queryKey: ['provider-models'] })
      qc.invalidateQueries({ queryKey: ['providers'] })
      qc.invalidateQueries({ queryKey: ['playground-models'] })
    },
    onError: (e) => toast.error(e instanceof ApiError ? e.message : t('models.removeFailed')),
  })

  const add = useMutation({
    mutationFn: (modelIDs: string[]) => api.addProviderModels(provider.id, modelIDs),
    onSuccess: (res) => {
      toast.success(res.added > 0
        ? t('models.addedToast', { count: res.added })
        : t('models.exists'))
      setAdding(false)
      setDraftID('')
      qc.invalidateQueries({ queryKey: ['models'] })
      qc.invalidateQueries({ queryKey: ['provider-models'] })
      qc.invalidateQueries({ queryKey: ['providers'] })
      qc.invalidateQueries({ queryKey: ['playground-models'] })
    },
    onError: (e) => toast.error(e instanceof ApiError ? e.message : t('models.addFailed')),
  })
  const startAdding = () => {
    setAdding(true)
    setDraftID('')
  }
  const cancelAdding = () => {
    setAdding(false)
    setDraftID('')
  }

  const saveAliases = useMutation({
    mutationFn: (rows: { m: ModelView; alias: string }[]) =>
      Promise.all(rows.map(({ m, alias }) => api.patchModel(m.provider_id, m.id, { alias }))),
    onSuccess: (_res, rows) => {
      toast.success(t('models.aliasesSaved'))
      // Keep the saved values on screen instead of snapping back to the
      // pre-refetch rows.
      setDrafts((d) => {
        const next = { ...d }
        for (const { m, alias } of rows) next[rowKey(m)] = alias
        return next
      })
      qc.invalidateQueries({ queryKey: ['models'] })
      qc.invalidateQueries({ queryKey: ['provider-models'] })
      qc.invalidateQueries({ queryKey: ['playground-models'] })
    },
    onError: (e) => toast.error(e instanceof ApiError ? e.message : t('drawer.saveFailed')),
  })

  const noCatalogue = !provider.in_memory || catalogueError != null

  return (
    <div>
      <div className="mb-2 flex items-center justify-between gap-2">
        <span className="text-xs text-muted-foreground">
          {t('models.addedCount', { count: models.length })}
          {catalogue && ` · ${t('models.pluginSupports', { count: catalogue.length })}`}
        </span>
        <div className="flex items-center gap-1">
          <RefreshButton pending={refreshPending} onClick={onRefresh} />
          <Button
            variant="outline"
            size="sm"
            disabled={noCatalogue || catalogueLoading}
            onClick={startAdding}
          >
            <Plus className="mr-1 h-3.5 w-3.5" />
            {t('models.add')}
          </Button>
        </div>
      </div>

      {models.length === 0 && !adding ? (
        <p className="rounded-md border border-dashed px-3 py-4 text-center text-xs text-muted-foreground">
          {t('models.empty')}
        </p>
      ) : (
        <div className="overflow-hidden rounded-md border">
          {models.map((m) => {
            const missing = catalogue != null && !catalogueIDs.has(m.id)
            return (
              <div key={rowKey(m)} className="border-b px-3 py-2 last:border-0">
                <div className="flex items-center justify-between gap-3">
                  <div className="min-w-0">
                    <div className="flex items-center gap-2">
                      <span className="truncate font-mono text-sm">{m.name}</span>
                      {missing && <Badge variant="danger">{t('models.removedFromPlugin')}</Badge>}
                    </div>
                    <div className="truncate text-xs text-muted-foreground">
                      {t('models.upstream', { upstream: m.upstream_id, kind: m.kind })}
                    </div>
                  </div>
                  <div className="flex shrink-0 items-center gap-2">
                    <Switch
                      checked={m.enabled}
                      onCheckedChange={(v) => patch.mutate({ m, body: { enabled: v } })}
                    />
                    <IconButton
                      variant="ghost"
                      size="icon-sm"
                      label={t('models.remove')}
                      onClick={() => {
                        if (confirm(t('models.removeConfirm', { name: m.name }))) {
                          remove.mutate(m.id)
                        }
                      }}
                    >
                      <Trash2 className="h-3.5 w-3.5" />
                    </IconButton>
                  </div>
                </div>
                <AliasInput
                  value={aliasOf(m)}
                  placeholder={m.id}
                  onChange={(v) => setDrafts((d) => ({ ...d, [rowKey(m)]: v }))}
                />
              </div>
            )
          })}

          {adding && (
            <DraftModelRow
              available={available}
              value={draftID}
              onChange={setDraftID}
              pending={add.isPending}
              onCancel={cancelAdding}
              onSave={() => add.mutate([draftID])}
            />
          )}
        </div>
      )}

      {stale.length > 0 && (
        <p className="mt-2 text-xs text-amber-600 dark:text-amber-400">
          {t('models.stale', { count: stale.length })}
        </p>
      )}

      {models.length > 0 && (
        <Button
          className="mt-3"
          onClick={() => saveAliases.mutate(changed)}
          disabled={changed.length === 0 || saveAliases.isPending}
        >
          {saveAliases.isPending ? t('models.saving') : t('models.saveAliases')}
        </Button>
      )}

      {!provider.in_memory && (
        <p className="mt-2 text-xs text-muted-foreground">{t('models.notLoaded')}</p>
      )}
    </div>
  )
}

// DraftModelRow is the in-place "add a model" row. It looks like a real row so
// the list never jumps to a dialog; picking a model and saving turns it into a
// permanent row.
function DraftModelRow({
  available, value, onChange, pending, onCancel, onSave,
}: {
  available: PluginModel[]
  value: string
  onChange: (id: string) => void
  pending: boolean
  onCancel: () => void
  onSave: () => void
}) {
  const { t } = useTranslation(['providers', 'common'])
  const selected = available.find((m) => m.id === value)

  if (available.length === 0) {
    return (
      <div className="flex items-center justify-between gap-3 px-3 py-2">
        <span className="text-xs text-muted-foreground">{t('models.allAdded')}</span>
        <Button variant="ghost" size="sm" onClick={onCancel}>{t('common:action.close')}</Button>
      </div>
    )
  }

  return (
    <div className="bg-muted/30 px-3 py-2">
      <div className="flex items-center justify-between gap-3">
        <div className="min-w-0 flex-1">
          <Select value={value} onValueChange={onChange}>
            <SelectTrigger className="h-8 w-full font-mono text-sm">
              <SelectValue placeholder={t('models.selectPlaceholder')} />
            </SelectTrigger>
            <SelectContent>
              {available.map((m) => (
                <SelectItem key={m.id} value={m.id}>
                  <span className="font-mono">{m.id}</span>
                  <span className="text-xs text-muted-foreground">
                    {m.upstream_id !== m.id ? t('models.upstreamPrefix', { id: m.upstream_id }) : ''}{m.kind}
                  </span>
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
          {selected && (
            <div className="mt-1 truncate text-xs text-muted-foreground">
              {t('models.upstream', { upstream: selected.upstream_id, kind: selected.kind })}
            </div>
          )}
        </div>
        <div className="flex shrink-0 items-center gap-1">
          <Button variant="ghost" size="sm" onClick={onCancel} disabled={pending}>
            {t('common:action.cancel')}
          </Button>
          <Button size="sm" onClick={onSave} disabled={!value || pending}>
            {pending ? t('models.adding') : t('models.addBtn')}
          </Button>
        </div>
      </div>
    </div>
  )
}

// AliasInput is controlled: the parent owns the draft and decides when it is
// written to the server.
function AliasInput({
  value, placeholder, onChange,
}: {
  value: string
  placeholder: string
  onChange: (v: string) => void
}) {
  const { t } = useTranslation('providers')
  return (
    <div className="mt-2 flex items-center gap-2">
      <Label className="w-14 shrink-0 text-xs">{t('models.alias')}</Label>
      <Input
        value={value}
        onChange={(e) => onChange(e.target.value)}
        placeholder={t('models.aliasPlaceholder', { name: placeholder })}
        className="h-8 text-xs"
      />
    </div>
  )
}

// requiresBaseURL reports whether a provider must supply its own base URL.
// `undefined` means the plugin is unknown, so nothing can be enforced.
function requiresBaseURL(pluginBaseURL?: string) {
  return pluginBaseURL !== undefined && !pluginBaseURL.trim()
}

// CreateProviderDialog creates a provider instance from a plugin.
function CreateProviderDialog({
  plugins, onClose, onCreated,
}: {
  plugins: Plugin[]
  onClose: () => void
  onCreated: () => void
}) {
  const { t } = useTranslation(['providers', 'common'])
  const usable = plugins.filter((p) => !p.load_error)
  const [pluginID, setPluginID] = React.useState(usable[0]?.id ?? '')
  const [id, setID] = React.useState('')
  const [name, setName] = React.useState('')
  const [baseURL, setBaseURL] = React.useState('')
  const [weight, setWeight] = React.useState(100)
  const [priority, setPriority] = React.useState(0)

  const selected = usable.find((p) => p.id === pluginID)
  // Same rule as the drawer.
  const baseURLRequired = requiresBaseURL(selected?.base_url)
  const baseURLMissing = baseURLRequired && !baseURL.trim()

  // Default the id to the plugin id.
  React.useEffect(() => {
    if (selected && !id) setID(selected.id)
  }, [selected, id])

  const create = useMutation({
    mutationFn: () =>
      api.createProvider({
        id: id.trim(), display_name: name.trim() || id.trim(),
        plugin_id: pluginID, base_url: baseURL.trim(), weight, priority,
      }),
    onSuccess: () => {
      toast.success(t('create.created'))
      onCreated()
    },
    onError: (e) => toast.error(e instanceof ApiError ? e.message : t('create.createFailed')),
  })

  return (
    <AppDialog
      open
      onClose={onClose}
      title={t('create.title')}
      description={t('create.description')}
      width={620}
      footer={
        <>
          <Button variant="outline" onClick={onClose}>{t('common:action.cancel')}</Button>
          <Button onClick={() => create.mutate()} disabled={!pluginID || !id.trim() || baseURLMissing || create.isPending}>
            {t('common:action.create')}
          </Button>
        </>
      }
    >
      <div className="space-y-3">
        <div className="space-y-1.5">
          <Label>{t('create.plugin')}</Label>
          {usable.length === 0 ? (
            <p className="rounded-md border border-dashed px-3 py-4 text-center text-xs text-muted-foreground">
              {t('create.noPlugins')}
            </p>
          ) : (
            <Select
              value={pluginID}
              onValueChange={(v) => {
                setPluginID(v)
                setID(v)
              }}
            >
              <SelectTrigger className="w-full">
                <SelectValue placeholder={t('create.selectPlugin')} />
              </SelectTrigger>
              <SelectContent>
                {usable.map((p) => (
                  <SelectItem key={p.id} value={p.id}>
                    <Puzzle className="h-3.5 w-3.5 shrink-0 text-muted-foreground" />
                    <span className="font-mono">{p.id}</span>
                    <span className="text-xs text-muted-foreground">
                      {t('create.pluginMeta', { name: p.name, count: p.model_count })}
                    </span>
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          )}
          {selected && (
            <p className="text-xs text-muted-foreground">
              {selected.name}
              {selected.provider_count > 0 && ` · ${t('create.usedBy', { count: selected.provider_count })}`}
            </p>
          )}
        </div>

        {selected && (
          <>
            <div className="grid grid-cols-2 gap-3">
              <div className="space-y-1.5">
                <Label htmlFor="prov-id">{t('create.providerID')}</Label>
                <Input id="prov-id" value={id} onChange={(e) => setID(e.target.value)} />
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="prov-name">{t('create.displayName')}</Label>
                <Input
                  id="prov-name"
                  value={name}
                  onChange={(e) => setName(e.target.value)}
                  placeholder={id}
                />
              </div>
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="prov-base">
                {t('create.baseURL')}
                {baseURLRequired && <span className="ml-1 text-red-600">*</span>}
              </Label>
              <Input
                id="prov-base"
                value={baseURL}
                onChange={(e) => setBaseURL(e.target.value)}
                placeholder={
                  baseURLRequired
                    ? t('create.pluginBaseURLRequired')
                    : selected.base_url || t('create.pluginBaseURLOptional')
                }
                aria-invalid={baseURLMissing}
                className={baseURLMissing ? 'border-red-500 focus-visible:ring-red-500' : undefined}
              />
              <p className={baseURLMissing ? 'text-xs text-red-600 dark:text-red-400' : 'text-xs text-muted-foreground'}>
                {baseURLRequired
                  ? baseURLMissing
                    ? t('create.pluginBaseURLRequiredMissing')
                    : t('create.pluginBaseURLRequiredProvided')
                  : t('create.pluginDefault', { url: selected.base_url || t('create.undeclared') })}
              </p>
            </div>
            <div className="grid grid-cols-2 gap-3">
              <div className="space-y-1.5">
                <Label htmlFor="prov-weight">{t('create.weight')}</Label>
                <Input
                  id="prov-weight"
                  type="number"
                  value={weight}
                  onChange={(e) => setWeight(Number(e.target.value))}
                />
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="prov-prio">{t('create.priority')}</Label>
                <Input
                  id="prov-prio"
                  type="number"
                  value={priority}
                  onChange={(e) => setPriority(Number(e.target.value))}
                />
              </div>
            </div>
          </>
        )}
      </div>
    </AppDialog>
  )
}
