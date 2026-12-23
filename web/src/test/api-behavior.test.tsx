import { QueryClient, QueryClientProvider, useInfiniteQuery } from '@tanstack/react-query'
import { act, renderHook, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { useCreateGroup, useAddMember } from '@/api/groups'
import { useCompleteLink, useRefreshAfterSync, useSyncAccount } from '@/api/accounts'
import { useCreateAdminInvite, useUpdateAdminSettings } from '@/api/admin'
import { libraryGamesInfiniteQuery } from '@/api/queries'
import { ApiError } from '@/api/client'
import { keys, useAccounts } from '@/api/queries'
import type { StoreAccount } from '@/api/types'
import { stubServer } from './server'

function setup<T>(hook: () => T) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  const wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>
  return { client, ...renderHook(hook, { wrapper }) }
}

describe('library pagination', () => {
  it('uses the next offset returned by the first page and carries filters', async () => {
    const server = stubServer({
      'GET /api/v1/libraries/group-4/games?own=mine&stores=steam&owners=8&q=zelda&sort=recent&locale=tr&limit=60&offset=0': { json: { games: [], nextOffset: 60 } },
      'GET /api/v1/libraries/group-4/games?own=mine&stores=steam&owners=8&q=zelda&sort=recent&locale=tr&limit=60&offset=60': { json: { games: [], nextOffset: null } },
    })
    const { result } = setup(() => useInfiniteQuery(libraryGamesInfiniteQuery('group-4', { own: 'mine', stores: ['steam'], owners: [8], q: 'zelda', sort: 'recent', hideObscure: false, locale: 'tr' })))
    await waitFor(() => expect(result.current.isSuccess).toBe(true))
    expect(result.current.hasNextPage).toBe(true)
    await result.current.fetchNextPage()
    expect(server.calls.map((call) => call.path)).toEqual([
      '/api/v1/libraries/group-4/games?own=mine&stores=steam&owners=8&q=zelda&sort=recent&locale=tr&limit=60&offset=0',
      '/api/v1/libraries/group-4/games?own=mine&stores=steam&owners=8&q=zelda&sort=recent&locale=tr&limit=60&offset=60',
    ])
    await waitFor(() => expect(result.current.hasNextPage).toBe(false))
  })
})

describe('refresh after a sync', () => {
  const account = (patch: Partial<StoreAccount>) => ({ id: 9, syncing: false, lastSuccessAt: null, ...patch }) as StoreAccount
  const stale = ['library', 'me'] as const

  async function start(accounts: StoreAccount[]) {
    stubServer({ 'GET /api/v1/accounts': { json: accounts } })
    const { client, result } = setup(() => {
      useRefreshAfterSync()
      return useAccounts().data
    })
    client.setQueryData(stale, 'games')
    // The query client notifies on a timer. Without waiting for each report to
    // be rendered, the hook would see only the last one.
    const rendered = (next: StoreAccount[]) => waitFor(() => expect(result.current).toEqual(next))
    await rendered(accounts)
    const refreshed = () => client.getQueryState(stale)!.isInvalidated
    const report = async (next: StoreAccount[]) => {
      act(() => { client.setQueryData(keys.accounts, next) })
      await rendered(next)
    }
    return { refreshed, report }
  }

  it('refetches the libraries when the account is idle again, not when its games are only stored', async () => {
    const { refreshed, report } = await start([account({ lastSuccessAt: 'before' })])
    await report([account({ syncing: true, lastSuccessAt: 'before' })])
    await report([account({ syncing: true, lastSuccessAt: 'after' })]) // still matching the new games
    expect(refreshed()).toBe(false)
    await report([account({ lastSuccessAt: 'after' })])
    expect(refreshed()).toBe(true)
  })

  it('notices the end of a sync that was matching its games when the page opened', async () => {
    const { refreshed, report } = await start([account({ syncing: true, lastSuccessAt: 'new' })])
    expect(refreshed()).toBe(false)
    await report([account({ lastSuccessAt: 'new' })])
    expect(refreshed()).toBe(true)
  })

  it('leaves the libraries alone when nothing new was synced', async () => {
    const { refreshed, report } = await start([account({ lastSuccessAt: 'before' })])
    await report([account({ syncing: true, lastSuccessAt: 'before' })])
    await report([account({ status: 'error', lastSuccessAt: 'before' })])
    expect(refreshed()).toBe(false)
  })
})

