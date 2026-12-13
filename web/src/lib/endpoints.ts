// Typed endpoint wrappers.

import { request, qs } from './api'
import type {
  ApiKey, AuditDetail, AuditEntry, Breaker, FXRate, IssuedKey, LoginResponse,
  ModelView, Overview, Page, PlaygroundModel, Plugin, PluginModel, Profile, Provider, ProviderKey,
  PublicInfo, RequestDetail, RequestRow, Settings, User, UserDetail,
} from '../types/api'

export const api = {
  // auth
  login: (email: string, password: string) =>
    request<LoginResponse>('POST', '/api/login', { email, password }),
  logout: () => request<{ ok: string }>('POST', '/api/logout'),

  // public landing facts (no session required)
  publicInfo: () => request<PublicInfo>('GET', '/api/public/info'),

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
  // Models the plugin declares right now (from the loaded adapter, not the DB).
  pluginModels: (pluginId: string) =>
    request<PluginModel[]>('GET', `/api/plugins/${pluginId}/models`),
  createProvider: (p: {
    id: string
    display_name: string
    plugin_id: string
    base_url?: string
    weight?: number
    priority?: number
  }) => request<{ id: string }>('POST', '/api/providers', p),
  deleteProvider: (id: string) => request<{ ok: string }>('DELETE', `/api/providers/${id}`),

  // A provider's models: the operator chooses which declared models it offers.
  addProviderModels: (providerId: string, modelIds: string[]) =>
    request<{ added: number }>('POST', `/api/providers/${providerId}/models`, { model_ids: modelIds }),
  removeProviderModel: (providerId: string, modelId: string) =>
    request<{ ok: string }>(
      'DELETE',
      `/api/providers/${providerId}/models${qs({ model_id: modelId })}`,
    ),

  // provider settings
  patchProvider: (id: string, p: Partial<Pick<Provider, 'weight' | 'priority' | 'base_url' | 'enabled'>>) =>
    request<{ ok: string }>('PATCH', `/api/providers/${id}`, p),

  // models
  models: (providerId?: string) =>
    request<ModelView[]>('GET', `/api/models${qs({ provider_id: providerId })}`),
  providerModels: (providerId: string) =>
    request<ModelView[]>('GET', `/api/providers/${providerId}/models`),
  patchModel: (
    providerId: string,
    modelId: string,
    m: { enabled?: boolean; alias?: string; pricing?: Record<string, unknown> },
  ) =>
    request<{ ok: string }>('PATCH', '/api/models', {
      provider_id: providerId,
      model_id: modelId,
      ...m,
    }),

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
  // allApiKeys pages through every key of an account; the requests page needs
  // the full list to offer a per-key filter, and the key list endpoint caps a
  // page at 500.
  allApiKeys: async (userID?: string): Promise<ApiKey[]> => {
    const out: ApiKey[] = []
    for (let page = 1; ; page++) {
      const res = await request<Page<ApiKey>>(
        'GET', `/api/gateway-keys${qs({ user_id: userID || undefined, page, page_size: 500 })}`,
      )
      out.push(...res.items)
      if (res.items.length === 0 || out.length >= res.total) return out
    }
  },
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
  /** Clears every endpoint circuit of one provider or model in one call. */
  resetBreakers: (b: { provider_id?: string; model_id?: string }) =>
    request<{ ok: string; reset: number }>('POST', '/api/breaks/reset-matching', b),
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
  imageTask: (id: string) => request<unknown>('GET', `/api/playground/images/${id}`),
}
