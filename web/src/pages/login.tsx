import * as React from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Checkbox } from '@/components/ui/checkbox'
import { ThemeToggle } from '@/components/theme-toggle'
import { LanguageSwitch } from '@/components/language-switch'
import { useAuth } from '@/hooks/auth'
import { ApiError } from '@/lib/api'

// Remembered credentials, browser-local.
const REMEMBER_KEY = 'eg_remember'

interface Remembered {
  email: string
  password: string
}

function loadRemembered(): Remembered | null {
  try {
    const raw = localStorage.getItem(REMEMBER_KEY)
    if (!raw) return null
    const v = JSON.parse(raw) as Partial<Remembered>
    if (typeof v.email !== 'string' || typeof v.password !== 'string') return null
    return { email: v.email, password: v.password }
  } catch {
    return null
  }
}

export function LoginPage() {
  const { login } = useAuth()
  const { t } = useTranslation(['login', 'common'])
  const remembered = React.useMemo(() => loadRemembered(), [])
  const [email, setEmail] = React.useState(remembered?.email ?? '')
  const [password, setPassword] = React.useState(remembered?.password ?? '')
  const [remember, setRemember] = React.useState(Boolean(remembered))
  const [loading, setLoading] = React.useState(false)

  async function submit(e: React.FormEvent) {
    e.preventDefault()
    setLoading(true)
    try {
      await login(email, password)
      if (remember) {
        localStorage.setItem(REMEMBER_KEY, JSON.stringify({ email, password }))
      } else {
        localStorage.removeItem(REMEMBER_KEY)
      }
    } catch (err) {
      toast.error(err instanceof ApiError ? err.message : t('failed'))
    } finally {
      setLoading(false)
    }
  }

  return (
    <div className="relative grid min-h-screen place-items-center bg-background p-6">
      <div className="absolute right-4 top-4 flex items-center gap-2">
        <LanguageSwitch />
        <ThemeToggle />
      </div>
      <Card className="w-full max-w-sm">
        <CardHeader>
          <img src="/favicon.svg" alt="" className="mb-2 h-9 w-9" />
          <CardTitle className="text-base">{t('common:app.name')}</CardTitle>
          <CardDescription>{t('subtitle')}</CardDescription>
        </CardHeader>
        <CardContent>
          <form onSubmit={submit} className="space-y-4">
            <div className="space-y-1.5">
              <Label htmlFor="email">{t('email')}</Label>
              <Input
                id="email"
                value={email}
                onChange={(e) => setEmail(e.target.value)}
                autoComplete="username"
                placeholder={t('emailPlaceholder')}
                autoFocus
              />
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="password">{t('password')}</Label>
              <Input
                id="password"
                type="password"
                value={password}
                onChange={(e) => setPassword(e.target.value)}
                autoComplete="current-password"
                placeholder={t('passwordPlaceholder')}
              />
            </div>
            <div className="flex items-center gap-2">
              <Checkbox
                id="remember"
                checked={remember}
                onCheckedChange={(v) => setRemember(v === true)}
              />
              <Label htmlFor="remember" className="cursor-pointer text-sm font-normal text-muted-foreground">
                {t('remember')}
              </Label>
            </div>
            <Button type="submit" className="w-full" disabled={loading}>
              {loading ? t('submitting') : t('submit')}
            </Button>
          </form>
          <p className="mt-4 text-xs text-muted-foreground">{t('footnote')}</p>
        </CardContent>
      </Card>
    </div>
  )
}
