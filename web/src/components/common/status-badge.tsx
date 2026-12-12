import { useTranslation } from 'react-i18next'
import { Badge } from '@/components/ui/badge'

const variants: Record<string, 'success' | 'warning' | 'danger' | 'muted'> = {
  active: 'success',
  enabled: 'success',
  success: 'success',
  closed: 'success',
  queued: 'warning',
  in_progress: 'warning',
  pending: 'warning',
  cooling: 'warning',
  'half-open': 'warning',
  open: 'danger',
  error: 'danger',
  failed: 'danger',
  disabled: 'danger',
  canceled: 'muted',
  expired: 'muted',
  completed: 'success',
}

// StatusBadge translates the status through common:status.*, falling back to
// the raw value for states the locale files do not know.
export function StatusBadge({ status }: { status: string }) {
  const { t } = useTranslation('common')
  const variant = variants[status] ?? 'muted'
  const label = t(`status.${status}`, { defaultValue: status || '—' })
  return <Badge variant={variant}>{label}</Badge>
}
