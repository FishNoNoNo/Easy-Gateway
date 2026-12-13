import * as React from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Link, useParams } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import { ArrowLeft, KeyRound } from 'lucide-react'
import { PageHeader } from '@/components/page-header'
import { StatCard } from '@/components/common/stat-card'
import { DataTable, type Column } from '@/components/data-table/data-table'
import { StatusBadge } from '@/components/common/status-badge'
import { RefreshButton } from '@/components/common/refresh-button'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { AppDialog as Dialog } from '@/components/app-dialog'
import { Skeleton } from '@/components/ui/skeleton'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { api } from '@/lib/endpoints'
import { ApiError } from '@/lib/api'
import {
  formatDuration, formatNumber, formatRelative, formatTime, formatUsd, usdToMicros,
} from '@/lib/format'
import type { ApiKey, RequestRow } from '@/types/api'

export function UserDetailPage() {
  const { id = '' } = useParams()
  const qc = useQueryClient()
  const { t } = useTranslation(['userDetail', 'common'])
  const [editing, setEditing] = React.useState(false)

  const detail = useQuery({ queryKey: ['user', id], queryFn: () => api.user(id) })

  if (detail.isLoading) return <Skeleton className="h-96" />
  if (detail.isError || !detail.data) {
    return (
      <div>
        <Link to="/users" className="mb-4 inline-flex items-center gap-1 text-sm text-muted-foreground">
          <ArrowLeft className="h-3.5 w-3.5" /> {t('back')}
        </Link>
        <div className="rounded-lg border bg-card py-16 text-center text-sm text-muted-foreground">
          {t('notFound')}
        </div>
      </div>
    )
  }

  const { user, summary, keys, requests } = detail.data

  const keyColumns: Column<ApiKey>[] = [
    { key: 'name', header: t('columns.name'), cell: (k) => k.name || t('columns.unnamed') },
    {
      key: 'prefix',
      header: t('columns.prefix'),
      cell: (k) => (
        <code className="font-mono text-xs" title={t('apiKeys:columns.prefixHint')}>{k.prefix}…</code>
      ),
    },
    { key: 'status', header: t('columns.status'), cell: (k) => <StatusBadge status={k.status} /> },
    {
      key: 'quota',
      header: t('columns.used'),
      align: 'right',
      cell: (k) => <span className="tabular-nums">{formatUsd(k.used_micros, 4)}</span>,
    },
    { key: 'created', header: t('columns.created'), cell: (k) => <span className="text-xs">{formatTime(k.created_at)}</span> },
  ]

  const reqColumns: Column<RequestRow>[] = [
    { key: 'time', header: t('columns.time'), cell: (r) => <span className="text-xs">{formatTime(r.created_at)}</span> },
    { key: 'model', header: t('columns.model'), cell: (r) => <span className="font-mono text-xs">{r.public_model}</span> },
    { key: 'status', header: t('columns.status'), cell: (r) => <StatusBadge status={r.status} /> },
    { key: 'latency', header: t('columns.latency'), align: 'right', cell: (r) => formatDuration(r.latency_ms) },
    {
      key: 'tokens',
      header: t('columns.tokens'),
      align: 'right',
      cell: (r) => <span className="tabular-nums text-xs">{formatNumber(r.input_tokens)} / {formatNumber(r.output_tokens)}</span>,
    },
    { key: 'cost', header: t('columns.cost'), align: 'right', cell: (r) => <span className="tabular-nums">{formatUsd(r.cost_micros, 6)}</span> },
  ]

  return (
    <div>
      <Link to="/users" className="mb-3 inline-flex items-center gap-1 text-sm text-muted-foreground hover:text-foreground">
        <ArrowLeft className="h-3.5 w-3.5" /> {t('back')}
      </Link>

      <PageHeader
        title={user.email}
        description={`${user.id} · ${t(`common:role.${user.role}`, { defaultValue: user.role })}`}
        actions={
          <>
            <RefreshButton pending={detail.isFetching} onClick={() => detail.refetch()} />
            <Button variant="outline" size="sm" onClick={() => setEditing(true)}>
              {t('common:action.edit')}
            </Button>
          </>
        }
      />

      <div className="grid gap-4 sm:grid-cols-2 xl:grid-cols-4">
        <StatCard
          label={t('quota')}
          value={user.quota_micros === 0 ? t('unlimited') : formatUsd(user.quota_micros, 2)}
          hint={t('used', { amount: formatUsd(user.used_micros, 4) })}
        />
        <StatCard
          label={t('todayRequests')}
          value={formatNumber(summary.today_requests)}
          hint={t('todayCost', { amount: formatUsd(summary.today_cost_micros, 4) })}
        />
        <StatCard label={t('apiKeys')} value={summary.key_count} hint={t('validKeys')} icon={<KeyRound className="h-4 w-4" />} />
        <StatCard label={t('lastSeen')} value={formatRelative(summary.last_seen)} hint={formatTime(summary.last_seen)} />
      </div>

      <Card className="mt-4">
        <CardHeader><CardTitle>{t('keysTitle')}</CardTitle></CardHeader>
        <CardContent className="p-0">
          <DataTable
            columns={keyColumns}
            rows={keys.items}
            empty={t('noKeys')}
            rowKey={(k) => k.id}
            page={keys.page}
            pageSize={keys.page_size}
            total={keys.total}
            onPage={() => {}}
            onPageSize={() => {}}
          />
        </CardContent>
      </Card>

      <Card className="mt-4">
        <CardHeader>
          <div className="flex items-center justify-between">
            <CardTitle>{t('requestsTitle')}</CardTitle>
            <Link to={`/requests?user_id=${user.id}`} className="text-xs text-primary hover:underline">
              {t('common:action.viewAll')}
            </Link>
          </div>
        </CardHeader>
        <CardContent className="p-0">
          <DataTable
            columns={reqColumns}
            rows={requests.items}
            empty={t('noRequests')}
            rowKey={(r) => r.id}
            page={requests.page}
            pageSize={requests.page_size}
            total={requests.total}
            onPage={() => {}}
            onPageSize={() => {}}
          />
        </CardContent>
      </Card>

      {editing && (
        <EditUserDialog
          user={user}
          onClose={() => setEditing(false)}
          onSaved={() => {
            setEditing(false)
            qc.invalidateQueries({ queryKey: ['user', id] })
            qc.invalidateQueries({ queryKey: ['users'] })
          }}
        />
      )}
    </div>
  )
}

