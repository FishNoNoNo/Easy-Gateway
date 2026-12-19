import * as React from 'react'
import { Link, Outlet, useLocation } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { BookOpen, Home, LogOut, Menu } from 'lucide-react'
import { Sidebar } from './sidebar'
import { ThemeToggle } from '../theme-toggle'
import { LanguageSwitch } from '../language-switch'
import { Button } from '../ui/button'
import { Tooltip, TooltipContent, TooltipTrigger } from '../ui/tooltip'
import { useAuth } from '@/hooks/auth'
import { DOCS_URL } from '@/lib/links'
import { cn } from '@/lib/utils'

// titles maps a path prefix to its nav translation key; the longest match wins
// so /users/:id can fall back to the list's heading plus a detail suffix.
const titles: { path: string; key: string }[] = [
  { path: '/overview', key: 'overview' },
  { path: '/playground', key: 'playground' },
  { path: '/providers', key: 'providers' },
  { path: '/models', key: 'models' },
  { path: '/profile', key: 'profile' },
  { path: '/keys', key: 'keys' },
  { path: '/users', key: 'users' },
  { path: '/requests', key: 'requests' },
  { path: '/audit', key: 'audit' },
  { path: '/settings', key: 'settings' },
]

export function AppShell() {
  const [mobileOpen, setMobileOpen] = React.useState(false)
  const location = useLocation()
  const { logout } = useAuth()
  const { t } = useTranslation(['nav', 'common'])

  // Close the mobile sidebar on navigation.
  React.useEffect(() => setMobileOpen(false), [location.pathname])

  const match = titles.find((e) => location.pathname.startsWith(e.path))
  const title = location.pathname.startsWith('/users/') && location.pathname !== '/users'
    ? t('userDetail')
    : match ? t(`${match.key}`) : ''

  return (
    <div className="flex h-screen bg-background">
      <div className="hidden md:block">
        <Sidebar />
      </div>

      {mobileOpen && (
        <div className="fixed inset-0 z-40 md:hidden">
          <div className="absolute inset-0 bg-black/40" onClick={() => setMobileOpen(false)} />
          <div className="absolute inset-y-0 left-0">
            <Sidebar onNavigate={() => setMobileOpen(false)} />
          </div>
        </div>
      )}

      <div className="flex min-w-0 flex-1 flex-col">
        <header className="flex h-14 shrink-0 items-center gap-3 border-b border-border bg-card px-4">
          <Button
            variant="ghost"
            size="icon"
            className="md:hidden"
            onClick={() => setMobileOpen(true)}
            aria-label={t('menu')}
          >
            <Menu className="h-4 w-4" />
          </Button>
          <Link to="/overview" className="flex items-center gap-2 text-sm font-medium md:hidden">
            <img src="/favicon.svg" alt="" className="h-5 w-5" />
            {t('common:app.name')}
          </Link>
          <span className={cn('hidden text-sm font-medium md:block')}>{title}</span>
          <div className="ml-auto flex items-center gap-2">
            <Tooltip>
              <TooltipTrigger asChild>
                <Button variant="ghost" size="icon-sm" asChild>
                  <Link to="/" aria-label={t('common:app.name')}>
                    <Home className="h-4 w-4" />
                  </Link>
                </Button>
              </TooltipTrigger>
              <TooltipContent side="bottom">{t('common:app.name')}</TooltipContent>
            </Tooltip>
            <Tooltip>
              <TooltipTrigger asChild>
                <Button variant="ghost" size="icon-sm" asChild>
                  <a href={DOCS_URL} target="_blank" rel="noreferrer" aria-label={t('docs')}>
                    <BookOpen className="h-4 w-4" />
                  </a>
                </Button>
              </TooltipTrigger>
              <TooltipContent side="bottom">{t('docs')}</TooltipContent>
            </Tooltip>
            <LanguageSwitch />
            <ThemeToggle />
            <Button variant="ghost" size="sm" onClick={logout}>
              <LogOut className="mr-1 h-3.5 w-3.5" />
              {t('common:action.signOut')}
            </Button>
          </div>
        </header>
        <main className="min-h-0 flex-1 overflow-y-auto">
          <div className="mx-auto w-full max-w-7xl p-4 sm:p-6">
            <Outlet />
          </div>
        </main>
      </div>
    </div>
  )
}
