// Store account actions: link flows, sync, unlink, Steam API key.
import { useMutation, useQueryClient, type QueryClient } from '@tanstack/react-query'
import { useEffect, useRef } from 'react'
import { ApiError, del, post, put } from './client'
import { keys, useAccounts } from './queries'
import type { LinkCompleteBody, LinkStart, Store, StoreAccount } from './types'

/** Account changes alter library contents, so every library view is refetched. */
export function invalidateLibraries(qc: QueryClient) {
  void qc.invalidateQueries({ queryKey: keys.libraries })
  void qc.invalidateQueries({ queryKey: ['library'] })
  void qc.invalidateQueries({ queryKey: ['recent'] })
  void qc.invalidateQueries({ queryKey: ['game'] })
  void qc.invalidateQueries({ queryKey: keys.giveaways })
}

/**
 * Refetches the libraries when an account finishes a sync, however it started.
 * An account counts as finished only once it is idle: new games get their
 * place in the library after `lastSuccessAt` is set.
 */
export function useRefreshAfterSync() {
  const qc = useQueryClient()
  const accounts = useAccounts().data
  const seen = useRef<Map<number, string | null> | null>(null)
  useEffect(() => {
    if (!accounts) return
    const before = seen.current
    const now = new Map(before)
    let finished = false
    for (const a of accounts) {
      // Not recorded: the page may have opened after the games were stored but
      // before they were matched, and must still refetch then.
      if (a.syncing) continue
      if (before && before.get(a.id) !== a.lastSuccessAt) finished = true
      now.set(a.id, a.lastSuccessAt)
    }
    seen.current = now
    if (finished) invalidateLibraries(qc)
  }, [accounts, qc])
}

/** Begins a link flow. Nothing is stored client-side; the flow id comes back to `useCompleteLink`. */
export function useStartLink() {
  return useMutation({
    mutationFn: (store: Store) => post<LinkStart>(`/accounts/link/${store}`),
  })
}

export function useCompleteLink() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ store, ...body }: LinkCompleteBody & { store: Store }) =>
      post<StoreAccount>(`/accounts/link/${store}/complete`, body),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: keys.accounts })
      invalidateLibraries(qc)
    },
  })
}

/** Manual sync for one account. Shows the syncing state at once and honours a 429 cooldown. */
export function useSyncAccount() {
  const qc = useQueryClient()
  const patchAccount = (id: number, patch: Partial<StoreAccount>) =>
    qc.setQueryData<StoreAccount[]>(keys.accounts, (prev) =>
      prev?.map((a) => (a.id === id ? { ...a, ...patch } : a)),
    )
  return useMutation({
    mutationFn: (id: number) => post<void>(`/accounts/${id}/sync`),
    onMutate: async (id) => {
      await qc.cancelQueries({ queryKey: keys.accounts })
      const prev = qc.getQueryData<StoreAccount[]>(keys.accounts)
      patchAccount(id, { syncing: true })
      return { prev }
    },
    onError: (err, id, ctx) => {
      if (ctx?.prev) qc.setQueryData(keys.accounts, ctx.prev)
      // 429 sync_cooldown carries the remaining seconds, so the countdown can start at once.
      if (err instanceof ApiError && err.code === 'sync_cooldown' && err.retryAfter) {
        patchAccount(id, {
          manualSyncAvailableAt: new Date(Date.now() + err.retryAfter * 1000).toISOString(),
        })
      }
    },
    onSettled: () => {
      void qc.invalidateQueries({ queryKey: keys.accounts })
      invalidateLibraries(qc)
    },
  })
}

export function useUnlinkAccount() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (id: number) => del<void>(`/accounts/${id}`),
    onSuccess: (_void, id) => {
      qc.setQueryData<StoreAccount[]>(keys.accounts, (prev) => prev?.filter((a) => a.id !== id))
      invalidateLibraries(qc)
    },
    onSettled: () => void qc.invalidateQueries({ queryKey: keys.accounts }),
  })
}

export function useSetSteamApiKey(id: number) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (apiKey: string) => put<StoreAccount>(`/accounts/${id}/steam-api-key`, { apiKey }),
    onSuccess: (account) => {
      qc.setQueryData<StoreAccount[]>(keys.accounts, (prev) =>
        prev?.map((a) => (a.id === account.id ? account : a)),
      )
      void qc.invalidateQueries({ queryKey: keys.accounts })
    },
  })
}

export function useRemoveSteamApiKey(id: number) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: () => del<StoreAccount>(`/accounts/${id}/steam-api-key`),
    onSuccess: (account) => {
      qc.setQueryData<StoreAccount[]>(keys.accounts, (prev) =>
        prev?.map((a) => (a.id === account.id ? account : a)),
      )
      void qc.invalidateQueries({ queryKey: keys.accounts })
    },
  })
}
