import * as React from 'react'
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
  const label = checked ? `停用${subject}` : `启用${subject}`
  const hint = disabled ? (disabledReason ?? `${subject}不可用`) : pending ? '正在保存…' : label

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