describe('account polling', () => {
  afterEach(() => vi.useRealTimers())

  it('finds a sync the server started and follows it to its end', async () => {
    vi.useFakeTimers()
    const at = (syncing: boolean, lastSuccessAt: string) => ({ json: [{ id: 9, syncing, lastSuccessAt }] })
    const server = stubServer({ 'GET /api/v1/accounts': [at(false, 'before'), at(true, 'before'), at(false, 'after')] })
    const { client } = setup(() => useRefreshAfterSync())
    client.setQueryData(['library', 'me'], 'games')
    const pass = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms))
    await pass(100)
    expect(server.calls).toHaveLength(1)
    await pass(60_000)
    expect(server.calls).toHaveLength(2)
    expect(client.getQueryState(['library', 'me'])!.isInvalidated).toBe(false)
    await pass(3_000)
    expect(server.calls).toHaveLength(3)
    expect(client.getQueryState(['library', 'me'])!.isInvalidated).toBe(true)
  })
})

describe('API mutations', () => {
  it('sends group creation and member requests with their intended methods and bodies', async () => {
    const server = stubServer({
      'POST /api/v1/groups': { json: { group: { id: 2, name: 'Friday' } } },
      'POST /api/v1/groups/2/members': { status: 202, json: { status: 'sent' } },
      'GET /api/v1/auth/me': { status: 401, json: { error: { code: 'unauthenticated', message: '' } } },
    })
    const create = setup(() => useCreateGroup())
    await create.result.current.mutateAsync('Friday')
    await waitFor(() => expect(server.sent('POST /api/v1/groups').body).toEqual({ name: 'Friday' }))
    const add = setup(() => useAddMember(2))
    await add.result.current.mutateAsync('deniz')
    expect(server.sent('POST /api/v1/groups/2/members').body).toEqual({ username: 'deniz' })
  })

  it('sends the link completion body and invalidates account/library caches', async () => {
    const server = stubServer({ 'POST /api/v1/accounts/link/gog/complete': { json: { id: 3 } } })
    const { client, result } = setup(() => useCompleteLink())
    const key = ['libraries', 'old'] as const
    client.setQueryData(key, ['cached'])
    const invalidated: unknown[][] = []
    const off = client.getQueryCache().subscribe((event) => { if (event.type === 'updated' && event.action.type === 'invalidate') invalidated.push(event.query.queryKey) })
    await result.current.mutateAsync({ store: 'gog', flowId: 'flow-3', input: 'code-value' })
    expect(server.sent('POST /api/v1/accounts/link/gog/complete').body).toEqual({ flowId: 'flow-3', input: 'code-value' })
    expect(invalidated.some((key) => JSON.stringify(key).startsWith('["libraries"'))).toBe(true)
    off()
  })

  it('rolls back optimistic syncing state, stores cooldown, and propagates server errors', async () => {
    const server = stubServer({ 'POST /api/v1/accounts/9/sync': { status: 429, headers: { 'Retry-After': '240' }, json: { error: { code: 'sync_cooldown', message: 'safe' } } } })
    const { client, result } = setup(() => useSyncAccount())
    const account = { id: 9, store: 'steam', displayName: 'Player', status: 'ok', statusCode: null, lastError: null, lastSyncAt: null, lastSuccessAt: null, syncing: false, itemCount: 1, manualSyncAvailableAt: null, hasOwnApiKey: false }
    client.setQueryData(keys.accounts, [account])
    await expect(result.current.mutateAsync(9)).rejects.toBeInstanceOf(ApiError)
    await waitFor(() => expect(client.getQueryData<StoreAccount[]>(keys.accounts)?.[0]?.manualSyncAvailableAt).toBeTruthy())
    expect(client.getQueryData<StoreAccount[]>(keys.accounts)?.[0]?.syncing).toBe(false)
    expect(server.sent('POST /api/v1/accounts/9/sync').method).toBe('POST')
  })

  it('posts admin invite and settings payloads', async () => {
    const server = stubServer({
      'POST /api/v1/admin/invites': { json: { url: 'https://example.com/invite', invite: { id: 4 } } },
      'PATCH /api/v1/admin/settings': { json: {} },
    })
    const invite = setup(() => useCreateAdminInvite())
    await invite.result.current.mutateAsync({ maxUses: 2, expiresInHours: 24 })
    const setting = setup(() => useUpdateAdminSettings())
    await setting.result.current.mutateAsync({ 'sync.interval': '12h', 'steam.api_key': null })
    expect(server.sent('POST /api/v1/admin/invites').body).toEqual({ maxUses: 2, expiresInHours: 24 })
    expect(server.sent('PATCH /api/v1/admin/settings').body).toEqual({ 'sync.interval': '12h', 'steam.api_key': null })
  })
})
