import * as React from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { toast } from 'sonner'
import { Copy, Plus, Trash2 } from 'lucide-react'
import { Badge } from '@/components/ui/badge'
import { PageHeader } from '@/components/page-header'
import { DataTable, type Column } from '@/components/data-table/data-table'
import { IconButton } from '@/components/common/icon-button'
import { StatusSwitch } from '@/components/common/status-switch'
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
  const isAdmin = auth.role === 'admin'
  const [page, setPage] = React.useState(1)
  const [pageSize, setPageSize] = React.useState(20)
  // "我的" section: own keys first, even for an administrator. An admin can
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
      toast.success('已吊销')
      qc.invalidateQueries({ queryKey: ['api-keys'] })
    },
    onError: (e) => toast.error(e instanceof ApiError ? e.message : '吊销失败'),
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
      toast.error(e instanceof ApiError ? e.message : '更新失败')
    },
    onSettled: () => {
      qc.invalidateQueries({ queryKey: ['api-keys'] })
      qc.invalidateQueries({ queryKey: ['user'] })
    },
  })

  const columns: Column<ApiKey>[] = [
    {
      key: 'name',
      header: '名称',
      cell: (k) => (
        <div>
          <div className="flex items-center gap-1.5">
            <span className="font-medium">{k.name || '(未命名)'}</span>
            {k.purpose === 'playground' && (
              <Badge variant="outline" className="text-[10px]">测试密钥</Badge>
            )}
          </div>
          <div className="text-xs text-muted-foreground">{k.user_email || k.user_id}</div>
        </div>
      ),
    },
    {
      key: 'prefix',
      header: '密钥',
      cell: (k) => (
        <div className="flex items-center gap-2">
          <code className="rounded bg-muted px-1.5 py-0.5 font-mono text-xs">{k.prefix}…</code>
          <IconButton
            variant="ghost"
            size="icon-sm"
            label="复制前缀"
            onClick={() => copy(k.prefix + '…')}
          >
            <Copy className="h-3 w-3" />
          </IconButton>
        </div>
      ),
    },
    {
      key: 'status',
      header: '启用',
      cell: (k) => (
        <StatusSwitch
          subject="密钥"
          checked={k.status === 'active'}
          pending={toggleStatus.isPending && toggleStatus.variables?.k.id === k.id}
          onChange={(active) => toggleStatus.mutate({ k, active })}
        />
      ),
    },
    {
      key: 'quota',
      header: '额度 / 已用',
      align: 'right',
      cell: (k) => (
        <div className="tabular-nums">
          <div>{k.quota_micros === 0 ? '不限' : formatUsd(k.quota_micros, 2)}</div>
          <div className="text-xs text-muted-foreground">{formatUsd(k.used_micros, 4)}</div>
        </div>
      ),
    },
    {
      key: 'rpm',
      header: 'RPM',
      align: 'right',
      cell: (k) => <span className="tabular-nums">{k.rpm_limit || '不限'}</span>,
    },
    { key: 'created', header: '创建时间', cell: (k) => <span className="text-xs">{formatTime(k.created_at)}</span> },
    {
      key: 'actions',
      header: '',
      align: 'right',
      cell: (k) => (
        <div className="flex justify-end gap-1">
          <Button variant="ghost" size="sm" onClick={() => setEditing(k)}>编辑</Button>
          <Button
            variant="ghost"
            size="sm"
            onClick={() => {
              if (confirm(`吊销密钥「${k.name || k.id}」？此操作不可恢复。`)) del.mutate(k.id)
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
        title="API 密钥"
        description="客户端调用网关 /v1 接口时使用的凭证"
        actions={
          <Button size="sm" onClick={() => setCreating(true)}>
            <Plus className="mr-1 h-3.5 w-3.5" />
            签发密钥
          </Button>
        }
      />

      {isAdmin && (
        <div className="mb-4 flex flex-wrap items-center gap-2">
          <Select value={userFilter || 'all'} onValueChange={(v) => { setUserFilter(v === 'all' ? '' : v); setPage(1) }}>
            <SelectTrigger className="w-52"><SelectValue placeholder="全部用户" /></SelectTrigger>
            <SelectContent>
              <SelectItem value="all">全部用户</SelectItem>
              {(users.data?.items ?? []).map((u: User) => (
                <SelectItem key={u.id} value={u.id}>
                  {u.email}
                  {u.id === auth.userID && <span className="text-xs text-muted-foreground">（我）</span>}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
          <span className="text-xs text-muted-foreground">
            默认显示你自己的密钥
          </span>
        </div>
      )}

      <DataTable
        columns={columns}
        rows={keys.data?.items ?? []}
        loading={keys.isLoading}
        empty="还没有 API 密钥。点击「签发密钥」为某个用户创建一个。"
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
          title="密钥已创建"
          description="完整密钥只显示这一次，请立即保存。"
        >
          <div className="rounded-md border bg-muted p-3">
            <code className="break-all font-mono text-sm">{issued.key}</code>
          </div>
          <Button className="mt-3 w-full" onClick={() => copy(issued.key)}>
            <Copy className="mr-1 h-3.5 w-3.5" />
            复制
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
    onError: (e) => toast.error(e instanceof ApiError ? e.message : '创建失败'),
  })

  return (
    <Dialog
      open
      onClose={onClose}
      title="签发 API 密钥"
      footer={
        <>
          <Button variant="outline" onClick={onClose}>取消</Button>
          <Button onClick={() => create.mutate()} disabled={!userID || create.isPending}>
            签发
          </Button>
        </>
      }
    >
      <div className="space-y-3">
        <div className="space-y-1.5">
          <Label>所属用户</Label>
          {selfOnly ? (
            <p className="rounded-md border px-3 py-2 text-sm">
              {ownerLabel || userID || '当前账户'}
            </p>
          ) : (
            <Select value={userID} onValueChange={setUserID}>
              <SelectTrigger className="w-full"><SelectValue placeholder="选择用户" /></SelectTrigger>
              <SelectContent>
                {users.map((u) => (
                  <SelectItem key={u.id} value={u.id}>{u.email}</SelectItem>
                ))}
              </SelectContent>
            </Select>
          )}
        </div>
        <div className="space-y-1.5">
          <Label>名称</Label>
          <Input value={name} onChange={(e) => setName(e.target.value)} placeholder="如 prod-server" />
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
      toast.success('已保存')
      onSaved()
    },
    onError: (e) => toast.error(e instanceof ApiError ? e.message : '保存失败'),
  })

  return (
    <Dialog
      open
      onClose={onClose}
      title={`编辑密钥 · ${apiKey.prefix}…`}
      footer={
        <>
          <Button variant="outline" onClick={onClose}>取消</Button>
          <Button onClick={() => save.mutate()} disabled={save.isPending}>保存</Button>
        </>
      }
    >
      <div className="space-y-3">
        <div className="space-y-1.5">
          <Label>名称</Label>
          <Input value={name} onChange={(e) => setName(e.target.value)} />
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
        <p className="text-xs text-muted-foreground">
          已用额度与哈希不可修改；如需更换密钥内容请吊销后重新签发。
        </p>
      </div>
    </Dialog>
  )
}

async function copy(text: string) {
  try {
    await navigator.clipboard.writeText(text)
    toast.success('已复制')
  } catch {
    toast.error('复制失败')
  }
}

