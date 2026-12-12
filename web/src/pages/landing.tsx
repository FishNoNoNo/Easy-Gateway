import * as React from 'react'
import { Link } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import {
  ArrowRight, Check, CheckCircle2, Copy, ExternalLink, FileCode2, Layers,
  LockKeyhole, Package, Route, Sparkles, Wand2,
} from 'lucide-react'
import { toast } from 'sonner'
import { Button } from '@/components/ui/button'
import { Badge } from '@/components/ui/badge'
import { Card } from '@/components/ui/card'
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'
import { ThemeToggle } from '@/components/theme-toggle'
import { LanguageSwitch } from '@/components/language-switch'
import { LogosMarquee } from '@/components/landing/logos-marquee'
import { useAuth, isSignedIn } from '@/hooks/auth'
import { api } from '@/lib/endpoints'
import { CLIENT_LOGOS, PROVIDER_LOGOS } from '@/lib/brands'
import { cn } from '@/lib/utils'
import type { PublicInfo } from '@/types/api'

// Docs site and repository are static links; the deployment itself serves
// neither, so they point at the public project.
const DOCS_URL = 'https://github.com/FishNoNoNo/Easy-Gateway'
const REPO_URL = 'https://github.com/FishNoNoNo/Easy-Gateway'

/**
 * baseURL is the origin the browser reached the gateway on. Behind a TLS edge
 * this is the public https host, which is exactly what a client should use.
 */
function baseURL(): string {
  return `${window.location.origin}/v1`
}

export function LandingPage() {
  const { auth } = useAuth()
  const signedIn = isSignedIn(auth)

  // Public facts degrade quietly: the page still renders on a fresh, empty
  // deployment or if the request fails.
  const info = useQuery({
    queryKey: ['public-info'],
    queryFn: api.publicInfo,
    staleTime: 60_000,
    retry: 0,
  })

  return (
    <div className="min-h-screen bg-background text-foreground">
      <SiteHeader signedIn={signedIn} />
      <main>
        <Hero info={info.data} signedIn={signedIn} />
        <StatsBand />
        <Features />
        <Endpoints info={info.data} />
        <Start />
        <SiteFooter />
      </main>
    </div>
  )
}

// ---- header ----

function SiteHeader({ signedIn }: { signedIn: boolean }) {
  const { t } = useTranslation(['landing', 'common'])
  return (
    <header className="sticky top-0 z-40 border-b border-border/60 bg-background/80 backdrop-blur-lg">
      <div className="mx-auto flex h-14 max-w-7xl items-center gap-3 px-4 sm:px-6">
        <a href="#top" className="flex items-center gap-2.5">
          <img src="/favicon.svg" alt="" className="h-6 w-6" />
          <span className="text-sm font-semibold tracking-tight">{t('common:app.name')}</span>
          <Badge variant="outline" className="hidden text-[10px] sm:inline-flex">
            {t('brandSubtitle')}
          </Badge>
        </a>
        <div className="ml-auto flex items-center gap-1.5">
          <LanguageSwitch />
          <ThemeToggle />
          <Button size="sm" asChild>
            <Link to={signedIn ? '/overview' : '/login'}>
              {signedIn ? t('nav:overview') : t('common:action.signInNow')}
              <ArrowRight className="h-3.5 w-3.5" />
            </Link>
          </Button>
        </div>
      </div>
    </header>
  )
}

// ---- hero ----

