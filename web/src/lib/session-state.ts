import { useSyncExternalStore } from 'react'

/**
 * Whether the session behind the open page still works. A lost session or an
 * unreachable server never navigates away: the page stays and the shell shows a
 * banner, so nothing in progress is thrown away.
 */
export type SessionState = 'ok' | 'ended' | 'unreachable'

let state: SessionState = 'ok'
const listeners = new Set<() => void>()

export const sessionState = () => state

export function setSessionState(next: SessionState) {
  if (next === state) return
  state = next
  for (const l of listeners) l()
}

function subscribe(listener: () => void) {
  listeners.add(listener)
  return () => {
    listeners.delete(listener)
  }
}

export const useSessionState = () => useSyncExternalStore(subscribe, sessionState)
