'use client'

import { cn } from '@/lib/utils'
import { motion } from 'motion/react'
import React from 'react'

// Magic UI marquee (@magicui/marquee): a horizontally scrolling track that
// holds its children twice and slides exactly one copy's width before looping,
// so the seam is invisible. `vertical` turns the same machinery on its side.
//
// The track duplicates children with aria-hidden so screen readers announce the
// list once. Under prefers-reduced-motion the animation is dropped and the
// track becomes a static, wrappable row.
export interface MarqueeProps {
  className?: string
  reverse?: boolean
  pauseOnHover?: boolean
  children?: React.ReactNode
  vertical?: boolean
  repeat?: number
  /** Seconds for one full loop; longer is slower. */
  duration?: number
  [key: string]: unknown
}

export function Marquee({
  className,
  reverse,
  pauseOnHover = false,
  children,
  vertical = false,
  repeat = 4,
  duration = 40,
  ...props
}: MarqueeProps) {
  return (
    <div
      {...props}
      className={cn(
        'group flex overflow-hidden [--gap:1rem] [gap:var(--gap)]',
        vertical ? 'flex-col' : 'flex-row',
        className,
      )}
    >
      {Array.from({ length: repeat }, (_, i) => (
        <div
          key={i}
          aria-hidden={i > 0 || undefined}
          className={cn(
            'flex shrink-0 justify-around [gap:var(--gap)]',
            vertical ? 'animate-marquee-vertical flex-col' : 'animate-marquee flex-row',
            pauseOnHover && 'group-hover:[animation-play-state:paused]',
            'motion-reduce:animate-none',
          )}
          style={{
            animationDirection: reverse ? 'reverse' : 'normal',
            animationDuration: `${duration}s`,
          }}
        >
          {children}
        </div>
      ))}
    </div>
  )
}
