import * as React from 'react'
import { useMutation, useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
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

export function ProfilePage() {
  const { t } = useTranslation(['profile', 'common'])
  const profile = useQuery({ queryKey: ['profile'], queryFn: api.profile })

  if (profile.isLoading) return <Skeleton className="h-72" />
  if (profile.isError || !profile.data) {
    return <div className="rounded-lg border bg-card py-16 text-center text-sm text-muted-foreground">{t('loadFailed')}</div>
  }

  const p = profile.data

  return (
    <div>
      <PageHeader title={t('title')} description={t('description')} />

      <div className="grid gap-4 sm:grid-cols-2 xl:grid-cols-4">
        <StatCard
          label={t('quota')}
          value={p.quota_micros === 0 ? t('unlimited') : formatUsd(p.quota_micros, 2)}
          hint={t('used', { amount: formatUsd(p.used_micros, 4) })}
        />
        <StatCard
          label={t('role')}
          value={t(`common:role.${p.role}`, { defaultValue: p.role })}
          hint={<Badge variant={p.status === 'active' ? 'success' : 'danger'}>{t(`common:status.${p.status}`, { defaultValue: p.status })}</Badge>}
        />
        <StatCard label={t('rpm')} value={p.rpm_limit || t('unlimited')} hint={t('rpmHint')} />
        <StatCard label={t('created')} value={formatTime(p.created_at).slice(0, 10)} hint={p.id} />
      </div>

      <Card className="mt-4">
        <CardHeader>
          <CardTitle>{t('account')}</CardTitle>
          <CardDescription>{t('accountDesc')}</CardDescription>
        </CardHeader>
        <CardContent>
          <dl className="grid gap-3 sm:grid-cols-2">
            <div>
              <dt className="text-xs text-muted-foreground">{t('email')}</dt>
              <dd className="text-sm">{p.email}</dd>
            </div>
            <div>
              <dt className="text-xs text-muted-foreground">{t('userID')}</dt>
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
  const { t } = useTranslation(['profile', 'common'])
  const [current, setCurrent] = React.useState('')
  const [next, setNext] = React.useState('')
  const [confirm, setConfirm] = React.useState('')

  const save = useMutation({
    mutationFn: () => api.changePassword({ current_password: current, new_password: next }),
    onSuccess: () => {
      toast.success(t('passwordChanged'))
      setCurrent('')
      setNext('')
      setConfirm('')
    },
    onError: (e) => toast.error(e instanceof ApiError ? e.message : t('passwordFailed')),
  })

  const mismatch = confirm !== '' && next !== confirm
  const tooShort = next !== '' && next.length < 8
  const canSubmit = !!current && !!next && next === confirm && !tooShort

  return (
    <Card className="mt-4">
      <CardHeader>
        <CardTitle>{t('changePassword')}</CardTitle>
        <CardDescription>{t('changePasswordDesc')}</CardDescription>
      </CardHeader>
      <CardContent>
        <div className="grid max-w-lg gap-3">
          <div className="space-y-1.5">
            <Label htmlFor="cur">{t('currentPassword')}</Label>
            <Input id="cur" type="password" value={current} onChange={(e) => setCurrent(e.target.value)} />
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="new">{t('newPassword')}</Label>
            <Input id="new" type="password" value={next} onChange={(e) => setNext(e.target.value)} />
            {tooShort && <p className="text-xs text-red-600">{t('tooShort')}</p>}
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="cfm">{t('confirmPassword')}</Label>
            <Input id="cfm" type="password" value={confirm} onChange={(e) => setConfirm(e.target.value)} />
            {mismatch && <p className="text-xs text-red-600">{t('mismatch')}</p>}
          </div>
          <Button onClick={() => save.mutate()} disabled={!canSubmit || save.isPending}>
            {t('submitPassword')}
          </Button>
        </div>
      </CardContent>
    </Card>
  )
}
