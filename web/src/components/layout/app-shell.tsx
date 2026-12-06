import * as React from 'react'
import { Link, Outlet, useLocation } from 'react-router-dom'
import { Menu, LogOut } from 'lucide-react'
import { Sidebar } from './sidebar'
import { ThemeToggle } from '../theme-toggle'
import { Button } from '../ui/button'
import { useAuth } from '@/hooks/auth'
import { cn } from '@/lib/utils'

const titles: Record<string, string> = {
  '/overview': '概览',
  '/playground': '游乐场',
  '/providers': '供应商',
  '/models': '模型',
  '/profile': '个人资料',
  '/keys': 'API 密钥',
  '/users': '用户',
  '/requests': '调用记录',
  '/audit': '审计日志',
  '/settings': '设置',
}

export function AppShell() {
  const [mobileOpen, setMobileOpen] = React.useState(false)
  const location = useLocation()
  const { logout } = useAuth()

  // Close the mobile sidebar on navigation.
  React.useEffect(() => setMobileOpen(false), [location.pathname])

  const title =
    titles[location.pathname] ??
    (location.pathname.startsWith('/users/') ? '用户详情' : '')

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
            aria-label="打开菜单"
          >
            <Menu className="h-4 w-4" />
          </Button>
          <Link to="/overview" className="flex items-center gap-2 text-sm font-medium md:hidden">
            <img src="/favicon.svg" alt="" className="h-5 w-5" />
            easy gateway
          </Link>
          <span className={cn('hidden text-sm font-medium md:block')}>{title}</span>
          <div className="ml-auto flex items-center gap-2">
            <ThemeToggle />
            <Button variant="ghost" size="sm" onClick={logout}>
              <LogOut className="mr-1 h-3.5 w-3.5" />
              退出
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
