// Shared rate limiters. Search boxes, resize listeners and other high-frequency
// sources call through these instead of running work on every event.

export interface Debounced<A extends unknown[]> {
  (...args: A): void
  /** cancel drops a pending trailing call. */
  cancel(): void
  /** flush runs a pending trailing call right away. */
  flush(): void
}

export interface Throttled<A extends unknown[]> {
  (...args: A): void
  /** cancel drops a pending trailing call. */
  cancel(): void
}

/**
 * debounce delays `fn` until `wait` ms have passed without another call. Only
 * the trailing call runs, with the latest arguments.
 */
export function debounce<A extends unknown[]>(
  fn: (...args: A) => void,
  wait = 300,
): Debounced<A> {
  let timer: ReturnType<typeof setTimeout> | undefined
  let pending: A | null = null

  const run = () => {
    timer = undefined
    const args = pending
    pending = null
    if (args) fn(...args)
  }

  const debounced = ((...args: A) => {
    pending = args
    if (timer !== undefined) clearTimeout(timer)
    timer = setTimeout(run, wait)
  }) as Debounced<A>

  debounced.cancel = () => {
    if (timer !== undefined) clearTimeout(timer)
    timer = undefined
    pending = null
  }

  debounced.flush = () => {
    if (timer === undefined) return
    clearTimeout(timer)
    run()
  }

  return debounced
}

/**
 * throttle runs `fn` at most once per `wait` ms. The first call runs at once;
 * calls inside the window collapse into one trailing call with the latest
 * arguments.
 */
export function throttle<A extends unknown[]>(
  fn: (...args: A) => void,
  wait = 100,
): Throttled<A> {
  let last = 0
  let timer: ReturnType<typeof setTimeout> | undefined
  let pending: A | null = null

  const invoke = (args: A) => {
    last = Date.now()
    fn(...args)
  }

  const throttled = ((...args: A) => {
    pending = args
    const remaining = wait - (Date.now() - last)
    if (remaining <= 0) {
      if (timer !== undefined) {
        clearTimeout(timer)
        timer = undefined
      }
      const next = pending
      pending = null
      invoke(next)
      return
    }
    // A timer already armed will pick up the newest arguments.
    if (timer === undefined) {
      timer = setTimeout(() => {
        timer = undefined
        const next = pending
        pending = null
        if (next) invoke(next)
      }, remaining)
    }
  }) as Throttled<A>

  throttled.cancel = () => {
    if (timer !== undefined) clearTimeout(timer)
    timer = undefined
    pending = null
  }

  return throttled
}
