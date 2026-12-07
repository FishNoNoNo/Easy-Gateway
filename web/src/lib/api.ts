// Thin fetch layer for the admin API.
//
// Both tokens are HttpOnly cookies. The client only knows when the access token
// expires and refreshes two ways: proactively on a timer (scheduleRefresh), and
// reactively when a request still 401s (one shared refresh, then one replay).

export class ApiError extends Error {
  code?: string
  status: number
  constructor(message: string, status: number, code?: string) {
    super(message)
    this.status = status
    this.code = code
  }
}

type Method = 'GET' | 'POST' | 'PATCH' | 'DELETE'

/**
 * errorMessage returns a readable message from either error envelope:
 * `{error: {message}}` on /v1, `{error: "text", code}` on the admin API.
 */
export function errorMessage(data: unknown, fallback: string): string {
  if (typeof data === 'string') return data || fallback
  if (data && typeof data === 'object') {
    const body = data as { error?: unknown; message?: unknown }
    if (typeof body.error === 'string' && body.error) return body.error
    if (body.error && typeof body.error === 'object') {
      const msg = (body.error as { message?: unknown }).message
      if (typeof msg === 'string' && msg) return msg
    }
    if (typeof body.message === 'string' && body.message) return body.message
  }
  return fallback
}

/** errorCode reads `code` from either envelope. */
function errorCode(data: unknown): string | undefined {
  if (!data || typeof data !== 'object') return undefined
  const body = data as { error?: unknown; code?: unknown }
  if (typeof body.code === 'string') return body.code
  if (body.error && typeof body.error === 'object') {
    const code = (body.error as { code?: unknown }).code
    if (typeof code === 'string') return code
  }
  return undefined
}

// ---- refresh coordination ----

let refreshTimer: ReturnType<typeof setTimeout> | null = null
let inflightRefresh: Promise<boolean> | null = null
let onSessionLost: (() => void) | null = null

/** AuthProvider registers a callback to run when the session cannot be renewed. */
export function setSessionLostHandler(fn: () => void) {
  onSessionLost = fn
}

/** Called after login/refresh with the access token lifetime in seconds. */
export function scheduleRefresh(expiresInSeconds: number) {
  if (refreshTimer) clearTimeout(refreshTimer)
  // Refresh at 2/3 of the lifetime, leaving slack for clock skew and latency.
  const delay = Math.max(5_000, Math.floor((expiresInSeconds * 1000 * 2) / 3))
  refreshTimer = setTimeout(() => {
    void refreshOnce()
  }, delay)
}

export function stopRefresh() {
  if (refreshTimer) clearTimeout(refreshTimer)
  refreshTimer = null
}

/**
 * refreshOnce renews the session. Concurrent callers share one request; several
 * rotations in a burst would look like token theft to the server.
 */
export async function refreshOnce(): Promise<boolean> {
  if (inflightRefresh) return inflightRefresh
  inflightRefresh = (async () => {
    try {
      const res = await fetch('/api/session/refresh', {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'X-Requested-With': 'egw' },
      })
      if (!res.ok) return false
      const data = (await res.json()) as { expires_in?: number }
      if (typeof data.expires_in === 'number') scheduleRefresh(data.expires_in)
      return true
    } catch {
      return false
    } finally {
      inflightRefresh = null
    }
  })()
  return inflightRefresh
}

async function handleUnauthorized(): Promise<boolean> {
  const ok = await refreshOnce()
  if (!ok) onSessionLost?.()
  return ok
}

// ---- requests ----

async function send(method: Method, path: string, body?: unknown): Promise<Response> {
  const headers: Record<string, string> = { 'X-Requested-With': 'egw' }
  if (body !== undefined) headers['Content-Type'] = 'application/json'
  return fetch(path, {
    method,
    headers,
    credentials: 'same-origin',
    body: body === undefined ? undefined : JSON.stringify(body),
  })
}

async function parse<T>(res: Response): Promise<T> {
  const text = await res.text()
  let data: unknown = null
  if (text) {
    try {
      data = JSON.parse(text)
    } catch {
      data = text
    }
  }
  if (!res.ok) {
    const statusText = res.status ? `${res.status} ${res.statusText}`.trim() : 'request failed'
    throw new ApiError(errorMessage(data, statusText), res.status, errorCode(data))
  }
  return data as T
}

export async function request<T>(method: Method, path: string, body?: unknown): Promise<T> {
  let res = await send(method, path, body)

  // A 401 means the access token expired: renew and replay once.
  if (res.status === 401 && !path.endsWith('/session/refresh')) {
    const renewed = await handleUnauthorized()
    if (renewed) res = await send(method, path, body)
  }
  return parse<T>(res)
}

/** Build a query string from a filter object, skipping empty values. */
export function qs(params: Record<string, string | number | undefined | null>): string {
  const p = new URLSearchParams()
  for (const [k, v] of Object.entries(params)) {
    if (v === undefined || v === null || v === '') continue
    p.set(k, String(v))
  }
  const s = p.toString()
  return s ? '?' + s : ''
}