function Hero({ info, signedIn }: { info?: PublicInfo; signedIn: boolean }) {
  const { t } = useTranslation(['landing', 'common'])
  return (
    <section id="top" className="relative overflow-hidden">
      {/* Aurora backdrop: two soft blobs, transform-only drift, no layout cost. */}
      <div aria-hidden className="pointer-events-none absolute inset-0 -z-10">
        <div className="absolute inset-0 bg-gradient-to-b from-cyan-500/5 via-transparent to-transparent" />
        <div className="aurora-blob absolute -left-24 top-0 h-[28rem] w-[28rem] rounded-full bg-cyan-400/15 blur-3xl" />
        <div
          className="aurora-blob absolute -right-16 top-24 h-[24rem] w-[24rem] rounded-full bg-violet-400/15 blur-3xl"
          style={{ animationDelay: '-6s' }}
        />
      </div>

      <div className="mx-auto grid max-w-7xl items-center gap-12 px-4 py-16 sm:px-6 lg:grid-cols-2 lg:py-24">
        <div>
          <span className="inline-flex items-center gap-1.5 rounded-full border border-border bg-card/70 px-3 py-1 text-xs font-medium text-muted-foreground shadow-xs">
            <Sparkles className="h-3 w-3 text-cyan-500" />
            {t('hero.badgeApi')}
          </span>
          <h1 className="mt-5 text-4xl font-bold leading-tight tracking-tight sm:text-5xl">
            {t('hero.title')}
            <br />
            <span className="bg-gradient-to-r from-cyan-500 via-sky-500 to-violet-500 bg-clip-text text-transparent">
              {t('hero.titleAccent')}
            </span>
          </h1>
          <p className="mt-5 max-w-xl text-base leading-relaxed text-muted-foreground">
            {t('hero.subtitle')}
          </p>

          <div className="mt-7 flex flex-wrap items-center gap-3">
            <Button size="lg" asChild>
              <Link to={signedIn ? '/overview' : '/login'}>
                {t('hero.getStarted')}
                <ArrowRight className="h-4 w-4" />
              </Link>
            </Button>
            <Button size="lg" variant="outline" asChild>
              <a href={DOCS_URL} target="_blank" rel="noreferrer">
                <FileCode2 className="h-4 w-4" />
                {t('hero.docs')}
              </a>
            </Button>
          </div>

          <div className="mt-8">
            <p className="text-xs font-medium text-muted-foreground">
              {t('hero.clientsLabel')}
            </p>
            <p className="mt-1 text-xs text-muted-foreground/80">
              {t('hero.clientsHint')}
            </p>
            <div className="mt-3 flex flex-wrap items-center gap-x-5 gap-y-2.5 opacity-80">
              {CLIENT_LOGOS.slice(0, 7).map((logo) => (
                <img
                  key={logo.name}
                  src={logo.src}
                  alt={logo.name}
                  title={logo.name}
                  className={cn(
                    'h-5 w-5 object-contain grayscale transition-all hover:grayscale-0',
                    logo.mono && 'dark:invert',
                  )}
                />
              ))}
            </div>
          </div>
        </div>

        <HeroCard info={info} />
      </div>
    </section>
  )
}

