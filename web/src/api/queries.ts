import {
  infiniteQueryOptions,
  queryOptions,
  useInfiniteQuery,
  useMutation,
  useQuery,
  useQueryClient,
  type QueryClient,
} from '@tanstack/react-query'
import { api, ApiError, del, get, patch, post, put, setCsrfToken } from './client'
import type {
  GameDetail,
  InviteInfo,
  LibraryGamesParams,
  LibraryPageData,
  LibrarySummary,
  LoginBody,
  MeResponse,
  OidcCompleteSetupBody,
  OidcPendingSetup,
  RecentAddition,
  SetupBody,
  SetupStatus,
  SignupBody,
  StoreAccount,
  User,
  UserPatch,
} from './types'

export const keys = {
  me: ['me'] as const,
  setup: ['setup-status'] as const,
  oidcPending: ['oidc-pending'] as const,
  libraries: ['libraries'] as const,
  // Prefixes `['library']` and `['recent']` are what mutations invalidate.
  library: (scope: string, params: LibraryGamesParams) => ['library', scope, params] as const,
  recent: (scope: string, hideObscure: boolean) => ['recent', scope, hideObscure] as const,
  game: (id: number, scope: string) => ['game', id, scope] as const,
  accounts: ['accounts'] as const,
  giveaways: ['giveaways'] as const,
  invite: (token: string) => ['invite', token] as const,
  groups: ['groups'] as const,
  group: (id: number) => ['group', id] as const,
  groupInvites: (id: number) => ['group', id, 'invites'] as const,
  groupRequests: ['group-requests'] as const,
  sessions: ['sessions'] as const,
  adminUsers: ['admin', 'users'] as const,
  adminInvites: ['admin', 'invites'] as const,
  adminSettings: ['admin', 'settings'] as const,
  adminSync: ['admin', 'sync'] as const,
  adminGames: ['admin', 'games'] as const,
}

/** The signed-in user, or null when there is no session. */
export const meQuery = queryOptions({
  queryKey: keys.me,
  queryFn: async (): Promise<MeResponse | null> => {
    try {
      const res = await api<MeResponse>('/auth/me', { quiet401: true })
      setCsrfToken(res.csrfToken)
      return res
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) {
        setCsrfToken(null)
        return null
      }
      throw err
    }
  },
  staleTime: 5 * 60_000,
})

export const setupStatusQuery = queryOptions({
  queryKey: keys.setup,
  queryFn: () => get<SetupStatus>('/setup/status'),
  staleTime: 5 * 60_000,
  // Nothing observes this inside the app; never collect it, or the route guard would block on a refetch.
  gcTime: Infinity,
})

export const oidcPendingQuery = queryOptions({
  queryKey: keys.oidcPending,
  queryFn: () => get<OidcPendingSetup>('/auth/oidc/pending'),
  retry: false,
})

export const librariesQuery = queryOptions({
  queryKey: keys.libraries,
  queryFn: () => get<LibrarySummary[]>('/libraries'),
  staleTime: 60_000,
})

export const LIBRARY_PAGE_SIZE = 60
/** Beyond this many loaded pages, focusing the window no longer refetches them all. */
const FOCUS_REFETCH_MAX_PAGES = 3

/** The query string of a library listing, without defaults. */
export function libraryGamesSearch(p: LibraryGamesParams): string {
  const out = new URLSearchParams()
  if (p.own !== 'all') out.set('own', p.own)
  if (p.stores.length) out.set('stores', p.stores.join(','))
  if (p.owners.length) out.set('owners', p.owners.join(','))
  if (p.q) out.set('q', p.q)
  if (p.sort !== 'title') out.set('sort', p.sort)
  if (p.hideObscure) out.set('hideObscure', 'true')
  out.set('locale', p.locale)
  return out.toString()
}

export const libraryGamesInfiniteQuery = (scope: string, params: LibraryGamesParams) =>
  infiniteQueryOptions({
    queryKey: keys.library(scope, params),
    queryFn: ({ pageParam, signal }) =>
      get<LibraryPageData>(
        `/libraries/${encodeURIComponent(scope)}/games?${libraryGamesSearch(params)}&limit=${LIBRARY_PAGE_SIZE}&offset=${pageParam}`,
        signal,
      ),
    initialPageParam: 0,
    getNextPageParam: (last) => last.nextOffset ?? undefined,
    // Keep the wall while filters change, but never show one library under another's name.
    placeholderData: (previous, query) => (query?.queryKey[1] === scope ? previous : undefined),
    refetchOnWindowFocus: (query) => (query.state.data?.pages.length ?? 0) <= FOCUS_REFETCH_MAX_PAGES,
    staleTime: 60_000,
  })

export const recentQuery = (scope: string, hideObscure: boolean) =>
  queryOptions({
    queryKey: keys.recent(scope, hideObscure),
    queryFn: ({ signal }) =>
      get<RecentAddition[]>(
        `/libraries/${encodeURIComponent(scope)}/recent${hideObscure ? '?hideObscure=true' : ''}`,
        signal,
      ),
    placeholderData: (previous, query) => (query?.queryKey[1] === scope ? previous : undefined),
    staleTime: 60_000,
  })

export const gameQuery = (id: number, scope: string) =>
  queryOptions({
    queryKey: keys.game(id, scope),
    queryFn: ({ signal }) =>
      get<GameDetail>(`/games/${id}?scope=${encodeURIComponent(scope)}`, signal),
    staleTime: 5 * 60_000,
    retry: false,
  })

