// Typed endpoint wrappers.

import { request, qs } from './api'
import type {
  ApiKey, AuditDetail, AuditEntry, Breaker, FXRate, IssuedKey, LoginResponse,
  ModelView, Overview, Page, PlaygroundModel, Plugin, Profile, Provider, ProviderKey,
  RequestDetail, RequestRow, Settings, User, UserDetail,
} from '../types/api'

export const api = {
  // auth
  login: (email: string, password: string) =>
    request<LoginResponse>('POST', '/api/login', { email, password }),
  logout: () => request<{ ok: string }>('POST', '/api/logout'),

  // own account
  profile: () => request<Profile>('GET', '/api/profile'),
  changePassword: (p: { current_password: string; new_password: string }) =>
    request<{ ok: string }>('POST', '/api/profile/password', p),

  // overview
  overview: (range: '24h' | '7d' | '30d' = '24h') =>
    request<Overview>('GET', `/api/overview${qs({ range })}`),

  // providers
  providers: () => request<Provider[]>('GET', '/api/providers'),
  reloadProvider: (id: string) => request<{ ok: string }>('POST', `/api/providers/${id}/reload`),
  providerKeys: (providerId?: string) =>
    request<ProviderKey[]>('GET', `/api/provider-keys${qs({ provider_id: providerId })}`),
  createProviderKey: (k: Partial<ProviderKey> & { secret: string }) =>
    request<{ id: string }>('POST', '/api/provider-keys', k),
  patchProviderKey: (id: string, k: Partial<ProviderKey>) =>
    request<{ ok: string }>('PATCH', `/api/provider-keys/${id}`, k),
  resetProviderKey: (id: string) =>
    request<{ ok: string }>('POST', `/api/provider-keys/${id}/reset`),
  deleteProviderKey: (id: string) =>
    request<{ ok: string }>('DELETE', `/api/provider-keys/${id}`),

  // plugins (adapter files discovered on disk)
  plugins: () => request<Plugin[]>('GET', '/api/plugins'),
  createProvider: (p: {
    id: string
    display_name: string
    plugin_id: string
    base_url?: string
    weight?: number
    priority?: number
  }) => request<{ id: string }>('POST', '/api/providers', p),
  deleteProvider: (id: string) => request<{ ok: string }>('DELETE', `/api/providers/${id}`),

  // provider settings
  patchProvider: (id: string, p: Partial<Pick<Provider, 'weight' | 'priority' | 'base_url' | 'enabled'>>) =>
    request<{ ok: string }>('PATCH', `/api/providers/${id}`, p),

  // models
  models: (providerId?: string) =>
    request<ModelView[]>('GET', `/api/models${qs({ provider_id: providerId })}`),
  patchModel: (
    providerId: string,
    modelId: string,
    m: { enabled?: boolean; alias?: string; pricing?: Record<string, unknown> },
  ) => request<{ ok: string }>('PATCH', `/api/models/${providerId}/${modelId}`, m),

  // users
  users: (f: { page?: number; page_size?: number; q?: string; role?: string; status?: string } = {}) =>
    request<Page<User>>('GET', `/api/users${qs(f)}`),
  user: (id: string) => request<UserDetail>('GET', `/api/users/${id}`),
  createUser: (u: Record<string, unknown>) => request<{ id: string }>('POST', '/api/users', u),
  patchUser: (id: string, u: Record<string, unknown>) =>
    request<{ ok: string }>('PATCH', `/api/users/${id}`, u),

  // API keys
  apiKeys: (f: { user_id?: string; page?: number; page_size?: number } = {}) =>
    request<Page<ApiKey>>('GET', `/api/gateway-keys${qs(f)}`),
  createApiKey: (k: { user_id: string; name: string; quota_micros?: number; rpm_limit?: number }) =>
    request<IssuedKey>('POST', '/api/gateway-keys', k),
  patchApiKey: (id: string, k: Record<string, unknown>) =>
    request<{ ok: string }>('PATCH', `/api/gateway-keys/${id}`, k),
  deleteApiKey: (id: string) => request<{ ok: string }>('DELETE', `/api/gateway-keys/${id}`),

  // requests
  requests: (f: Record<string, string | number | undefined> = {}) =>
    request<Page<RequestRow>>('GET', `/api/requests${qs(f)}`),
  requestDetail: (id: number) => request<RequestDetail>('GET', `/api/requests/${id}`),
  exportRequestsURL: (f: Record<string, string | number | undefined> = {}) =>
    `/api/requests/export${qs(f)}`,

  // breakers / settings / fx / audit
  breakers: () => request<Breaker[]>('GET', '/api/breaks'),
  resetBreaker: (b: Partial<Breaker>) => request<{ ok: string }>('POST', '/api/breaks/reset', b),
  settings: () => request<Settings>('GET', '/api/settings'),
  patchSettings: (s: Settings) => request<{ ok: string }>('PATCH', '/api/settings', s),
  fx: (base = 'USD', quote = 'CNY') => request<FXRate>('GET', `/api/fx${qs({ base, quote })}`),
  putFX: (r: { base: string; quote: string; rate: number }) =>
    request<{ ok: string }>('POST', '/api/fx', r),
  audit: () => request<AuditEntry[]>('GET', '/api/audit'),
  auditEntry: (id: number) => request<AuditDetail>('GET', `/api/audit/${id}`),

  // playground
  playgroundModels: () => request<PlaygroundModel[]>('GET', '/api/playground/models'),
  playgroundProxy: (path: string, payload: unknown) =>
    request<unknown>('POST', '/api/playground/proxy', { path, payload }),
  video: (id: string) => request<unknown>('GET', `/api/playground/videos/${id}`),
  cancelVideo: (id: string) =>
    request<{ ok: string }>('POST', `/api/playground/videos/${id}/cancel`),
}
