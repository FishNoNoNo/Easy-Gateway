import * as React from 'react'
import { useTranslation } from 'react-i18next'
import { Switch } from '@/components/ui/switch'
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'

// StatusSwitch is the in-row enable/disable control. The tooltip states what
// the click will do, so the consequence is visible before it happens.
export function StatusSwitch({
  checked, onChange, disabled, disabledReason, pending, subject,
}: {
  checked: boolean
  onChange: (next: boolean) => void
  disabled?: boolean
  /** Why the switch is locked; shown instead of the action label. */
  disabledReason?: string
  pending?: boolean
  /** What is being toggled, e.g. "用户" or "密钥". */
  subject: string
}) {
  const { t } = useTranslation('common')
  // subject arrives already translated by the caller; it is interpolated, not
  // looked up, so a caller without a locale key still shows something useful.
  const action = checked ? t('action.disable') : t('action.enable')
  const hint = disabled ? (disabledReason ?? subject) : pending ? t('state.loading') : `${action} ${subject}`

  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <span className="inline-flex">
          <Switch
            checked={checked}
            disabled={disabled || pending}
            onCheckedChange={onChange}
            size="sm"
            aria-label={hint}
          />
        </span>
      </TooltipTrigger>
      <TooltipContent side="top">{hint}</TooltipContent>
    </Tooltip>
  )
}
