// Shared ECharts palette. ECharts paints to a canvas and cannot resolve CSS
// variables, so the palette is read from the document element once per theme
// and passed through charts.
import { useMemo } from 'react'
import { useTheme } from '@/hooks/theme'

// The five validated token slots, in fixed order. --token-* cover the token
// breakdown; --chart-1..5 cover everything else (modalities, errors, latency).
const TOKEN_VARS = ['--token-input', '--token-cache-read', '--token-cache-write', '--token-output', '--token-reasoning'] as const

export interface ChartPalette {
  primary: string
  info: string
  warn: string
  violet: string
  danger: string
  axis: string
  line: string
  /** Categorical slots in fixed order; index 0 is the first series. */
  slots: string[]
  /** Token-breakdown slots keyed by their semantic part; theme-aware. */
  tokens: Record<string, string>
  /** Sequential ramp for heatmap/treemap, light=low, dark=high. */
  heat: string[]
  /** Semantic good/bad pair for success/error stacks. */
  good: string
  bad: string
}

function cssRead(name: string, fallback: string): string {
  const css = getComputedStyle(document.documentElement)
  return css.getPropertyValue(name).trim() || fallback
}

export function readPalette(): ChartPalette {
  const tokens: Record<string, string> = {}
  const tokenFallbacks: Record<string, string> = {
    '--token-input': '#257de0',
    '--token-cache-read': '#00b894',
    '--token-cache-write': '#f47230',
    '--token-output': '#6a4ce2',
    '--token-reasoning': '#f2a600',
  }
  for (const v of TOKEN_VARS) tokens[v] = cssRead(v, tokenFallbacks[v])

  // The categorical slots are shared with the shadcn chart tokens. Their
  // oklch values resolve to valid canvas colors through getComputedStyle.
  const slots = [
    cssRead('--chart-1', '#6366f1'),
    cssRead('--chart-2', '#14b8a6'),
    cssRead('--chart-3', '#f59e0b'),
    cssRead('--chart-4', '#a855f7'),
    cssRead('--chart-5', '#ef4444'),
  ]
  return {
    primary: slots[0],
    info: slots[1],
    warn: slots[2],
    violet: slots[3],
    danger: slots[4],
    axis: cssRead('--muted-foreground', '#6b7280'),
    line: cssRead('--border', '#e5e7eb'),
    slots,
    tokens,
    // One hue, light→dark for magnitude. The light and dark themes supply
    // their own ramp through --heat-1..5.
    heat: [
      cssRead('--heat-1', '#dbeafe'),
      cssRead('--heat-2', '#93c5fd'),
      cssRead('--heat-3', '#60a5fa'),
      cssRead('--heat-4', '#3b82f6'),
      cssRead('--heat-5', '#1d4ed8'),
    ],
    good: tokens['--token-cache-read'],
    bad: cssRead('--chart-5', '#ef4444'),
  }
}

/** useChartPalette returns the palette and re-reads it when the theme flips. */
export function useChartPalette(): ChartPalette {
  const { resolved } = useTheme()
  // resolved is a dependency because the CSS variables on :root change with
  // the class rather than with any React state the chart could observe.
  return useMemo(() => readPalette(), [resolved])
}
