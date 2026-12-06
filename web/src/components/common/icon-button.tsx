import * as React from 'react'
import { Button } from '@/components/ui/button'
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'

// IconButton is an icon-only action whose meaning is only in a shadcn tooltip,
// so the accessible name never depends on the native title attribute.
export function IconButton({
  label, children, side = 'top', ...props
}: React.ComponentProps<typeof Button> & {
  label: string
  side?: React.ComponentProps<typeof TooltipContent>['side']
}) {
  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <Button aria-label={label} {...props}>
          {children}
        </Button>
      </TooltipTrigger>
      <TooltipContent side={side}>{label}</TooltipContent>
    </Tooltip>
  )
}
