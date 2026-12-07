import * as React from 'react'
import { toast } from 'sonner'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Checkbox } from '@/components/ui/checkbox'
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
      toast.error(err instanceof ApiError ? err.message : '登录失败')
    } finally {
      setLoading(false)
    }
  }

  return (
    <div className="grid min-h-screen place-items-center bg-background p-6">
      <Card className="w-full max-w-sm">
        <CardHeader>
          <img src="/favicon.svg" alt="" className="mb-2 h-9 w-9" />
          <CardTitle className="text-base">easy gateway</CardTitle>
          <CardDescription>登录管理后台</CardDescription>
        </CardHeader>
        <CardContent>
          <form onSubmit={submit} className="space-y-4">
            <div className="space-y-1.5">
              <Label htmlFor="email">邮箱</Label>
              <Input
                id="email"
                value={email}
                onChange={(e) => setEmail(e.target.value)}
                autoComplete="username"
                placeholder="请输入邮箱"
                autoFocus
              />
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="password">密码</Label>
              <Input
                id="password"
                type="password"
                value={password}
                onChange={(e) => setPassword(e.target.value)}
                autoComplete="current-password"
                placeholder="请输入密码"
              />
            </div>
            <div className="flex items-center gap-2">
              <Checkbox
                id="remember"
                checked={remember}
                onCheckedChange={(v) => setRemember(v === true)}
              />
              <Label htmlFor="remember" className="cursor-pointer text-sm font-normal text-muted-foreground">
                记住账号密码
              </Label>
            </div>
            <Button type="submit" className="w-full" disabled={loading}>
              {loading ? '登录中…' : '登录'}
            </Button>
          </form>
          <p className="mt-4 text-xs text-muted-foreground">
            首次启动的管理员密码打印在服务端 stderr；忘记可用 <code>egw --reset-admin</code> 重置。
            勾选「记住账号密码」后，凭据仅保存在本机浏览器。
          </p>
        </CardContent>
      </Card>
    </div>
  )
}
