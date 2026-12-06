import * as React from 'react'
import { Monitor, Moon, Sun } from 'lucide-react'
import { useTheme } from '@/hooks/theme'
import { cn } from '@/lib/utils'
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'

const options = [
  { v: 'light', icon: Sun, label: '浅色' },
  { v: 'dark', icon: Moon, label: '深色' },
  { v: 'system', icon: Monitor, label: '跟随系统' },
] as const

export function ThemeToggle() {
  const { theme, setTheme } = useTheme()
  return (
    <div className="flex items-center rounded-md border border-border p-0.5">
      {options.map(({ v, icon: Icon, label }) => (
        <Tooltip key={v}>
          <TooltipTrigger asChild>
            <button
              aria-label={label}
              onClick={() => setTheme(v)}
              className={cn(
                'rounded p-1.5 transition-colors',
                theme === v
                  ? 'bg-accent text-accent-foreground'
                  : 'text-muted-foreground hover:bg-muted',
              )}
            >
              <Icon className="h-3.5 w-3.5" />
            </button>
          </TooltipTrigger>
          <TooltipContent side="bottom">{label}</TooltipContent>
        </Tooltip>
      ))}
    </div>
  )
}
