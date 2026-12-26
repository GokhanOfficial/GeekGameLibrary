// Free games: GET /giveaways, shared by the rail badge, the library teaser and the /free page.
import { queryOptions, useMutation, useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query'
import { giveawaysFreshMs } from '@/lib/giveaways'
import { defaultScope } from '@/lib/scope'
import { get, post } from './client'
import { keys, useLibraries, useMe } from './queries'
import type { GiveawaysData } from './types'

export const giveawaysQuery = (scope: string) =>
  queryOptions({
    queryKey: [...keys.giveaways, scope],
    queryFn: ({ signal }) =>
      get<GiveawaysData>(`/giveaways?scope=${encodeURIComponent(scope)}&mature=0`, signal),
    // Opening the page or returning to the tab asks again unless the list is this recent.
    staleTime: ({ state }) => Math.min(60_000, giveawaysFreshMs(state.data, state.dataUpdatedAt)),
  })

export const useGiveaways = (scope: string | null) =>
  useQuery({
    ...giveawaysQuery(scope ?? 'me'),
    enabled: scope !== null,
    // An open page follows a store switch by itself. Hidden tabs pause and catch up on focus.
    refetchInterval: ({ state }) => state.data !== undefined && giveawaysFreshMs(state.data, state.dataUpdatedAt),
    // Keep the cards while the owner scope changes; the page hides the owners meanwhile.
    placeholderData: (previous: GiveawaysData | undefined) => previous,
  })

/** The default library's scope (D4), or null until it is known (so only one request is made). */
export function useDefaultGiveawayScope(): string | null {
  const me = useMe().data?.user
  const libraries = useLibraries()
  if (!me || libraries.isPending) return null
  return defaultScope(me, libraries.data ?? [])
}

export function invalidateGiveaways(qc: QueryClient) {
  void qc.invalidateQueries({ queryKey: keys.giveaways })
}

export function useRefreshAdminGiveaways() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: () => post<{ configured: boolean; queued: boolean }>('/admin/giveaways/refresh'),
    // The refresh runs in the background on the server; look again shortly after.
    onSuccess: () => void window.setTimeout(() => invalidateGiveaways(qc), 5000),
  })
}