export const accountsQuery = queryOptions({
  queryKey: keys.accounts,
  queryFn: () => get<StoreAccount[]>('/accounts'),
  staleTime: 15_000,
})

export const inviteQuery = (token: string) =>
  queryOptions({
    queryKey: keys.invite(token),
    queryFn: () => get<InviteInfo>(`/invites/${encodeURIComponent(token)}`),
    retry: false,
  })

export const useMe = () => useQuery(meQuery)
export const useLibraries = () => useQuery(librariesQuery)
export const useLibraryGames = (scope: string, params: LibraryGamesParams, enabled: boolean) =>
  useInfiniteQuery({ ...libraryGamesInfiniteQuery(scope, params), enabled })
export const useRecent = (scope: string, hideObscure: boolean, enabled: boolean) =>
  useQuery({ ...recentQuery(scope, hideObscure), enabled })
export const useGameDetail = (id: number | null, scope: string) =>
  useQuery({ ...gameQuery(id ?? 0, scope), enabled: id !== null })

/** Polls while any account is syncing so the badge and spinner stay live. */
export const useAccounts = (enabled = true) =>
  useQuery({
    ...accountsQuery,
    enabled,
    refetchInterval: (q) => (q.state.data?.some((a) => a.syncing) ? 2500 : false),
  })

async function refreshMe(qc: QueryClient) {
  await qc.invalidateQueries({ queryKey: keys.me })
  await qc.fetchQuery({ ...meQuery, staleTime: 0 })
}

/** Query keys are shared across users, so discard the previous session first. */
export function replaceSession(qc: QueryClient, session: MeResponse | null) {
  qc.clear()
  setCsrfToken(session?.csrfToken ?? null)
  qc.setQueryData(keys.me, session)
}

export function useLogin() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (body: LoginBody) => post<MeResponse>('/auth/login', body, true),
    onSuccess: (session) => replaceSession(qc, session),
  })
}

export function useSetup() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (body: SetupBody) => post<MeResponse>('/setup', body, true),
    onSuccess: async (session) => {
      setCsrfToken(session.csrfToken)
      qc.setQueryData<SetupStatus>(keys.setup, (prev) => ({
        needsSetup: false,
        setupTokenRequired: false,
        oidc: prev?.oidc,
      }))
      await refreshMe(qc)
    },
  })
}

export function useCompleteOidcSetup() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (body: OidcCompleteSetupBody) => post<MeResponse>('/auth/oidc/complete-setup', body, true),
    onSuccess: async (session) => {
      setCsrfToken(session.csrfToken)
      qc.setQueryData<SetupStatus>(keys.setup, (prev) => ({
        needsSetup: false,
        setupTokenRequired: false,
        oidc: prev?.oidc,
      }))
      await refreshMe(qc)
    },
  })
}

export function useSignup(token: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (body: SignupBody) =>
      post<MeResponse>(`/invites/${encodeURIComponent(token)}/signup`, body, true),
    onSuccess: async (session) => {
      setCsrfToken(session.csrfToken)
      await refreshMe(qc)
    },
  })
}

export function useAcceptInvite(token: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: () =>
      post<{ group: { id: number; name: string } }>(`/invites/${encodeURIComponent(token)}/accept`),
    onSuccess: () => qc.invalidateQueries(),
  })
}

export function useLogout() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: () => post<void>('/auth/logout'),
    onSuccess: () => replaceSession(qc, null),
  })
}

export function useUpdateMe() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (body: UserPatch) => patch<{ user: User }>('/me', body),
    onSuccess: ({ user }) => {
      qc.setQueryData<MeResponse | null>(keys.me, (prev) => (prev ? { ...prev, user } : prev))
    },
  })
}

export function useSetHidden(gameId: number, scope: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (hidden: boolean) =>
      hidden ? put<void>(`/games/${gameId}/hidden`) : del<void>(`/games/${gameId}/hidden`),
    onMutate: async (hidden) => {
      const key = keys.game(gameId, scope)
      await qc.cancelQueries({ queryKey: key })
      const prev = qc.getQueryData<GameDetail>(key)
      if (prev) qc.setQueryData<GameDetail>(key, { ...prev, hiddenByMe: hidden })
      return { prev }
    },
    onError: (_err, _hidden, ctx) => {
      if (ctx?.prev) qc.setQueryData(keys.game(gameId, scope), ctx.prev)
    },
    onSettled: () => {
      void qc.invalidateQueries({ queryKey: ['library'] })
      void qc.invalidateQueries({ queryKey: ['recent'] })
      void qc.invalidateQueries({ queryKey: ['game', gameId] })
    },
  })
}

/** Whether a manual sync can start now: idle, connected and off cooldown. */
export function canSync(a: StoreAccount, now = Date.now()): boolean {
  return (
    !a.syncing &&
    a.status !== 'needs_reauth' &&
    (!a.manualSyncAvailableAt || Date.parse(a.manualSyncAvailableAt) <= now)
  )
}

/** Starts a manual sync for every account that is not on cooldown. */
export function useSyncAccounts() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: async (accounts: StoreAccount[]) => {
      const now = Date.now()
      const due = accounts.filter((a) => canSync(a, now))
      return Promise.allSettled(due.map((a) => post<void>(`/accounts/${a.id}/sync`)))
    },
    onSettled: () => qc.invalidateQueries({ queryKey: keys.accounts }),
  })
}
