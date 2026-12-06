import { NavLink } from 'react-router-dom'
import {
  Activity, Boxes, FlaskConical, KeyRound, ListOrdered, Route as RouteIcon,
  Settings, ShieldCheck, UserCircle, Users,
} from 'lucide-react'
import { cn } from '@/lib/utils'
import { useAuth } from '@/hooks/auth'

// Admin-only entries are grouped at the bottom.
type Item = {
  to: string
  label: string
  icon: typeof Activity
  adminOnly?: boolean
}

const groups: { label?: string; items: Item[] }[] = [
  {
    items: [
      { to: '/overview', label: '概览', icon: Activity },
      { to: '/playground', label: '游乐场', icon: FlaskConical },
      { to: '/requests', label: '调用记录', icon: ListOrdered },
    ],
  },
  {
    label: '我的',
    items: [
      { to: '/profile', label: '个人资料', icon: UserCircle },
      { to: '/keys', label: 'API 密钥', icon: KeyRound },
    ],
  },
  {
    label: '管理',
    items: [
      { to: '/providers', label: '供应商', icon: Boxes, adminOnly: true },
      { to: '/models', label: '模型', icon: RouteIcon, adminOnly: true },
      { to: '/users', label: '用户', icon: Users, adminOnly: true },
    ],
  },
  {
    label: '系统',
    items: [
      { to: '/audit', label: '审计日志', icon: ShieldCheck, adminOnly: true },
      { to: '/settings', label: '设置', icon: Settings, adminOnly: true },
    ],
  },
]

export function Sidebar({ onNavigate }: { onNavigate?: () => void }) {
  const { auth } = useAuth()
  const isAdmin = auth.role === 'admin'

  return (
    <aside className="flex h-full w-56 flex-col border-r bg-card">
      <div className="flex h-14 items-center gap-2.5 px-4">
        <img src="/favicon.svg" alt="" className="h-7 w-7" />
        <span className="text-sm font-semibold tracking-tight">easy gateway</span>
      </div>
      <nav className="flex-1 overflow-y-auto px-2 pb-4">
        {groups.map((g, i) => {
          // Hide a whole group when every entry in it is admin-only and the
          // viewer is not an admin.
          const items = g.items.filter((it) => !it.adminOnly || isAdmin)
          if (items.length === 0) return null
          return (
            <div key={i} className="mb-4">
              {g.label && (
                <div className="px-2 pb-1 text-[10px] font-medium uppercase tracking-wider text-muted-foreground">
                  {g.label}
                </div>
              )}
              {items.map(({ to, label, icon: Icon }) => (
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
                  {label}
                </NavLink>
              ))}
            </div>
          )
        })}
      </nav>
      <div className="border-t px-4 py-3 text-xs text-muted-foreground">
        {isAdmin ? '管理员' : '普通用户'}
      </div>
    </aside>
  )
}
