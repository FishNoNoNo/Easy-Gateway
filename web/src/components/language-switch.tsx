import { useTranslation } from 'react-i18next'
import { Languages } from 'lucide-react'
import { changeLanguage, SUPPORTED_LANGS, type Lang } from '@/lib/i18n'
import {
  DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { cn } from '@/lib/utils'

const labels: Record<Lang, string> = {
  zh: '简体中文',
  en: 'English',
}

// LanguageSwitch is a compact dropdown in the top bar. It reads its own labels
// from the locale files so the control's own text also translates.
export function LanguageSwitch() {
  const { i18n, t } = useTranslation('common')
  const current = (i18n.resolvedLanguage?.startsWith('en') ? 'en' : 'zh') as Lang

  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <button
          aria-label={t('language.label')}
          className="inline-flex h-8 items-center gap-1.5 rounded-md border px-2 text-xs text-muted-foreground transition-colors hover:bg-accent hover:text-foreground"
        >
          <Languages className="h-3.5 w-3.5" />
          <span className="hidden sm:inline">{labels[current]}</span>
        </button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="min-w-32">
        {SUPPORTED_LANGS.map((lng) => (
          <DropdownMenuItem
            key={lng}
            onSelect={() => void changeLanguage(lng)}
            className={cn('cursor-pointer', lng === current && 'font-medium')}
          >
            {labels[lng]}
          </DropdownMenuItem>
        ))}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