// HeroCard is the right-hand showpiece: a code sample that doubles as the
// copy-the-base-URL control the request asks for.
function HeroCard({ info }: { info?: PublicInfo }) {
  const { t } = useTranslation(['landing', 'common'])
  const [copied, setCopied] = React.useState(false)
  const [tab, setTab] = React.useState(0)
  const url = baseURL()

  const copy = async () => {
    try {
      await navigator.clipboard.writeText(url)
      setCopied(true)
      toast.success(t('endpoints.copied'))
      window.setTimeout(() => setCopied(false), 1600)
    } catch {
      toast.error(t('common:copy.failed'))
    }
  }

  return (
    <div className="relative">
      <div
        aria-hidden
        className="absolute -inset-4 -z-10 rounded-3xl bg-gradient-to-tr from-cyan-500/10 via-transparent to-violet-500/10 blur-2xl"
      />
      <Card className="overflow-hidden rounded-2xl p-0 shadow-xl">
        <div className="flex items-center gap-2 border-b bg-muted/40 px-4 py-2.5">
          <span className="h-2.5 w-2.5 rounded-full bg-red-400/80" />
          <span className="h-2.5 w-2.5 rounded-full bg-amber-400/80" />
          <span className="h-2.5 w-2.5 rounded-full bg-emerald-400/80" />
          <span className="ml-2 font-mono text-xs text-muted-foreground">
            POST {SAMPLE[tab].path}
          </span>
          <span className="ml-auto inline-flex items-center gap-1 text-[10px] font-medium text-emerald-600 dark:text-emerald-400">
            <CheckCircle2 className="h-3 w-3" /> 200 OK
          </span>
        </div>

        <div className="px-4 pb-3 pt-4">
          <div className="mb-3 flex items-center gap-2 rounded-lg border bg-muted/40 p-1 pl-3">
            <span className="shrink-0 font-mono text-[11px] text-muted-foreground">BASE URL</span>
            <code className="min-w-0 flex-1 truncate font-mono text-xs">{url}</code>
            <Tooltip>
              <TooltipTrigger asChild>
                <Button size="icon-sm" variant="ghost" onClick={copy} aria-label={t('endpoints.copyBaseUrl')}>
                  {copied ? <Check className="h-3.5 w-3.5 text-emerald-500" /> : <Copy className="h-3.5 w-3.5" />}
                </Button>
              </TooltipTrigger>
              <TooltipContent side="bottom">{t('endpoints.copyBaseUrl')}</TooltipContent>
            </Tooltip>
          </div>

          {/* One tab per upstream protocol the gateway speaks. */}
          <div role="tablist" className="mb-2 flex flex-wrap gap-1">
            {SAMPLE.map((s, i) => (
              <button
                key={s.id}
                role="tab"
                aria-selected={tab === i}
                onClick={() => setTab(i)}
                className={cn(
                  'rounded-md px-2.5 py-1 text-[11px] font-medium transition-colors',
                  tab === i
                    ? 'bg-muted text-foreground'
                    : 'text-muted-foreground hover:bg-muted/60 hover:text-foreground',
                )}
              >
                {s.label}
              </button>
            ))}
          </div>

          <pre className="overflow-x-auto rounded-lg bg-[color-mix(in_oklch,var(--muted)_60%,transparent)] p-3 font-mono text-[11.5px] leading-relaxed">
            <code>{codeSample(url, tab)}</code>
          </pre>
        </div>

        <div className="flex items-center justify-between border-t bg-muted/30 px-4 py-2 text-[10px] text-muted-foreground">
          <span className="font-mono">142 ms · 27 tokens · {info ? `${info.models} models` : 'stream · sse'}</span>
          <span className="font-mono uppercase tracking-wide">stream · sse</span>
        </div>
      </Card>
    </div>
  )
}

// SAMPLE is the protocol picker's data. The payloads are static strings rendered
// into <code>; nothing here is user-controlled.
const SAMPLE = [
  { id: 'openai', label: 'OpenAI', path: '/v1/chat/completions' },
  { id: 'anthropic', label: 'Anthropic', path: '/v1/messages' },
  { id: 'responses', label: 'Responses', path: '/v1/responses' },
  { id: 'openai-sdk', label: 'OpenAI SDK', path: '/v1/chat/completions' },
] as const