function EditUserDialog({
  user, onClose, onSaved,
}: {
  user: { id: string; email: string; role: string; status: string; quota_micros: number; rpm_limit: number }
  onClose: () => void
  onSaved: () => void
}) {
  const { t } = useTranslation(['userDetail', 'common'])
  const [role, setRole] = React.useState(user.role)
  const [status, setStatus] = React.useState(user.status)
  const [quota, setQuota] = React.useState(user.quota_micros / 1e6)
  const [rpm, setRPM] = React.useState(user.rpm_limit)
  const [password, setPassword] = React.useState('')

  const save = useMutation({
    mutationFn: () =>
      api.patchUser(user.id, {
        role, status, quota_micros: usdToMicros(quota), rpm_limit: rpm,
        ...(password ? { password } : {}),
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
      title={t('editTitle', { email: user.email })}
      footer={
        <>
          <Button variant="outline" onClick={onClose}>{t('common:action.cancel')}</Button>
          <Button onClick={() => save.mutate()} disabled={save.isPending}>{t('common:action.save')}</Button>
        </>
      }
    >
      <div className="space-y-3">
        <div className="grid grid-cols-2 gap-3">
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
            <Label>{t('form.status')}</Label>
            <Select value={status} onValueChange={setStatus}>
              <SelectTrigger className="w-full"><SelectValue /></SelectTrigger>
              <SelectContent>
                <SelectItem value="active">{t('common:status.active')}</SelectItem>
                <SelectItem value="disabled">{t('common:status.disabled')}</SelectItem>
              </SelectContent>
            </Select>
          </div>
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
        <div className="space-y-1.5">
          <Label>{t('form.resetPassword')}</Label>
          <Input
            type="password"
            name="admin-reset-password"
            // A password being set by an administrator, not a login: keeps the
            // credential manager from offering to fill or update it.
            autoComplete="new-password"
            value={password}
            onChange={(e) => setPassword(e.target.value)}
          />
        </div>
      </div>
    </Dialog>
  )
}
