import { Navigate, Route, Routes, useLocation } from 'react-router-dom'
import { AppShell } from '@/components/layout/app-shell'
import { useAuth, isSignedIn } from '@/hooks/auth'
import { LandingPage } from '@/pages/landing'
import { LoginPage } from '@/pages/login'
import { OverviewPage } from '@/pages/overview'
import { PlaygroundPage } from '@/pages/playground'
import { ProvidersPage } from '@/pages/providers'
import { ModelsPage } from '@/pages/models'
import { ApiKeysPage } from '@/pages/api-keys'
import { UsersPage } from '@/pages/users'
import { UserDetailPage } from '@/pages/user-detail'
import { RequestsPage } from '@/pages/requests'
import { AuditPage } from '@/pages/audit'
import { SettingsPage } from '@/pages/settings'
import { ProfilePage } from '@/pages/profile'

// Admin-only routes; non-admins are redirected.
const ADMIN_PATHS = ['/providers', '/models', '/users', '/audit', '/settings']

export function App() {
  const { auth } = useAuth()
  const location = useLocation()
  const isAdmin = auth.role === 'admin'
  const blocked = !isAdmin && ADMIN_PATHS.some((p) => location.pathname.startsWith(p))

  // The root path is a public landing page whether or not a session exists; it
  // links into the console. It renders even before the session check settles,
  // since it needs no session.
  if (location.pathname === '/') {
    return <LandingPage />
  }

  if (!auth.ready) return null

  if (!isSignedIn(auth)) {
    return (
      <Routes>
        <Route path="*" element={<LoginPage />} />
      </Routes>
    )
  }

  if (blocked) return <Navigate to="/overview" replace />

  return (
    <Routes>
      <Route element={<AppShell />}>
        <Route index element={<Navigate to="/overview" replace />} />
        <Route path="overview" element={<OverviewPage />} />
        <Route path="playground" element={<PlaygroundPage />} />
        <Route path="providers" element={<ProvidersPage />} />
        <Route path="models" element={<ModelsPage />} />
        <Route path="keys" element={<ApiKeysPage />} />
        <Route path="users" element={<UsersPage />} />
        <Route path="users/:id" element={<UserDetailPage />} />
        <Route path="requests" element={<RequestsPage />} />
        <Route path="audit" element={<AuditPage />} />
        <Route path="profile" element={<ProfilePage />} />
        <Route path="settings" element={<SettingsPage />} />
        <Route path="*" element={<Navigate to="/overview" replace />} />
      </Route>
    </Routes>
  )
}
