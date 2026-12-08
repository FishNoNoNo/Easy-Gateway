import * as React from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useNavigate } from 'react-router-dom'
import { toast } from 'sonner'
import { Plus, Search } from 'lucide-react'
import { PageHeader } from '@/components/page-header'
import { DataTable, type Column } from '@/components/data-table/data-table'
import { StatusSwitch } from '@/components/common/status-switch'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { AppDialog as Dialog } from '@/components/app-dialog'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { useAuth } from '@/hooks/auth'
import { api } from '@/lib/endpoints'
import { ApiError } from '@/lib/api'
import { formatNumber, formatRelative, formatTime, formatUsd, usdToMicros } from '@/lib/format'
import type { User } from '@/types/api'

export function UsersPage() {
  const qc = useQueryClient()
  const navigate = useNavigate()
  const { auth } = useAuth()
  const [page, setPage] = React.useState(1)
  const [pageSize, setPageSize] = React.useState(20)
  // `q` is what is typed; `applied` is the term actually sent to the server.
  // The list only re-queries on Enter (or the search button), never while the
  // operator is still typing an address.
  const [q, setQ] = React.useState('')
  const [applied, setApplied] = React.useState('')
  const [role, setRole] = React.useState('')
  const [creating, setCreating] = React.useState(false)

  const applySearch = (term: string) => {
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
      toast.error(e instanceof ApiError ? e.message : '更新失败')
    },
    onSettled: () => qc.invalidateQueries({ queryKey: ['users'] }),
  })

  const columns: Column<User>[] = [
    {
      key: 'email',
      header: '用户',
      cell: (u) => (
        <div>
          <div className="font-medium">{u.email}</div>
          <div className="font-mono text-xs text-muted-foreground">{u.id}</div>
        </div>
      ),
    },
    {
      key: 'role',
      header: '角色',
      cell: (u) => <span className="text-xs">{u.role === 'admin' ? '管理员' : '用户'}</span>,
    },
    {
      key: 'status',
      header: '启用',
      cell: (u) => (
        <StatusSwitch
          subject="用户"
          checked={u.status === 'active'}
          pending={toggleStatus.isPending && toggleStatus.variables?.u.id === u.id}
          disabled={u.id === auth.userID}
          disabledReason="不能停用当前登录的账户"
          onChange={(active) => toggleStatus.mutate({ u, active })}
        />
      ),
    },
    {
      key: 'quota',
      header: '额度 / 已用',
      align: 'right',
      cell: (u) => (
        <div className="tabular-nums">
          <div>{u.quota_micros === 0 ? '不限' : formatUsd(u.quota_micros, 2)}</div>
          <div className="text-xs text-muted-foreground">{formatUsd(u.used_micros, 4)}</div>
        </div>
      ),
    },
    {
      key: 'keys',
      header: '密钥',
      align: 'right',
      cell: (u) => <span className="tabular-nums">{u.key_count ?? 0}</span>,
    },
    {
      key: 'today',
      header: '今日请求 / 成本',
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
      header: '最后活跃',
      cell: (u) => <span className="text-xs text-muted-foreground">{formatRelative(u.last_seen)}</span>,
    },
    {
      key: 'created',
      header: '创建时间',
      cell: (u) => <span className="text-xs text-muted-foreground">{formatTime(u.created_at)}</span>,
    },
  ]

  return (
    <div>
      <PageHeader
        title="用户"
        description="租户账户、额度与密钥归属"
        actions={
          <Button size="sm" onClick={() => setCreating(true)}>
            <Plus className="mr-1 h-3.5 w-3.5" />
            新建用户
          </Button>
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
            onChange={(e) => setQ(e.target.value)}
            onKeyDown={(e) => {
              // Ignore Enter that confirms an IME candidate (e.g. pinyin input).
              if (e.key === 'Enter' && !e.nativeEvent.isComposing) applySearch(q)
              if (e.key === 'Escape') { setQ(''); applySearch('') }
            }}
            placeholder="搜索邮箱，回车确认"
            className="pl-8 [&::-webkit-search-cancel-button]:hidden"
          />
        </div>
        <Button variant="outline" size="sm" onClick={() => applySearch(q)}>
          搜索
        </Button>
        {applied && (
          <Button variant="ghost" size="sm" onClick={() => { setQ(''); applySearch('') }}>
            清除
          </Button>
        )}
        <Select value={role || 'all'} onValueChange={(v) => { setRole(v === 'all' ? '' : v); setPage(1) }}>
          <SelectTrigger className="w-36"><SelectValue placeholder="全部角色" /></SelectTrigger>
          <SelectContent>
            <SelectItem value="all">全部角色</SelectItem>
            <SelectItem value="admin">管理员</SelectItem>
            <SelectItem value="user">用户</SelectItem>
          </SelectContent>
        </Select>
      </div>

      <DataTable
        columns={columns}
        rows={users.data?.items ?? []}
        loading={users.isLoading}
        empty="还没有用户"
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
      toast.success('用户已创建')
      onCreated()
    },
    onError: (e) => toast.error(e instanceof ApiError ? e.message : '创建失败'),
  })

  return (
    <Dialog
      open
      onClose={onClose}
      title="新建用户"
      footer={
        <>
          <Button variant="outline" onClick={onClose}>取消</Button>
          <Button
            onClick={() => create.mutate()}
            disabled={!email.trim() || !password || create.isPending}
          >
            创建
          </Button>
        </>
      }
    >
      <div className="space-y-3">
        <div className="space-y-1.5">
          <Label>邮箱</Label>
          <Input
            name="create-user-email"
            autoComplete="off"
            value={email}
            onChange={(e) => setEmail(e.target.value)}
            placeholder="dev@example.com"
          />
        </div>
        <div className="space-y-1.5">
          <Label>密码</Label>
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
            <Label>额度（USD）</Label>
            <Input type="number" value={quota} onChange={(e) => setQuota(Number(e.target.value))} />
          </div>
          <div className="space-y-1.5">
            <Label>RPM</Label>
            <Input type="number" value={rpm} onChange={(e) => setRPM(Number(e.target.value))} />
          </div>
        </div>
      </div>
    </Dialog>
  )
}
