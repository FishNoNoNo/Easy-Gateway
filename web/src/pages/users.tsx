import * as React from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useNavigate } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import { Plus, Search } from 'lucide-react'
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
import { useDebouncedCallback } from '@/hooks/use-debounce'
import { api } from '@/lib/endpoints'
import { ApiError } from '@/lib/api'
import { formatNumber, formatRelative, formatTime, formatUsd, usdToMicros } from '@/lib/format'
import type { User } from '@/types/api'

export function UsersPage() {
  const qc = useQueryClient()
  const navigate = useNavigate()
  const { auth } = useAuth()
  const { t } = useTranslation(['users', 'common'])
  const [page, setPage] = React.useState(1)
  const [pageSize, setPageSize] = React.useState(20)
  // `q` is what is typed; `applied` is the term actually sent to the server.
  // Typing applies itself after a short pause; Enter and the search button
  // apply immediately.
  const [q, setQ] = React.useState('')
  const [applied, setApplied] = React.useState('')
  const [role, setRole] = React.useState('')
  const [creating, setCreating] = React.useState(false)

  // Typing is debounced so a half-typed address does not hit the server; Enter,
  // the search button and Escape apply at once.
  const debouncedApply = useDebouncedCallback((term: string) => {
    setApplied(term.trim())
    setPage(1)
  }, 400)

  const applySearch = (term: string) => {
    debouncedApply.cancel()
    setApplied(term.trim())
    setPage(1)
  }

  const users = useQuery({
    queryKey: ['users', page, pageSize, applied, role],
    queryFn: () => api.users({ page, page_size: pageSize, q: applied || undefined, role: role || undefined }),
  })

  // In-row enable/disable. The row flips optimistically so the switch feels
  // immediate, and rolls back if the server rejects it.
  const toggleStatus = useMutation({
    mutationFn: ({ u, active }: { u: User; active: boolean }) =>
      api.patchUser(u.id, { status: active ? 'active' : 'disabled' }),
    onMutate: async ({ u, active }) => {
      await qc.cancelQueries({ queryKey: ['users'] })
      const prev = qc.getQueriesData<Awaited<ReturnType<typeof api.users>>>({ queryKey: ['users'] })
      const next = active ? 'active' : 'disabled'
      for (const [key, data] of prev) {
        if (!data) continue
        qc.setQueryData(key, {
          ...data,
          items: data.items.map((row) => (row.id === u.id ? { ...row, status: next } : row)),
        })
      }
      return { prev }
    },
    onError: (e, _vars, ctx) => {
      for (const [key, data] of ctx?.prev ?? []) qc.setQueryData(key, data)
      toast.error(e instanceof ApiError ? e.message : t('updatedFailed'))
    },
    onSettled: () => qc.invalidateQueries({ queryKey: ['users'] }),
  })

  const columns: Column<User>[] = [
    {
      key: 'email',
      header: t('columns.user'),
      cell: (u) => (
        <div>
          <div className="font-medium">{u.email}</div>
          <div className="font-mono text-xs text-muted-foreground">{u.id}</div>
        </div>
      ),
    },
    {
      key: 'role',
      header: t('columns.role'),
      cell: (u) => <span className="text-xs">{t(`common:role.${u.role}`, { defaultValue: u.role })}</span>,
    },
    {
      key: 'status',
      header: t('columns.enabled'),
      cell: (u) => (
        <StatusSwitch
          subject={t('columns.user')}
          checked={u.status === 'active'}
          pending={toggleStatus.isPending && toggleStatus.variables?.u.id === u.id}
          disabled={u.id === auth.userID}
          disabledReason={t('cannotDisableSelf')}
          onChange={(active) => toggleStatus.mutate({ u, active })}
        />
      ),
    },
    {
      key: 'quota',
      header: t('columns.quota'),
      align: 'right',
      cell: (u) => (
        <div className="tabular-nums">
          <div>{u.quota_micros === 0 ? t('common:units.unlimited') : formatUsd(u.quota_micros, 2)}</div>
          <div className="text-xs text-muted-foreground">{formatUsd(u.used_micros, 4)}</div>
        </div>
      ),
    },
    {
      key: 'keys',
      header: t('columns.keys'),
      align: 'right',
      cell: (u) => <span className="tabular-nums">{u.key_count ?? 0}</span>,
    },
    {
      key: 'today',
      header: t('columns.today'),
      align: 'right',
      cell: (u) => (
        <div className="tabular-nums">
          <div>{formatNumber(u.today_requests ?? 0)}</div>
          <div className="text-xs text-muted-foreground">{formatUsd(u.today_cost_micros ?? 0, 2)}</div>
        </div>
      ),
    },
    {
      key: 'last',
      header: t('columns.lastSeen'),
      cell: (u) => <span className="text-xs text-muted-foreground">{formatRelative(u.last_seen)}</span>,
    },
    {
      key: 'created',
      header: t('columns.created'),
      cell: (u) => <span className="text-xs text-muted-foreground">{formatTime(u.created_at)}</span>,
    },
  ]

  return (
    <div>
      <PageHeader
        title={t('title')}
        description={t('description')}
        actions={
          <>
            <RefreshButton pending={users.isFetching} onClick={() => users.refetch()} />
            <Button size="sm" onClick={() => setCreating(true)}>
              <Plus className="mr-1 h-3.5 w-3.5" />
              {t('new')}
            </Button>
          </>
        }
      />

      <div className="mb-4 flex flex-wrap items-center gap-2">
        <div className="relative w-64">
          <Search className="absolute left-2.5 top-2.5 h-3.5 w-3.5 text-muted-foreground" />
          <Input
            // keep autofill out of the search box: without these, Chrome
            // classifies it as the page's username field and writes the saved
            // account's address here whenever the create-user dialog's
            // password field triggers credential autofill.
            type="search"
            name="q"
            autoComplete="off"
            value={q}
            onChange={(e) => {
              setQ(e.target.value)
              debouncedApply(e.target.value)
            }}
            onKeyDown={(e) => {
              // Ignore Enter that confirms an IME candidate (e.g. pinyin input).
              if (e.key === 'Enter' && !e.nativeEvent.isComposing) applySearch(q)
              if (e.key === 'Escape') { setQ(''); applySearch('') }
            }}
            placeholder={t('searchPlaceholder')}
            className="pl-8 [&::-webkit-search-cancel-button]:hidden"
          />
        </div>
        <Button variant="outline" size="sm" onClick={() => applySearch(q)}>
          {t('common:action.search')}
        </Button>
        {applied && (
          <Button variant="ghost" size="sm" onClick={() => { setQ(''); applySearch('') }}>
            {t('common:action.clear')}
          </Button>
        )}
        <Select value={role || 'all'} onValueChange={(v) => { setRole(v === 'all' ? '' : v); setPage(1) }}>
          <SelectTrigger className="w-36"><SelectValue placeholder={t('allRoles')} /></SelectTrigger>
          <SelectContent>
            <SelectItem value="all">{t('allRoles')}</SelectItem>
            <SelectItem value="admin">{t('common:role.admin')}</SelectItem>
            <SelectItem value="user">{t('common:role.user')}</SelectItem>
          </SelectContent>
        </Select>
      </div>

      <DataTable
        columns={columns}
        rows={users.data?.items ?? []}
        loading={users.isLoading}
        empty={t('empty')}
        rowKey={(u) => u.id}
        onRowClick={(u) => navigate(`/users/${u.id}`)}
        page={page}
        pageSize={pageSize}
        total={users.data?.total ?? 0}
        onPage={setPage}
        onPageSize={(n) => { setPageSize(n); setPage(1) }}
      />

      {creating && (
        <CreateUserDialog
          onClose={() => setCreating(false)}
          onCreated={() => {
            setCreating(false)
            // The new account must be visible right away: drop any leftover
            // search/role filter and go back to the first page, where the
            // newest account sits.
            setQ('')
            debouncedApply.cancel()
            setApplied('')
            setRole('')
            setPage(1)
            qc.invalidateQueries({ queryKey: ['users'] })
          }}
        />
      )}
    </div>
  )
}

