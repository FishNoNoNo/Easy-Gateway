import i18n from 'i18next'
import { initReactI18next } from 'react-i18next'

import zhCommon from '@/locales/zh/common.json'
import zhNav from '@/locales/zh/nav.json'
import zhLanding from '@/locales/zh/landing.json'
import zhOverview from '@/locales/zh/overview.json'
import zhLogin from '@/locales/zh/login.json'
import zhAudit from '@/locales/zh/audit.json'
import zhModels from '@/locales/zh/models.json'
import zhUsers from '@/locales/zh/users.json'
import zhApiKeys from '@/locales/zh/apiKeys.json'
import zhRequests from '@/locales/zh/requests.json'
import zhSettings from '@/locales/zh/settings.json'
import zhProfile from '@/locales/zh/profile.json'
import zhUserDetail from '@/locales/zh/userDetail.json'
import zhProviders from '@/locales/zh/providers.json'
import zhPlayground from '@/locales/zh/playground.json'

import enCommon from '@/locales/en/common.json'
import enNav from '@/locales/en/nav.json'
import enLanding from '@/locales/en/landing.json'
import enOverview from '@/locales/en/overview.json'
import enLogin from '@/locales/en/login.json'
import enAudit from '@/locales/en/audit.json'
import enModels from '@/locales/en/models.json'
import enUsers from '@/locales/en/users.json'
import enApiKeys from '@/locales/en/apiKeys.json'
import enRequests from '@/locales/en/requests.json'
import enSettings from '@/locales/en/settings.json'
import enProfile from '@/locales/en/profile.json'
import enUserDetail from '@/locales/en/userDetail.json'
import enProviders from '@/locales/en/providers.json'
import enPlayground from '@/locales/en/playground.json'

export const SUPPORTED_LANGS = ['zh', 'en'] as const
export type Lang = (typeof SUPPORTED_LANGS)[number]

/** STORAGE_KEY persists the chosen language across sessions. */
export const STORAGE_KEY = 'eg_lang'

/**
 * NAMESPACES is one dictionary per page plus the shared ones. A page imports
 * only its own namespace (and common), so a translation file stays readable
 * and the key prefix names its owner.
 */
export const NAMESPACES = [
  'common', 'nav', 'landing', 'overview', 'login', 'audit', 'models',
  'users', 'apiKeys', 'requests', 'settings', 'profile', 'userDetail',
  'providers', 'playground',
] as const

/** normalize maps anything browser-shaped onto one of the supported languages. */
export function normalize(lang: string | null | undefined): Lang {
  return lang?.toLowerCase().startsWith('en') ? 'en' : 'zh'
}

/**
 * resolveLang picks the initial language: an explicit stored choice wins, then
 * the browser's preference, then Chinese (the project's source language).
 */
export function resolveLang(): Lang {
  try {
    const stored = localStorage.getItem(STORAGE_KEY)
    if (stored) return normalize(stored)
  } catch {
    /* storage blocked: fall through to the browser */
  }
  return normalize(navigator.language)
}

// applyHtmlLang updates the document language so the browser picks the right
// font stack, hyphenation and spellcheck. The admin UI is LTR-only.
export function applyHtmlLang(lang: Lang) {
  document.documentElement.lang = lang === 'en' ? 'en' : 'zh-CN'
}

// The language is resolved here rather than by a detector plugin: only two
// languages exist and an explicit stored choice must beat everything else.
void i18n.use(initReactI18next).init({
  resources: {
    zh: {
      common: zhCommon, nav: zhNav, landing: zhLanding, overview: zhOverview,
      login: zhLogin, audit: zhAudit, models: zhModels, users: zhUsers,
      apiKeys: zhApiKeys, requests: zhRequests, settings: zhSettings,
      profile: zhProfile, userDetail: zhUserDetail, providers: zhProviders,
      playground: zhPlayground,
    },
    en: {
      common: enCommon, nav: enNav, landing: enLanding, overview: enOverview,
      login: enLogin, audit: enAudit, models: enModels, users: enUsers,
      apiKeys: enApiKeys, requests: enRequests, settings: enSettings,
      profile: enProfile, userDetail: enUserDetail, providers: enProviders,
      playground: enPlayground,
    },
  },
  lng: resolveLang(),
  fallbackLng: 'zh',
  supportedLngs: SUPPORTED_LANGS,
  nonExplicitSupportedLngs: true,
  defaultNS: 'common',
  ns: [...NAMESPACES],
  // React escapes interpolated values already.
  interpolation: { escapeValue: false },
  returnNull: false,
})

applyHtmlLang(normalize(i18n.language))

/** changeLanguage switches language, persists it and updates <html lang>. */
export async function changeLanguage(lang: Lang) {
  await i18n.changeLanguage(lang)
  try {
    localStorage.setItem(STORAGE_KEY, lang)
  } catch {
    /* storage blocked: the in-memory switch still applies */
  }
  applyHtmlLang(lang)
}

export default i18n