// codeSample renders the curl example for one protocol with light inline
// colouring.
function codeSample(url: string, tab: number) {
  const id = SAMPLE[tab].id
  const auth = (
    <span className="text-emerald-600 dark:text-emerald-400">&quot;Authorization: Bearer sk-…&quot;</span>
  )
  const key = <span className="text-emerald-600 dark:text-emerald-400">&quot;x-api-key: sk-…&quot;</span>
  const head = <span className="text-emerald-600 dark:text-emerald-400">&quot;Content-Type: application/json&quot;</span>
  const anthropicVer = (
    <span className="text-emerald-600 dark:text-emerald-400">&quot;anthropic-version: 2023-06-01&quot;</span>
  )
  const u = <span className="text-emerald-600 dark:text-emerald-400">&quot;{url}</span>

  if (id === 'anthropic') {
    return (
      <>
        <span className="text-cyan-600 dark:text-cyan-400">curl</span> -X POST {u}/messages&quot; \&#10;
        {'  '}-H {key} \&#10;
        {'  '}-H {anthropicVer} \&#10;
        {'  '}-H {head} \&#10;
        {'  '}-d <span className="text-violet-600 dark:text-violet-400">{`'{"model":"your-model","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}'`}</span>
      </>
    )
  }
  if (id === 'responses') {
    return (
      <>
        <span className="text-cyan-600 dark:text-cyan-400">curl</span> -X POST {u}/responses&quot; \&#10;
        {'  '}-H {auth} \&#10;
        {'  '}-H {head} \&#10;
        {'  '}-d <span className="text-violet-600 dark:text-violet-400">{`'{"model":"your-model","input":"hi"}'`}</span>
      </>
    )
  }
  if (id === 'openai-sdk') {
    return (
      <>
        <span className="text-cyan-600 dark:text-cyan-400">import</span> OpenAI{' '}
        <span className="text-cyan-600 dark:text-cyan-400">from</span>{' '}
        <span className="text-emerald-600 dark:text-emerald-400">&quot;openai&quot;</span>&#10;
        {'\n'}
        <span className="text-cyan-600 dark:text-cyan-400">const</span> client ={' '}
        <span className="text-cyan-600 dark:text-cyan-400">new</span> OpenAI({'{'}&#10;
        {'  '}baseURL: <span className="text-emerald-600 dark:text-emerald-400">&quot;{url}&quot;</span>,&#10;
        {'  '}apiKey: <span className="text-emerald-600 dark:text-emerald-400">&quot;sk-…&quot;</span>,&#10;
        {'}'})&#10;
        {'\n'}
        <span className="text-cyan-600 dark:text-cyan-400">await</span> client.chat.completions.create({'{'}&#10;
        {'  '}model: <span className="text-emerald-600 dark:text-emerald-400">&quot;your-model&quot;</span>,&#10;
        {'  '}messages: [{'{'} role: <span className="text-emerald-600 dark:text-emerald-400">&quot;user&quot;</span>, content:{' '}
        <span className="text-emerald-600 dark:text-emerald-400">&quot;hi&quot;</span> {'}'}],&#10;
        {'}'})
      </>
    )
  }
  // Default: the OpenAI chat completions wire format.
  return (
    <>
      <span className="text-cyan-600 dark:text-cyan-400">curl</span> -X POST {u}/chat/completions&quot; \&#10;
      {'  '}-H {auth} \&#10;
      {'  '}-H {head} \&#10;
      {'  '}-d <span className="text-violet-600 dark:text-violet-400">{`'{"model":"your-model","messages":[{"role":"user","content":"hi"}]}'`}</span>
    </>
  )
}

// ---- stats band ----

// HERO_STATS are marketing figures, fixed on purpose: the landing page must read
// the same on a fresh install and on a busy deployment. The count-up animation
// runs once when the band scrolls into view.
const HERO_STATS = [
  { value: 60, suffix: '+', labelKey: 'stats.providers', icon: Layers },
  { value: 200, suffix: '+', labelKey: 'stats.models', icon: Package },
  { value: 10, suffix: '', labelKey: 'stats.kinds', icon: Wand2 },
  { value: 99.9, suffix: '%', labelKey: 'stats.uptime', icon: Route },
] as const

/** CountUp animates a number from 0 to target when it enters the viewport. */
function CountUp({ target, suffix }: { target: number; suffix: string }) {
  const ref = React.useRef<HTMLSpanElement>(null)
  const [value, setValue] = React.useState(0)
  // Keep the decimal precision the target declares (e.g. 99.9 → one place).
  const decimals = (String(target).split('.')[1] ?? '').length

  React.useEffect(() => {
    const el = ref.current
    if (!el) return
    const reduce = window.matchMedia('(prefers-reduced-motion: reduce)').matches
    if (reduce) {
      setValue(target)
      return
    }
    let raf = 0
    const start = performance.now()
    const duration = 1400
    const tick = (now: number) => {
      const p = Math.min(1, (now - start) / duration)
      // easeOutCubic: fast start, gentle landing.
      const eased = 1 - Math.pow(1 - p, 3)
      setValue(target * eased)
      if (p < 1) raf = requestAnimationFrame(tick)
    }
    const io = new IntersectionObserver(
      (entries) => {
        if (entries.some((e) => e.isIntersecting)) {
          raf = requestAnimationFrame(tick)
          io.disconnect()
        }
      },
      { threshold: 0.4 },
    )
    io.observe(el)
    return () => {
      io.disconnect()
      cancelAnimationFrame(raf)
    }
  }, [target])

  return (
    <span ref={ref} className="text-3xl font-bold tabular-nums tracking-tight">
      {value.toLocaleString(undefined, {
        minimumFractionDigits: decimals,
        maximumFractionDigits: decimals,
      })}
      {suffix}
    </span>
  )
}