function CreateUserDialog({ onClose, onCreated }: { onClose: () => void; onCreated: () => void }) {
  const { t } = useTranslation(['users', 'common'])
  const [email, setEmail] = React.useState('')
  const [password, setPassword] = React.useState('')
  const [role, setRole] = React.useState('user')
  const [quota, setQuota] = React.useState(0)
  const [rpm, setRPM] = React.useState(0)

  const create = useMutation({
    mutationFn: () =>
      api.createUser({
        email: email.trim(), password, role,
        quota_micros: usdToMicros(quota), rpm_limit: rpm,
      }),
    onSuccess: () => {
      toast.success(t('created'))
      onCreated()
    },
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
          <Button
            onClick={() => create.mutate()}
            disabled={!email.trim() || !password || create.isPending}
          >
            {t('common:action.create')}
          </Button>
        </>
      }
    >
      <div className="space-y-3">
        <div className="space-y-1.5">
          <Label>{t('form.email')}</Label>
          <Input
            name="create-user-email"
            autoComplete="off"
            value={email}
            onChange={(e) => setEmail(e.target.value)}
            placeholder="dev@example.com"
          />
        </div>
        <div className="space-y-1.5">
          <Label>{t('form.password')}</Label>
          <Input
            type="password"
            name="create-user-password"
            // "new-password" tells the credential manager this is a password
            // being set, not a login, so choosing a saved account no longer
            // offers to fill this dialog.
            autoComplete="new-password"
            value={password}
            onChange={(e) => setPassword(e.target.value)}
          />
        </div>
        <div className="grid grid-cols-3 gap-3">
          <div className="space-y-1.5">
            <Label>{t('form.role')}</Label>
            <Select value={role} onValueChange={setRole}>
              <SelectTrigger className="w-full"><SelectValue /></SelectTrigger>
              <SelectContent>
                <SelectItem value="user">{t('common:role.user')}</SelectItem>
                <SelectItem value="admin">{t('common:role.admin')}</SelectItem>
              </SelectContent>
            </Select>
          </div>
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
