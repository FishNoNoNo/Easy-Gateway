import * as React from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Link, useParams } from 'react-router-dom'
import { toast } from 'sonner'
import { ArrowLeft, KeyRound } from 'lucide-react'
import { PageHeader } from '@/components/page-header'
import { StatCard } from '@/components/common/stat-card'
import { DataTable, type Column } from '@/components/data-table/data-table'
import { StatusBadge } from '@/components/common/status-badge'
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
  const [editing, setEditing] = React.useState(false)

  const detail = useQuery({ queryKey: ['user', id], queryFn: () => api.user(id) })

  if (detail.isLoading) return <Skeleton className="h-96" />
  if (detail.isError || !detail.data) {
    return (
      <div>
        <Link to="/users" className="mb-4 inline-flex items-center gap-1 text-sm text-muted-foreground">
          <ArrowLeft className="h-3.5 w-3.5" /> 返回用户列表
        </Link>
        <div className="rounded-lg border bg-card py-16 text-center text-sm text-muted-foreground">
          用户不存在或无权访问
        </div>
      </div>
    )
  }

  const { user, summary, keys, requests } = detail.data

  const keyColumns: Column<ApiKey>[] = [
    { key: 'name', header: '名称', cell: (k) => k.name || '(未命名)' },
    {
      key: 'prefix',
      header: '密钥前缀',
      cell: (k) => (
        <code className="font-mono text-xs" title="完整密钥只在签发时显示一次">{k.prefix}…</code>
      ),
    },
    { key: 'status', header: '状态', cell: (k) => <StatusBadge status={k.status} /> },
    {
      key: 'quota',
      header: '已用',
      align: 'right',
      cell: (k) => <span className="tabular-nums">{formatUsd(k.used_micros, 4)}</span>,
    },
    { key: 'created', header: '创建时间', cell: (k) => <span className="text-xs">{formatTime(k.created_at)}</span> },
  ]

  const reqColumns: Column<RequestRow>[] = [
    { key: 'time', header: '时间', cell: (r) => <span className="text-xs">{formatTime(r.created_at)}</span> },
    { key: 'model', header: '模型', cell: (r) => <span className="font-mono text-xs">{r.public_model}</span> },
    { key: 'status', header: '状态', cell: (r) => <StatusBadge status={r.status} /> },
    { key: 'latency', header: '耗时', align: 'right', cell: (r) => formatDuration(r.latency_ms) },
    {
      key: 'tokens',
      header: 'in / out',
      align: 'right',
      cell: (r) => <span className="tabular-nums text-xs">{formatNumber(r.input_tokens)} / {formatNumber(r.output_tokens)}</span>,
    },
    { key: 'cost', header: '成本', align: 'right', cell: (r) => <span className="tabular-nums">{formatUsd(r.cost_micros, 6)}</span> },
  ]

  return (
    <div>
      <Link to="/users" className="mb-3 inline-flex items-center gap-1 text-sm text-muted-foreground hover:text-foreground">
        <ArrowLeft className="h-3.5 w-3.5" /> 返回用户列表
      </Link>

      <PageHeader
        title={user.email}
        description={`${user.id} · ${user.role === 'admin' ? '管理员' : '用户'}`}
        actions={
          <Button variant="outline" size="sm" onClick={() => setEditing(true)}>
            编辑
          </Button>
        }
      />

      <div className="grid gap-4 sm:grid-cols-2 xl:grid-cols-4">
        <StatCard
          label="额度"
          value={user.quota_micros === 0 ? '不限' : formatUsd(user.quota_micros, 2)}
          hint={`已用 ${formatUsd(user.used_micros, 4)}`}
        />
        <StatCard label="今日请求" value={formatNumber(summary.today_requests)} hint={`今日成本 ${formatUsd(summary.today_cost_micros, 4)}`} />
        <StatCard label="API 密钥" value={summary.key_count} hint="有效密钥数" icon={<KeyRound className="h-4 w-4" />} />
        <StatCard label="最后活跃" value={formatRelative(summary.last_seen)} hint={formatTime(summary.last_seen)} />
      </div>

      <Card className="mt-4">
        <CardHeader><CardTitle>该用户的 API 密钥</CardTitle></CardHeader>
        <CardContent className="p-0">
          <DataTable
            columns={keyColumns}
            rows={keys.items}
            empty="该用户还没有密钥"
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
            <CardTitle>最近调用</CardTitle>
            <Link to={`/requests?user_id=${user.id}`} className="text-xs text-primary hover:underline">
              查看全部
            </Link>
          </div>
        </CardHeader>
        <CardContent className="p-0">
          <DataTable
            columns={reqColumns}
            rows={requests.items}
            empty="该用户还没有调用记录"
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
      toast.success('已保存')
      onSaved()
    },
    onError: (e) => toast.error(e instanceof ApiError ? e.message : '保存失败'),
  })

  return (
    <Dialog
      open
      onClose={onClose}
      title={`编辑用户 · ${user.email}`}
      footer={
        <>
          <Button variant="outline" onClick={onClose}>取消</Button>
          <Button onClick={() => save.mutate()} disabled={save.isPending}>保存</Button>
        </>
      }
    >
      <div className="space-y-3">
        <div className="grid grid-cols-2 gap-3">
          <div className="space-y-1.5">
            <Label>角色</Label>
            <Select value={role} onValueChange={setRole}>
              <SelectTrigger className="w-full"><SelectValue /></SelectTrigger>
              <SelectContent>
                <SelectItem value="user">用户</SelectItem>
                <SelectItem value="admin">管理员</SelectItem>
              </SelectContent>
            </Select>
          </div>
          <div className="space-y-1.5">
            <Label>状态</Label>
            <Select value={status} onValueChange={setStatus}>
              <SelectTrigger className="w-full"><SelectValue /></SelectTrigger>
              <SelectContent>
                <SelectItem value="active">已启用</SelectItem>
                <SelectItem value="disabled">已禁用</SelectItem>
              </SelectContent>
            </Select>
          </div>
        </div>
        <div className="grid grid-cols-2 gap-3">
          <div className="space-y-1.5">
            <Label>额度（USD，0 = 不限）</Label>
            <Input type="number" value={quota} onChange={(e) => setQuota(Number(e.target.value))} />
          </div>
          <div className="space-y-1.5">
            <Label>RPM（0 = 不限）</Label>
            <Input type="number" value={rpm} onChange={(e) => setRPM(Number(e.target.value))} />
          </div>
        </div>
        <div className="space-y-1.5">
          <Label>重置密码（留空则不修改）</Label>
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
