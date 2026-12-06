import * as React from 'react'
import { api } from '@/lib/endpoints'
import { scheduleRefresh, stopRefresh, refreshOnce, setSessionLostHandler } from '@/lib/api'

interface AuthState {
  userID: string
  role: string
  ready: boolean
}

const AuthContext = React.createContext<{
  auth: AuthState
  login: (email: string, password: string) => Promise<void>
  logout: () => Promise<void>
} | null>(null)

// Only the display identity is cached locally; the credentials are HttpOnly
// cookies. On boot one refresh confirms the session.
const STORAGE_KEY = 'eg_session'

function loadSession(): AuthState {
  try {
    const raw = sessionStorage.getItem(STORAGE_KEY)
    if (raw) {
      const v = JSON.parse(raw) as { user_id: string; role: string }
      return { userID: v.user_id, role: v.role, ready: false }
    }
  } catch {
    /* ignore malformed storage */
  }
  return { userID: '', role: '', ready: true }
}

export function AuthProvider({ children }: { children: React.ReactNode }) {
  const [auth, setAuth] = React.useState<AuthState>(() => ({ userID: '', role: '', ready: false }))

  React.useEffect(() => {
    const cached = loadSession()
    if (!cached.userID) {
      setAuth(cached)
      return
    }
    void refreshOnce().then((ok) => {
      if (ok) setAuth({ ...cached, ready: true })
      else {
        sessionStorage.removeItem(STORAGE_KEY)
        setAuth({ userID: '', role: '', ready: true })
      }
    })
  }, [])

  // A failed refresh means the session is gone; drop local state.
  React.useEffect(() => {
    setSessionLostHandler(() => {
      sessionStorage.removeItem(STORAGE_KEY)
      setAuth({ userID: '', role: '', ready: true })
    })
  }, [])

  const login = React.useCallback(async (email: string, password: string) => {
    const res = await api.login(email, password)
    scheduleRefresh(res.expires_in)
    sessionStorage.setItem(STORAGE_KEY, JSON.stringify({ user_id: res.user_id, role: res.role }))
    setAuth({ userID: res.user_id, role: res.role, ready: true })
  }, [])

  const logout = React.useCallback(async () => {
    try {
      await api.logout()
    } finally {
      stopRefresh()
      sessionStorage.removeItem(STORAGE_KEY)
      setAuth({ userID: '', role: '', ready: true })
    }
  }, [])

  return <AuthContext.Provider value={{ auth, login, logout }}>{children}</AuthContext.Provider>
}

export function useAuth() {
  const ctx = React.useContext(AuthContext)
  if (!ctx) throw new Error('useAuth must be used inside AuthProvider')
  return ctx
}

export function isSignedIn(auth: AuthState) {
  return Boolean(auth.userID)
}
