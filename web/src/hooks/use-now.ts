import { useEffect, useState } from 'react'

/** Largest delay setTimeout handles without wrapping on 32-bit timers. */
const MAX_TIMEOUT_MS = 2_147_483_647

/**
 * Current time that ticks (once a second by default) while any of the given deadlines
 * (ISO timestamps) is still in the future, and also wakes right as the earliest
 * upcoming deadline passes so transitions do not wait for the next interval tick.
 */
export function useNow(deadlines: (string | null)[], intervalMs = 1000): number {
  const [now, setNow] = useState(() => Date.now())
  let next = Infinity
  for (const d of deadlines) {
    if (!d) continue
    const t = Date.parse(d)
    if (t > now && t < next) next = t
  }
  const active = next !== Infinity
  useEffect(() => {
    if (!active) return
    const id = window.setInterval(() => setNow(Date.now()), intervalMs)
    // Catch up at once: `now` may be stale if the page sat idle before the deadline appeared.
    const first = window.setTimeout(() => setNow(Date.now()), 0)
    // Wake right after the earliest deadline so a long interval cannot lag past a switch.
    const untilNext = next - Date.now()
    const edge =
      untilNext > 0 && untilNext <= MAX_TIMEOUT_MS
        ? window.setTimeout(() => setNow(Date.now()), untilNext + 5)
        : undefined
    return () => {
      window.clearInterval(id)
      window.clearTimeout(first)
      if (edge !== undefined) window.clearTimeout(edge)
    }
  }, [active, intervalMs, next])
  return now
}