function StatsBand() {
  const { t } = useTranslation('landing')
  return (
    <section className="border-y bg-muted/30">
      <div className="mx-auto grid max-w-7xl grid-cols-2 gap-px px-4 py-10 sm:px-6 md:grid-cols-4">
        {HERO_STATS.map(({ value, suffix, labelKey, icon: Icon }) => (
          <div key={labelKey} className="flex flex-col items-center gap-1.5 text-center">
            <Icon className="h-4 w-4 text-muted-foreground/70" />
            <CountUp target={value} suffix={suffix} />
            <span className="text-xs text-muted-foreground">{t(labelKey)}</span>
          </div>
        ))}
      </div>
    </section>
  )
}

// ---- provider marquee ----

function ProviderBand() {
  return (
    <section className="mx-auto max-w-7xl px-4 py-14 sm:px-6">
      <LogosMarquee rowA={PROVIDER_LOGOS} rowB={CLIENT_LOGOS} />
    </section>
  )
}

// ---- features ----

const FEATURES = [
  { key: 'singleBinary', icon: Package },
  { key: 'secure', icon: LockKeyhole },
  { key: 'fileAsPlugin', icon: FileCode2 },
  { key: 'allModality', icon: Sparkles },
  { key: 'routing', icon: Route },
  { key: 'observability', icon: Layers },
] as const

function Features() {
  const { t } = useTranslation('landing')
  return (
    <>
      <ProviderBand />
      <section id="features" className="border-t bg-muted/20">
        <div className="mx-auto max-w-7xl px-4 py-16 sm:px-6">
          <div className="max-w-2xl">
            <p className="text-xs font-medium uppercase tracking-wider text-muted-foreground">
              {t('features.title')}
            </p>
            <h2 className="mt-2 text-3xl font-bold tracking-tight">
              {t('features.titleAccent')}
            </h2>
          </div>
          <div className="mt-10 grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
            {FEATURES.map(({ key, icon: Icon }, i) => (
              <Card key={key} className="gap-0 p-5 transition-colors hover:border-border">
                <div className="flex items-center justify-between">
                  <span className="inline-flex h-9 w-9 items-center justify-center rounded-lg bg-primary/5 text-primary">
                    <Icon className="h-4 w-4" />
                  </span>
                  <span className="font-mono text-[10px] text-muted-foreground/60">
                    {String(i + 1).padStart(2, '0')}
                  </span>
                </div>
                <h3 className="mt-4 text-sm font-semibold">
                  {t(`features.${key}.title`)}
                </h3>
                <p className="mt-1.5 text-xs leading-relaxed text-muted-foreground">
                  {t(`features.${key}.desc`)}
                </p>
              </Card>
            ))}
          </div>
        </div>
      </section>
    </>
  )
}

// ---- endpoints ----

