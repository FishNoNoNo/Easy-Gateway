import * as React from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import { Copy, Plus, Trash2 } from 'lucide-react'
import { Badge } from '@/components/ui/badge'
import { PageHeader } from '@/components/page-header'
import { DataTable, type Column } from '@/components/data-table/data-table'
import { StatusSwitch } from '@/components/common/status-switch'
import { RefreshButton } from '@/components/common/refresh-button'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { AppDialog as Dialog } from '@/components/app-dialog'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { useAuth } from '@/hooks/auth'
import { api } from '@/lib/endpoints'
import { ApiError } from '@/lib/api'
import { formatTime, formatUsd, usdToMicros } from '@/lib/format'
import type { ApiKey, IssuedKey, User } from '@/types/api'

export function ApiKeysPage() {
  const qc = useQueryClient()
  const { auth } = useAuth()
  const { t } = useTranslation(['apiKeys', 'common'])
  const isAdmin = auth.role === 'admin'
  const [page, setPage] = React.useState(1)
  const [pageSize, setPageSize] = React.useState(20)
  // "My" section: own keys first, even for an administrator. An admin can
  // still switch the filter to another user or to everyone.
  const [userFilter, setUserFilter] = React.useState(auth.userID)
  const [editing, setEditing] = React.useState<ApiKey | null>(null)
  const [creating, setCreating] = React.useState(false)
  const [issued, setIssued] = React.useState<IssuedKey | null>(null)

  // Only administrators may enumerate users; for anyone else the list is just
  // themselves and the selector is not shown.
  const users = useQuery({
    queryKey: ['users', 'all'],
    queryFn: () => api.users({ page_size: 500 }),
    enabled: isAdmin,
  })
  const keys = useQuery({
    queryKey: ['api-keys', page, pageSize, userFilter],
    queryFn: () => api.apiKeys({ page, page_size: pageSize, user_id: userFilter || undefined }),
  })

  const del = useMutation({
    mutationFn: (id: string) => api.deleteApiKey(id),
    onSuccess: () => {
      toast.success(t('revoked'))
      qc.invalidateQueries({ queryKey: ['api-keys'] })
    },
    onError: (e) => toast.error(e instanceof ApiError ? e.message : t('revokeFailed')),
  })

  // In-row enable/disable, optimistic with rollback like the users page.
  const toggleStatus = useMutation({
    mutationFn: ({ k, active }: { k: ApiKey; active: boolean }) =>
      api.patchApiKey(k.id, { status: active ? 'active' : 'disabled' }),
    onMutate: async ({ k, active }) => {
      await qc.cancelQueries({ queryKey: ['api-keys'] })
      const prev = qc.getQueriesData<Awaited<ReturnType<typeof api.apiKeys>>>({ queryKey: ['api-keys'] })
      const next = active ? 'active' : 'disabled'
      for (const [key, data] of prev) {
        if (!data) continue
        qc.setQueryData(key, {
          ...data,
          items: data.items.map((row) => (row.id === k.id ? { ...row, status: next } : row)),
        })
      }
      return { prev }
    },
    onError: (e, _vars, ctx) => {
      for (const [key, data] of ctx?.prev ?? []) qc.setQueryData(key, data)
      toast.error(e instanceof ApiError ? e.message : t('updatedFailed'))
    },
    onSettled: () => {
      qc.invalidateQueries({ queryKey: ['api-keys'] })
      qc.invalidateQueries({ queryKey: ['user'] })
    },
  })

  const columns: Column<ApiKey>[] = [
    {
      key: 'name',
      header: t('columns.name'),
      cell: (k) => (
        <div>
          <div className="flex items-center gap-1.5">
            <span className="font-medium">{k.name || t('columns.unnamed')}</span>
            {k.purpose === 'playground' && (
              <Badge variant="outline" className="text-[10px]">{t('columns.testKey')}</Badge>
            )}
          </div>
          <div className="text-xs text-muted-foreground">{k.user_email || k.user_id}</div>
        </div>
      ),
    },
    {
      key: 'prefix',
      // The full key is only ever held at issuance: the row stores nothing but
      // a hash, so there is deliberately nothing here to copy.
      header: t('columns.prefix'),
      cell: (k) => (
        <code className="rounded bg-muted px-1.5 py-0.5 font-mono text-xs" title={t('columns.prefixHint')}>
          {k.prefix}…
        </code>
      ),
    },
    {
      key: 'status',
      header: t('columns.status'),
      cell: (k) => (
        <StatusSwitch
          subject={t('subject')}
          checked={k.status === 'active'}
          pending={toggleStatus.isPending && toggleStatus.variables?.k.id === k.id}
          onChange={(active) => toggleStatus.mutate({ k, active })}
        />
      ),
    },
    {
      key: 'quota',
      header: t('columns.quota'),
      align: 'right',
      cell: (k) => (
        <div className="tabular-nums">
          <div>{k.quota_micros === 0 ? t('common:units.unlimited') : formatUsd(k.quota_micros, 2)}</div>
          <div className="text-xs text-muted-foreground">{formatUsd(k.used_micros, 4)}</div>
        </div>
      ),
    },
    {
      key: 'rpm',
      header: t('columns.rpm'),
      align: 'right',
      cell: (k) => <span className="tabular-nums">{k.rpm_limit || t('common:units.unlimited')}</span>,
    },
    { key: 'created', header: t('columns.created'), cell: (k) => <span className="text-xs">{formatTime(k.created_at)}</span> },
    {
      key: 'actions',
      header: '',
      align: 'right',
      cell: (k) => (
        <div className="flex justify-end gap-1">
          <Button variant="ghost" size="sm" onClick={() => setEditing(k)}>{t('common:action.edit')}</Button>
          <Button
            variant="ghost"
            size="sm"
            onClick={() => {
              if (confirm(t('revokeConfirm', { name: k.name || k.id }))) del.mutate(k.id)
            }}
          >
            <Trash2 className="h-3.5 w-3.5" />
          </Button>
        </div>
      ),
    },
  ]

  return (
    <div>
      <PageHeader
        title={t('title')}
        description={t('description')}
        actions={
          <>
            <RefreshButton
              pending={keys.isFetching}
              onClick={() => {
                keys.refetch()
                if (isAdmin) users.refetch()
              }}
            />
            <Button size="sm" onClick={() => setCreating(true)}>
              <Plus className="mr-1 h-3.5 w-3.5" />
              {t('issue')}
            </Button>
          </>
        }
      />

      {isAdmin && (
        <div className="mb-4 flex flex-wrap items-center gap-2">
          <Select value={userFilter || 'all'} onValueChange={(v) => { setUserFilter(v === 'all' ? '' : v); setPage(1) }}>
            <SelectTrigger className="w-52"><SelectValue placeholder={t('allUsers')} /></SelectTrigger>
            <SelectContent>
              <SelectItem value="all">{t('allUsers')}</SelectItem>
              {(users.data?.items ?? []).map((u: User) => (
                <SelectItem key={u.id} value={u.id}>
                  {u.email}
                  {u.id === auth.userID && <span className="text-xs text-muted-foreground">{t('requests:me')}</span>}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
          <span className="text-xs text-muted-foreground">{t('selfHint')}</span>
        </div>
      )}

      <DataTable
        columns={columns}
        rows={keys.data?.items ?? []}
        loading={keys.isLoading}
        empty={t('empty')}
        rowKey={(k) => k.id}
        page={page}
        pageSize={pageSize}
        total={keys.data?.total ?? 0}
        onPage={setPage}
        onPageSize={(n) => { setPageSize(n); setPage(1) }}
      />

      {creating && (
        <CreateKeyDialog
          users={users.data?.items ?? []}
          defaultUserID={auth.userID}
          selfOnly={!isAdmin}
          onClose={() => setCreating(false)}
          onCreated={(k) => {
            setCreating(false)
            setIssued(k)
            qc.invalidateQueries({ queryKey: ['api-keys'] })
          }}
        />
      )}

      {issued && (
        <Dialog
          open
          onClose={() => setIssued(null)}
          title={t('issuedTitle')}
          description={t('issuedDesc')}
        >
          <div className="rounded-md border bg-muted p-3">
            <code className="break-all font-mono text-sm">{issued.key}</code>
          </div>
          <Button className="mt-3 w-full" onClick={() => copy(issued.key, t)}>
            <Copy className="mr-1 h-3.5 w-3.5" />
            {t('common:action.copy')}
          </Button>
        </Dialog>
      )}

      {editing && (
        <EditKeyDialog
          apiKey={editing}
          onClose={() => setEditing(null)}
          onSaved={() => {
            setEditing(null)
            qc.invalidateQueries({ queryKey: ['api-keys'] })
          }}
        />
      )}
    </div>
  )
}

function CreateKeyDialog({
  users, defaultUserID, selfOnly, onClose, onCreated,
}: {
  users: User[]
  /** Preselected owner; an administrator defaults to themselves. */
  defaultUserID: string
  /** A non-admin may only mint a key for their own account. */
  selfOnly: boolean
  onClose: () => void
  onCreated: (k: IssuedKey) => void
}) {
  const { t } = useTranslation(['apiKeys', 'common'])
  const [userID, setUserID] = React.useState(defaultUserID || users[0]?.id || '')
  const [name, setName] = React.useState('')
  const [quota, setQuota] = React.useState(0)
  const [rpm, setRPM] = React.useState(0)

  // The user list only loads for administrators, so fall back to the id when
  // there is no row to show a label from.
  const ownerLabel = users.find((u) => u.id === userID)?.email

  const create = useMutation({
    mutationFn: () =>
      api.createApiKey({
        user_id: userID, name: name.trim() || 'default',
        quota_micros: usdToMicros(quota), rpm_limit: rpm,
      }),
    onSuccess: onCreated,
    onError: (e) => toast.error(e instanceof ApiError ? e.message : t('createFailed')),
  })

  return (
    <Dialog
      open
      onClose={onClose}
      title={t('createTitle')}
      footer={
        <>
          <Button variant="outline" onClick={onClose}>{t('common:action.cancel')}</Button>
          <Button onClick={() => create.mutate()} disabled={!userID || create.isPending}>
            {t('issue')}
          </Button>
        </>
      }
    >
      <div className="space-y-3">
        <div className="space-y-1.5">
          <Label>{t('form.owner')}</Label>
          {selfOnly ? (
            <p className="rounded-md border px-3 py-2 text-sm">
              {ownerLabel || userID || t('currentAccount')}
            </p>
          ) : (
            <Select value={userID} onValueChange={setUserID}>
              <SelectTrigger className="w-full"><SelectValue placeholder={t('selectUser')} /></SelectTrigger>
              <SelectContent>
                {users.map((u) => (
                  <SelectItem key={u.id} value={u.id}>{u.email}</SelectItem>
                ))}
              </SelectContent>
            </Select>
          )}
        </div>
        <div className="space-y-1.5">
          <Label>{t('form.name')}</Label>
          <Input value={name} onChange={(e) => setName(e.target.value)} placeholder={t('namePlaceholder')} />
        </div>
        <div className="grid grid-cols-2 gap-3">
          <div className="space-y-1.5">
            <Label>{t('form.quota')}</Label>
            <Input type="number" value={quota} onChange={(e) => setQuota(Number(e.target.value))} />
          </div>
          <div className="space-y-1.5">
            <Label>{t('form.rpm')}</Label>
            <Input type="number" value={rpm} onChange={(e) => setRPM(Number(e.target.value))} />
          </div>
        </div>
      </div>
    </Dialog>
  )
}

function EditKeyDialog({
  apiKey, onClose, onSaved,
}: {
  apiKey: ApiKey
  onClose: () => void
  onSaved: () => void
}) {
  const { t } = useTranslation(['apiKeys', 'common'])
  const [name, setName] = React.useState(apiKey.name)
  const [status, setStatus] = React.useState(apiKey.status)
  const [quota, setQuota] = React.useState(apiKey.quota_micros / 1e6)
  const [rpm, setRPM] = React.useState(apiKey.rpm_limit)

  const save = useMutation({
    mutationFn: () =>
      api.patchApiKey(apiKey.id, {
        name, status, quota_micros: usdToMicros(quota), rpm_limit: rpm,
      }),
    onSuccess: () => {
      toast.success(t('saved'))
      onSaved()
    },
    onError: (e) => toast.error(e instanceof ApiError ? e.message : t('saveFailed')),
  })

  return (
    <Dialog
      open
      onClose={onClose}
      title={t('editTitle', { prefix: apiKey.prefix })}
      footer={
        <>
          <Button variant="outline" onClick={onClose}>{t('common:action.cancel')}</Button>
          <Button onClick={() => save.mutate()} disabled={save.isPending}>{t('common:action.save')}</Button>
        </>
      }
    >
      <div className="space-y-3">
        <div className="space-y-1.5">
          <Label>{t('form.name')}</Label>
          <Input value={name} onChange={(e) => setName(e.target.value)} />
        </div>
        <div className="space-y-1.5">
          <Label>{t('form.status')}</Label>
          <Select value={status} onValueChange={setStatus}>
            <SelectTrigger className="w-full"><SelectValue /></SelectTrigger>
            <SelectContent>
              <SelectItem value="active">{t('common:status.active')}</SelectItem>
              <SelectItem value="disabled">{t('common:status.disabled')}</SelectItem>
            </SelectContent>
          </Select>
        </div>
        <div className="grid grid-cols-2 gap-3">
          <div className="space-y-1.5">
            <Label>{t('form.quota')}</Label>
            <Input type="number" value={quota} onChange={(e) => setQuota(Number(e.target.value))} />
          </div>
          <div className="space-y-1.5">
            <Label>{t('form.rpm')}</Label>
            <Input type="number" value={rpm} onChange={(e) => setRPM(Number(e.target.value))} />
          </div>
        </div>
        <p className="text-xs text-muted-foreground">{t('hashNote')}</p>
      </div>
    </Dialog>
  )
}

async function copy(text: string, t: (k: string) => string) {
  try {
    await navigator.clipboard.writeText(text)
    toast.success(t('common:copy.done'))
  } catch {
    toast.error(t('common:copy.failed'))
  }
}
