import { Badge } from '@/components/ui/badge'

const map: Record<string, { label: string; variant: 'success' | 'warning' | 'danger' | 'muted' }> = {
  active: { label: '已启用', variant: 'success' },
  enabled: { label: '已启用', variant: 'success' },
  success: { label: '成功', variant: 'success' },
  closed: { label: '正常', variant: 'success' },
  queued: { label: '排队中', variant: 'warning' },
  in_progress: { label: '进行中', variant: 'warning' },
  pending: { label: '处理中', variant: 'warning' },
  cooling: { label: '冷却中', variant: 'warning' },
  'half-open': { label: '半开', variant: 'warning' },
  open: { label: '熔断', variant: 'danger' },
  error: { label: '失败', variant: 'danger' },
  failed: { label: '失败', variant: 'danger' },
  disabled: { label: '已禁用', variant: 'danger' },
  canceled: { label: '已取消', variant: 'muted' },
  expired: { label: '已过期', variant: 'muted' },
  completed: { label: '已完成', variant: 'success' },
}

export function StatusBadge({ status }: { status: string }) {
  const m = map[status] ?? { label: status || '—', variant: 'muted' as const }
  return <Badge variant={m.variant}>{m.label}</Badge>
}