function Endpoints({ info }: { info?: PublicInfo }) {
  const { t } = useTranslation(['landing', 'common'])
  const [copied, setCopied] = React.useState(false)
  const url = baseURL()
  const endpoints = info?.endpoints ?? [
    '/v1/chat/completions', '/v1/responses', '/v1/embeddings', '/v1/models',
  ]

  const copy = async () => {
    try {
      await navigator.clipboard.writeText(url)
      setCopied(true)
      toast.success(t('endpoints.copied'))
      window.setTimeout(() => setCopied(false), 1600)
    } catch {
      toast.error(t('common:copy.failed'))
    }
  }

  return (
    <section id="endpoints" className="border-t">
      <div className="mx-auto max-w-7xl px-4 py-16 sm:px-6">
        <div className="flex flex-wrap items-end justify-between gap-4">
          <div className="max-w-xl">
            <h2 className="text-2xl font-bold tracking-tight">{t('endpoints.title')}</h2>
            <p className="mt-2 text-sm text-muted-foreground">{t('endpoints.desc')}</p>
          </div>
          <Tooltip>
            <TooltipTrigger asChild>
              <Button variant="outline" onClick={copy}>
                {copied ? <Check className="h-4 w-4 text-emerald-500" /> : <Copy className="h-4 w-4" />}
                {t('endpoints.copyBaseUrl')}
              </Button>
            </TooltipTrigger>
            <TooltipContent side="bottom">{t('endpoints.copyBaseUrlHint')}</TooltipContent>
          </Tooltip>
        </div>

        <div className="mt-6 grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
          <Card className="gap-0 border-primary/20 bg-primary/[0.03] p-4">
            <div className="text-[10px] font-medium uppercase tracking-wider text-muted-foreground">
              Base URL
            </div>
            <code className="mt-1 block break-all font-mono text-sm font-medium">{url}</code>
          </Card>
          {endpoints.map((path) => (
            <Card key={path} className="gap-0 p-4">
              <div className="flex items-center gap-2">
                <Badge variant="secondary" className="font-mono text-[10px]">POST</Badge>
                <code className="truncate font-mono text-xs">{path}</code>
              </div>
            </Card>
          ))}
        </div>
      </div>
    </section>
  )
}

// ---- three steps ----

const STEPS = ['step1', 'step2', 'step3'] as const

function Start() {
  const { t } = useTranslation('landing')
  return (
    <section id="start" className="border-t bg-muted/20">
      <div className="mx-auto max-w-7xl px-4 py-16 sm:px-6">
        <h2 className="text-2xl font-bold tracking-tight">{t('start.title')}</h2>
        <div className="mt-8 grid gap-4 md:grid-cols-3">
          {STEPS.map((key, i) => (
            <Card key={key} className="gap-0 p-5">
              <div className="flex items-center gap-2">
                <span className="inline-flex h-7 w-7 items-center justify-center rounded-full bg-primary text-xs font-semibold text-primary-foreground">
                  {i + 1}
                </span>
                <h3 className="text-sm font-semibold">{t(`start.${key}.title`)}</h3>
              </div>
              <p className="mt-3 text-xs leading-relaxed text-muted-foreground">
                {t(`start.${key}.desc`)}
              </p>
            </Card>
          ))}
        </div>
      </div>
    </section>
  )
}

// ---- footer ----

function SiteFooter() {
  const { t } = useTranslation(['landing', 'common'])
  return (
    <footer className="border-t">
      <div className="mx-auto flex max-w-7xl flex-col gap-4 px-4 py-8 text-xs text-muted-foreground sm:flex-row sm:items-center sm:justify-between sm:px-6">
        <div className="flex items-center gap-2">
          <img src="/favicon.svg" alt="" className="h-4 w-4" />
          <span className="font-medium text-foreground">{t('common:app.name')}</span>
          <span>· {t('common:app.tagline')}</span>
        </div>
        <div className="flex flex-wrap items-center gap-4">
          <a href={DOCS_URL} target="_blank" rel="noreferrer" className="inline-flex items-center gap-1 hover:text-foreground">
            {t('footer.docs')} <ExternalLink className="h-3 w-3" />
          </a>
          <a href={REPO_URL} target="_blank" rel="noreferrer" className="inline-flex items-center gap-1 hover:text-foreground">
            {t('footer.github')} <ExternalLink className="h-3 w-3" />
          </a>
          <Link to="/login" className="hover:text-foreground">
            {t('footer.signIn')}
          </Link>
          <span className={cn('hidden sm:inline')}>· {t('footer.builtWith')}</span>
        </div>
      </div>
    </footer>
  )
}
