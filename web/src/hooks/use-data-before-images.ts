import { useQueryClient, type Mutation, type Query } from '@tanstack/react-query'
import { useEffect } from 'react'
import { holdImages, resumeImages } from '@/lib/images'

/** A request that takes longer than this no longer keeps artwork waiting. */
const LONGEST_HOLD_MS = 10_000
/** Lets the answer reach the screen first, so artwork it replaces is not asked for again. */
const RESUME_DELAY_MS = 50

/** The visitor waits for this answer; polling and hover prefetches do not count. */
function awaited(query: Query): boolean {
  const { state } = query
  return (
    query.isActive() &&
    state.fetchStatus === 'fetching' &&
    state.fetchFailureCount === 0 &&
    (state.data === undefined || state.isInvalidated || Boolean(state.fetchMeta?.fetchMore))
  )
}

const sending = ({ state }: Mutation) =>
  state.status === 'pending' && !state.isPaused && state.failureCount === 0

/**
 * Artwork makes way while the visitor waits for data: search results, filters,
 * the next page, a game's details or a change being saved. They share one
 * connection, so on a slow link the answer would arrive at a fraction of its
 * speed, behind covers it is often about to replace.
 */
export function useDataBeforeImages() {
  const client = useQueryClient()
  useEffect(() => {
    const queries = client.getQueryCache()
    const mutations = client.getMutationCache()
    /**
     * What the visitor waits for, with the timer that ends its hold; undefined once
     * it ended. Each request has its own, so a stuck one does not cost later ones theirs.
     */
    const open = new Map<Query | Mutation, number | undefined>()
    let holding = false
    let resume: number | undefined

    const update = () => {
      const now = [...open.values()].some((timer) => timer !== undefined)
      if (now === holding) return
      holding = now
      window.clearTimeout(resume)
      if (now) holdImages()
      else resume = window.setTimeout(resumeImages, RESUME_DELAY_MS)
    }

    const check = () => {
      const current = new Set([...queries.getAll().filter(awaited), ...mutations.getAll().filter(sending)])
      for (const [request, timer] of open) {
        if (current.has(request)) continue
        window.clearTimeout(timer)
        open.delete(request)
      }
      for (const request of current) {
        if (open.has(request)) continue
        open.set(request, window.setTimeout(() => {
          open.set(request, undefined)
          update()
        }, LONGEST_HOLD_MS))
      }
      update()
    }

    const stop = [queries.subscribe(check), mutations.subscribe(check)]
    check()
    return () => {
      for (const unsubscribe of stop) unsubscribe()
      for (const timer of open.values()) window.clearTimeout(timer)
      window.clearTimeout(resume)
      resumeImages()
    }
  }, [client])
}
