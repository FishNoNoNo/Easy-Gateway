import * as React from 'react'
import { useMutation, useQuery } from '@tanstack/react-query'
import { toast } from 'sonner'
import { PageHeader } from '@/components/page-header'
import { StatCard } from '@/components/common/stat-card'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Badge } from '@/components/ui/badge'
import { Skeleton } from '@/components/ui/skeleton'
import { api } from '@/lib/endpoints'
import { ApiError } from '@/lib/api'
import { formatTime, formatUsd } from '@/lib/format'
import type { Profile } from '@/types/api'

export function ProfilePage() {
  const profile = useQuery({ queryKey: ['profile'], queryFn: api.profile })

  if (profile.isLoading) return <Skeleton className="h-72" />
  if (profile.isError || !profile.data) {
    return <div className="rounded-lg border bg-card py-16 text-center text-sm text-muted-foreground">无法加载个人信息</div>
  }

  const p = profile.data

  return (
    <div>
      <PageHeader title="个人资料" description="你的账户信息与额度" />

      <div className="grid gap-4 sm:grid-cols-2 xl:grid-cols-4">
        <StatCard
          label="额度"
          value={p.quota_micros === 0 ? '不限' : formatUsd(p.quota_micros, 2)}
          hint={`已用 ${formatUsd(p.used_micros, 4)}`}
        />
        <StatCard label="角色" value={p.role === 'admin' ? '管理员' : '用户'} hint={<Badge variant={p.status === 'active' ? 'success' : 'danger'}>{p.status === 'active' ? '已启用' : '已禁用'}</Badge>} />
        <StatCard label="RPM" value={p.rpm_limit || '不限'} hint="每分钟请求上限" />
        <StatCard label="创建时间" value={formatTime(p.created_at).slice(0, 10)} hint={p.id} />
      </div>

      <Card className="mt-4">
        <CardHeader>
          <CardTitle>账户</CardTitle>
          <CardDescription>邮箱与角色由管理员维护</CardDescription>
        </CardHeader>
        <CardContent>
          <dl className="grid gap-3 sm:grid-cols-2">
            <div>
              <dt className="text-xs text-muted-foreground">邮箱</dt>
              <dd className="text-sm">{p.email}</dd>
            </div>
            <div>
              <dt className="text-xs text-muted-foreground">用户 ID</dt>
              <dd className="font-mono text-sm">{p.id}</dd>
            </div>
          </dl>
        </CardContent>
      </Card>

      <ChangePasswordCard />
    </div>
  )
}

function ChangePasswordCard() {
  const [current, setCurrent] = React.useState('')
  const [next, setNext] = React.useState('')
  const [confirm, setConfirm] = React.useState('')

  const save = useMutation({
    mutationFn: () => api.changePassword({ current_password: current, new_password: next }),
    onSuccess: () => {
      toast.success('密码已修改，请重新登录')
      setCurrent('')
      setNext('')
      setConfirm('')
    },
    onError: (e) => toast.error(e instanceof ApiError ? e.message : '修改失败'),
  })

  const mismatch = confirm !== '' && next !== confirm
  const tooShort = next !== '' && next.length < 8
  const canSubmit = !!current && !!next && next === confirm && !tooShort

  return (
    <Card className="mt-4">
      <CardHeader>
        <CardTitle>修改密码</CardTitle>
        <CardDescription>需要验证当前密码</CardDescription>
      </CardHeader>
      <CardContent>
        <div className="grid max-w-lg gap-3">
          <div className="space-y-1.5">
            <Label htmlFor="cur">当前密码</Label>
            <Input id="cur" type="password" value={current} onChange={(e) => setCurrent(e.target.value)} />
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="new">新密码（至少 8 位）</Label>
            <Input id="new" type="password" value={next} onChange={(e) => setNext(e.target.value)} />
            {tooShort && <p className="text-xs text-red-600">至少 8 位</p>}
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="cfm">确认新密码</Label>
            <Input id="cfm" type="password" value={confirm} onChange={(e) => setConfirm(e.target.value)} />
            {mismatch && <p className="text-xs text-red-600">两次输入不一致</p>}
          </div>
          <Button onClick={() => save.mutate()} disabled={!canSubmit || save.isPending}>
            修改密码
          </Button>
        </div>
      </CardContent>
    </Card>
  )
}
