import { useQueryClient, type Mutation, type Query } from '@tanstack/react-query'
import { useEffect } from 'react'
import { holdImages, resumeImages } from '@/lib/images'

/** A server that takes longer than this no longer keeps artwork waiting. */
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
    let waiting = false
    let limit: number | undefined
    let resume: number | undefined

    const check = () => {
      const now = queries.getAll().some(awaited) || mutations.getAll().some(sending)
      if (now === waiting) return
      waiting = now
      window.clearTimeout(limit)
      window.clearTimeout(resume)
      if (now) {
        holdImages()
        limit = window.setTimeout(resumeImages, LONGEST_HOLD_MS)
      } else resume = window.setTimeout(resumeImages, RESUME_DELAY_MS)
    }

    const stop = [queries.subscribe(check), mutations.subscribe(check)]
    check()
    return () => {
      for (const unsubscribe of stop) unsubscribe()
      window.clearTimeout(limit)
      window.clearTimeout(resume)
      resumeImages()
    }
  }, [client])
}
