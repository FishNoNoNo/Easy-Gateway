import { NavLink } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import {
  Activity, Boxes, FlaskConical, KeyRound, ListOrdered, Route as RouteIcon,
  Settings, ShieldCheck, UserCircle, Users,
} from 'lucide-react'
import { cn } from '@/lib/utils'
import { useAuth } from '@/hooks/auth'

// Admin-only entries are grouped at the bottom.
type Item = {
  to: string
  /** Key in the nav namespace. */
  key: string
  icon: typeof Activity
  adminOnly?: boolean
}

const groups: { labelKey?: string; items: Item[] }[] = [
  {
    items: [
      { to: '/overview', key: 'overview', icon: Activity },
      { to: '/playground', key: 'playground', icon: FlaskConical },
      { to: '/requests', key: 'requests', icon: ListOrdered },
    ],
  },
  {
    labelKey: 'mine',
    items: [
      { to: '/profile', key: 'profile', icon: UserCircle },
      { to: '/keys', key: 'keys', icon: KeyRound },
    ],
  },
  {
    labelKey: 'admin',
    items: [
      { to: '/providers', key: 'providers', icon: Boxes, adminOnly: true },
      { to: '/models', key: 'models', icon: RouteIcon, adminOnly: true },
      { to: '/users', key: 'users', icon: Users, adminOnly: true },
    ],
  },
  {
    labelKey: 'system',
    items: [
      { to: '/audit', key: 'audit', icon: ShieldCheck, adminOnly: true },
      { to: '/settings', key: 'settings', icon: Settings, adminOnly: true },
    ],
  },
]

export function Sidebar({ onNavigate }: { onNavigate?: () => void }) {
  const { auth } = useAuth()
  const { t } = useTranslation(['nav', 'common'])
  const isAdmin = auth.role === 'admin'

  return (
    <aside className="flex h-full w-56 flex-col border-r bg-card">
      <NavLink to="/" onClick={onNavigate} className="flex h-14 items-center gap-2.5 px-4">
        <img src="/favicon.svg" alt="" className="h-7 w-7" />
        <span className="text-sm font-semibold tracking-tight">{t('common:app.name')}</span>
      </NavLink>
      <nav className="flex-1 overflow-y-auto px-2 pb-4">
        {groups.map((g, i) => {
          // Hide a whole group when every entry in it is admin-only and the
          // viewer is not an admin.
          const items = g.items.filter((it) => !it.adminOnly || isAdmin)
          if (items.length === 0) return null
          return (
            <div key={i} className="mb-4">
              {g.labelKey && (
                <div className="px-2 pb-1 text-[10px] font-medium uppercase tracking-wider text-muted-foreground">
                  {t(`${g.labelKey}`)}
                </div>
              )}
              {items.map(({ to, key, icon: Icon }) => (
                <NavLink
                  key={to}
                  to={to}
                  onClick={onNavigate}
                  className={({ isActive }) =>
                    cn(
                      'mb-0.5 flex items-center gap-2.5 rounded-md px-2.5 py-2 text-sm transition-colors',
                      isActive
                        ? 'bg-accent font-medium text-accent-foreground'
                        : 'text-muted-foreground hover:bg-muted hover:text-foreground',
                    )
                  }
                >
                  <Icon className="h-4 w-4 shrink-0" />
                  {t(`${key}`)}
                </NavLink>
              ))}
            </div>
          )
        })}
      </nav>
      <div className="border-t px-4 py-3 text-xs text-muted-foreground">
        {isAdmin ? t('common:role.admin') : t('common:role.user')}
      </div>
    </aside>
  )
}
