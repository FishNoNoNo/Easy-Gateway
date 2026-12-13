import * as React from 'react'
import { RefreshCw } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { IconButton } from '@/components/common/icon-button'
import { cn } from '@/lib/utils'

// RefreshButton is the one refresher every list uses. It is icon-only — the
// meaning lives in the tooltip — and spins while its query is in flight, so a
// slow fetch reads as "working" rather than "nothing happened".
export function RefreshButton({
  pending, onClick, label, disabled, variant = 'outline', size = 'icon-sm', side,
}: {
  /** True while the query is fetching; the icon spins and the button locks. */
  pending?: boolean
  onClick: () => void
  /** Overrides the default "Refresh" tooltip where a list needs its own wording. */
  label?: string
  disabled?: boolean
  variant?: React.ComponentProps<typeof IconButton>['variant']
  size?: React.ComponentProps<typeof IconButton>['size']
  side?: React.ComponentProps<typeof IconButton>['side']
}) {
  const { t } = useTranslation('common')
  const text = label ?? t('action.refresh')
  return (
    <IconButton
      variant={variant}
      size={size}
      side={side}
      label={text}
      onClick={onClick}
      disabled={disabled || pending}
    >
      <RefreshCw className={cn('h-3.5 w-3.5', pending && 'animate-spin')} />
    </IconButton>
  )
}
