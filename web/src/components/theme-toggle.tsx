import * as React from 'react'
import { useTranslation } from 'react-i18next'
import { Monitor, Moon, Sun } from 'lucide-react'
import { useTheme } from '@/hooks/theme'
import { cn } from '@/lib/utils'
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'

const options = [
  { v: 'light', icon: Sun, key: 'light' },
  { v: 'dark', icon: Moon, key: 'dark' },
  { v: 'system', icon: Monitor, key: 'system' },
] as const

export function ThemeToggle() {
  const { theme, setTheme } = useTheme()
  const { t } = useTranslation('common')
  return (
    <div className="flex items-center rounded-md border border-border p-0.5">
      {options.map(({ v, icon: Icon, key }) => {
        const label = t(`theme.${key}`)
        return (
          <Tooltip key={v}>
            <TooltipTrigger asChild>
              <button
                type="button"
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
        )
      })}
    </div>
  )
}
