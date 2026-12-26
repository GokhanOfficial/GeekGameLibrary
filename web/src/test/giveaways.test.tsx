import { focusManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryHistory, createRootRoute, createRouter, RouterProvider } from '@tanstack/react-router'
import { act, cleanup, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Giveaway, GiveawaysData } from '@/api/types'
import { FreePage } from '@/components/free/FreePage'
import { FreeTeaser } from '@/components/free/FreeTeaser'
import { FreeRailLink } from '@/components/shell/FreeRailLink'
import { giveawaysFreshMs, isOfferLate } from '@/lib/giveaways'
import { me, stubServer } from './server'

vi.mock('@/components/shell/TopBar', () => ({ TopBar: () => null }))

const LIST = 'GET /api/v1/giveaways?scope=me&mature=0'
const SWITCH = Date.UTC(2026, 0, 2, 16)
const LATE = /still waiting for Epic's next free game/
const MINUTE = 60_000

const game = (id: number, title: string, from: number): Giveaway => ({
  id, source: 'epic', redeemStore: 'epic', requires: null, title,
  shop: { id: null, name: 'Epic Games Store', store: 'epic' },
  url: 'https://example.com/claim', detailsUrl: 'https://example.com/claim', mature: false,
  publishedAt: from / 1000, expiresAt: from / 1000 + 86_400, note: null,
  games: [{ itadId: null, title, type: 'game', drmFree: false, boxart: null, banner: null, gameId: null, ownedByMe: false, owners: [] }],
})
const answer = (giveaways: Giveaway[], nextSwitchAt: number | null, patch: Partial<GiveawaysData> = {}): GiveawaysData => ({
  configured: true, updatedAt: SWITCH / 1000 - 600, refreshing: false, unownedCount: giveaways.length, giveaways,
  sources: [{ id: 'epic', enabled: true, updatedAt: SWITCH / 1000 - 600, ok: true, nextSwitchAt: nextSwitchAt && nextSwitchAt / 1000 }],
  ...patch,
})
const before = answer([game(1, 'Old Game', SWITCH - 86_400_000)], SWITCH)
const waiting = answer([], SWITCH)
const after = answer([game(2, 'New Game', SWITCH), game(3, 'Second Game', SWITCH)], SWITCH + 86_400_000)

const advance = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms))

/** The page with the rail link and the teaser, which share its query. */
async function open(server: () => GiveawaysData) {
  const stub = stubServer({
    'GET /api/v1/auth/me': { json: { ...me, user: { ...me.user, avatarHue: 1, theme: 'light', locale: 'en', defaultGroupId: null } } },
    'GET /api/v1/libraries': { json: [{ scope: 'me', kind: 'personal', groupId: null, name: '', members: [] }] },
    'GET /api/v1/accounts': { json: [] },
    [LIST]: () => ({ json: server() }),
  })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 30_000 } } })
  const root = createRootRoute({ component: () => <><FreeRailLink /><FreeTeaser userId={1} /><FreePage /></> })
  const router = createRouter({ routeTree: root, history: createMemoryHistory({ initialEntries: ['/'] }) })
  render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>)
  await advance(100)
  return { requests: () => stub.count(LIST) }
}

const card = (title: string) => screen.queryByRole('heading', { name: title })

describe('free games across a switch', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    vi.setSystemTime(SWITCH - 2 * MINUTE)
  })
  afterEach(() => {
    cleanup()
    focusManager.setFocused(undefined)
    vi.useRealTimers()
  })

  it('replaces the game on an open page, in the teaser and in the badge', async () => {
    const page = await open(() => (Date.now() < SWITCH ? before : after))
    expect(card('Old Game')).toBeInTheDocument()
    expect(screen.getByText(/1 free game is waiting/)).toBeInTheDocument()

    await advance(2 * MINUTE + 11_000)
    expect(card('New Game')).toBeInTheDocument()
    expect(card('Old Game')).toBeNull()
    expect(screen.getByText(/2 free games are waiting/)).toBeInTheDocument()
    expect(screen.getByRole('link', { name: /Free games.*2/ })).toBeInTheDocument()
    expect(page.requests()).toBe(2)
  })

  it('says that the next game is awaited and shows it once it is there', async () => {
    const published = SWITCH + 13 * MINUTE
    await open(() => (Date.now() < SWITCH ? before : Date.now() < published ? waiting : after))
    expect(screen.queryByText(LATE)).toBeNull()

    await advance(3 * MINUTE)
    expect(screen.getByText(LATE)).toBeInTheDocument()
    expect(card('Old Game')).toBeNull()

    await advance(12 * MINUTE + 31_000)
    expect(card('New Game')).toBeInTheDocument()
    expect(screen.queryByText(LATE)).toBeNull()
  })

  it('shows the waiting notice as soon as the switch passes without waiting for the 30s tick', async () => {
    vi.setSystemTime(SWITCH - 11_000)
    await open(() => (Date.now() < SWITCH ? before : waiting))
    expect(card('Old Game')).toBeInTheDocument()
    expect(screen.queryByText(LATE)).toBeNull()

    // Right after the switch (and still ~19s before the 30s interval tick):
    // expired card is gone and the waiting notice is already shown instead of generic empty text.
    await advance(11_050)
    expect(card('Old Game')).toBeNull()
    expect(screen.getByText(LATE)).toBeInTheDocument()
  })

  it('catches up when the tab is shown again', async () => {
    const page = await open(() => (Date.now() < SWITCH ? before : after))
    act(() => focusManager.setFocused(false))
    await advance(10 * MINUTE)
    expect(page.requests()).toBe(1)

    act(() => focusManager.setFocused(true))
    await advance(100)
    expect(card('New Game')).toBeInTheDocument()
  })

  it('picks up a refresh that opening the page started', async () => {
    let calls = 0
    await open(() => (calls++ === 0 ? { ...before, refreshing: true } : after))
    await advance(5_100)
    expect(card('New Game')).toBeInTheDocument()
  })
})

describe('giveaway freshness', () => {
  it('follows the next change', () => {
    expect(giveawaysFreshMs(before, SWITCH - 2 * MINUTE)).toBe(2 * MINUTE + 10_000)
    expect(giveawaysFreshMs(before, SWITCH - 60 * MINUTE)).toBe(5 * MINUTE)
    expect(giveawaysFreshMs(answer(before.giveaways, null), SWITCH - MINUTE)).toBe(MINUTE + 10_000)
    expect(giveawaysFreshMs(waiting, SWITCH)).toBe(30_000)
    expect(giveawaysFreshMs({ ...waiting, refreshing: true }, SWITCH)).toBe(5_000)
    expect(giveawaysFreshMs(answer([], null), SWITCH)).toBe(5 * MINUTE)
  })

  it('knows when an offer is late', () => {
    expect(isOfferLate(before, SWITCH - 1)).toBe(false)
    expect(isOfferLate(before, SWITCH)).toBe(true)
    expect(isOfferLate(answer([], null), SWITCH)).toBe(false)
  })
})
