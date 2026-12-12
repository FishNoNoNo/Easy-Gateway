import { Marquee } from '@/components/ui/marquee'
import { cn } from '@/lib/utils'
import type { BrandLogo } from '@/lib/brands'

/**
 * LogosMarquee is a two-row brand strip built on Magic UI's Marquee.
 *
 * Both rows repeat the list enough times to cover a wide screen without a
 * visible gap, the bottom row runs in reverse and slightly faster, and both
 * pause on hover. The edges are feathered with a mask so the loop's start and
 * end never look abrupt.
 */
export function LogosMarquee({
  rowA, rowB, rowADurationSec = 55, rowBDurationSec = 42,
}: {
  rowA: BrandLogo[]
  rowB?: BrandLogo[]
  rowADurationSec?: number
  rowBDurationSec?: number
}) {
  return (
    <div className="relative space-y-4 [mask-image:linear-gradient(to_right,transparent,black_6%,black_94%,transparent)]">
      <Marquee pauseOnHover repeat={3} duration={rowADurationSec} className="[--gap:0.75rem] py-0">
        {rowA.map((logo) => (
          <LogoPill key={logo.name} logo={logo} />
        ))}
      </Marquee>
      {rowB && (
        <Marquee
          pauseOnHover
          reverse
          repeat={3}
          duration={rowBDurationSec}
          className="[--gap:0.75rem] py-0"
        >
          {rowB.map((logo) => (
            <LogoPill key={logo.name} logo={logo} />
          ))}
        </Marquee>
      )}
    </div>
  )
}

function LogoPill({ logo }: { logo: BrandLogo }) {
  return (
    <div
      title={logo.name}
      className="flex h-14 shrink-0 items-center gap-2.5 rounded-xl border border-border/70 bg-card/60 px-4 shadow-xs backdrop-blur-sm transition-colors hover:border-border hover:bg-card"
    >
      <img
        src={logo.src}
        alt={logo.name}
        loading="lazy"
        decoding="async"
        className={cn(
          'h-6 w-6 shrink-0 object-contain',
          // A single-colour mark resolves currentColor to black through <img>;
          // invert it in dark mode so it stays visible.
          logo.mono && 'dark:invert',
        )}
      />
      <span className="whitespace-nowrap text-sm font-medium text-muted-foreground">
        {logo.name}
      </span>
    </div>
  )
}
