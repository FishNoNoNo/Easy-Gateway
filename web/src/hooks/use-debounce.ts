import * as React from 'react'
import { debounce, type Debounced } from '@/lib/timing'

/**
 * useDebouncedCallback returns a stable debounced function. The latest `fn`
 * is always the one invoked, so callers need no dependency array, and any
 * pending call is dropped when the component unmounts.
 */
export function useDebouncedCallback<A extends unknown[]>(
  fn: (...args: A) => void,
  wait = 300,
): Debounced<A> {
  const fnRef = React.useRef(fn)
  fnRef.current = fn

  const debounced = React.useMemo(
    () => debounce<A>((...args) => fnRef.current(...args), wait),
    [wait],
  )

  React.useEffect(() => () => debounced.cancel(), [debounced])

  return debounced
}
