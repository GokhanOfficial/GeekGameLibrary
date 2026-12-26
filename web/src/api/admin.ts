// Admin endpoints (users, instance invites, runtime settings, sync overview).
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { invalidateLibraries } from './accounts'
import { del, get, patch, post } from './client'
import { keys } from './queries'
import type {
  AdminGame,
  AdminSettings,
  AdminSplitResult,
  AdminSyncAccount,
  AdminUser,
  AdminUserPatch,
  Invite,
  InviteCreateBody,
  InviteCreated,
  InviteKindFilter,
  SettingValue,
} from './types'

export const useAdminUsers = () =>
  useQuery({
    queryKey: keys.adminUsers,
    queryFn: async () => (await get<{ users: AdminUser[] }>('/admin/users')).users,
  })

export function useUpdateAdminUser() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ id, ...body }: AdminUserPatch & { id: number }) =>
      patch<{ user: AdminUser }>(`/admin/users/${id}`, body),
    // Optimistic: the toggle flips at once and snaps back if the server refuses (e.g. last admin).
    onMutate: async ({ id, ...body }) => {
      await qc.cancelQueries({ queryKey: keys.adminUsers })
      const prev = qc.getQueryData<AdminUser[]>(keys.adminUsers)
      qc.setQueryData<AdminUser[]>(keys.adminUsers, (list) =>
        list?.map((u) =>
          u.id === id
            ? {
                ...u,
                ...(body.disabled !== undefined ? { disabled: body.disabled } : {}),
              }
            : u,
        ),
      )
      return { prev }
    },
    onError: (_err, _vars, ctx) => {
      if (ctx?.prev) qc.setQueryData(keys.adminUsers, ctx.prev)
    },
    onSettled: () => {
      void qc.invalidateQueries({ queryKey: keys.adminUsers })
      void qc.invalidateQueries({ queryKey: keys.adminSync })
    },
  })
}

export function useDeleteAdminUser() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (id: number) => del<void>(`/admin/users/${id}`),
    onSuccess: (_void, id) => {
      qc.setQueryData<AdminUser[]>(keys.adminUsers, (prev) => prev?.filter((u) => u.id !== id))
      // Groups they owned moved or vanished.
      void qc.invalidateQueries({ queryKey: keys.groups })
      void qc.invalidateQueries({ queryKey: keys.libraries })
      void qc.invalidateQueries({ queryKey: keys.adminSync })
    },
    onSettled: () => void qc.invalidateQueries({ queryKey: keys.adminUsers }),
  })
}

export const useAdminInvites = (kind: InviteKindFilter = 'instance', enabled = true) =>
  useQuery({
    queryKey: [...keys.adminInvites, kind],
    queryFn: async () =>
      (await get<{ invites: Invite[] }>(`/admin/invites?kind=${kind}`)).invites,
    enabled,
  })

export function useCreateAdminInvite() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (body: InviteCreateBody) => post<InviteCreated>('/admin/invites', body),
    onSuccess: () => void qc.invalidateQueries({ queryKey: keys.adminInvites }),
  })
}

export function useRevokeAdminInvite() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (id: number) => del<void>(`/admin/invites/${id}`),
    onSuccess: () => void qc.invalidateQueries({ queryKey: keys.adminInvites }),
  })
}

export const useAdminSettings = () =>
  useQuery({
    queryKey: keys.adminSettings,
    queryFn: () => get<AdminSettings>('/admin/settings'),
  })

/** `null` resets a key to its default. */
export function useUpdateAdminSettings() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (changes: Record<string, SettingValue>) => patch<unknown>('/admin/settings', changes),
    onSuccess: () => void qc.invalidateQueries({ queryKey: keys.adminSettings }),
  })
}

export function useRefreshAdminBanners() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: () => post<{ queued: number; steamgriddbEnabled: boolean }>('/admin/banners/refresh'),
    onSuccess: () => invalidateLibraries(qc),
  })
}

export const useAdminSync = () =>
  useQuery({
    queryKey: keys.adminSync,
    queryFn: () => get<AdminSyncAccount[]>('/admin/sync'),
    refetchInterval: (q) => (q.state.data?.some((a) => a.syncing) ? 3000 : 30_000),
  })

/** Canonical games with their products. An empty query lists games alphabetically. */
export const useAdminGames = (q: string) =>
  useQuery({
    queryKey: [...keys.adminGames, q],
    queryFn: async ({ signal }) =>
      (await get<{ games: AdminGame[] }>(`/admin/games?limit=40&q=${encodeURIComponent(q)}`, signal)).games,
    placeholderData: (prev) => prev,
  })

/** Moves every product of the source games into the target and deletes the sources. */
export function useMergeGames() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (body: { targetId: number; sourceIds: number[] }) => post<{ game: AdminGame }>('/admin/games/merge', body),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: keys.adminGames })
      // Libraries show the merged game.
      invalidateLibraries(qc)
    },
  })
}

/** Moves one product into its own game and locks it. */
export function useSplitProduct() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (productId: number) => post<AdminSplitResult>(`/admin/products/${productId}/split`),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: keys.adminGames })
      invalidateLibraries(qc)
    },
  })
}
