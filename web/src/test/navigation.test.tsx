import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryHistory, RouterProvider } from '@tanstack/react-router'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { StrictMode } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { GameArt } from '@/components/game/GameArt'
import { createAppRouter } from '@/router'
import { me, stubServer } from './server'

// The settings page: its code stays on the way until a test delivers it.
const settings = vi.hoisted(() => {
  const state = { requests: 0, deliver: () => {}, arrived: Promise.resolve() }
  return state
})
vi.mock('@/routes/settings', async () => {
  settings.requests++
  await settings.arrived
  return { SettingsRoute: () => <h1>settings page</h1> }
})
vi.mock('@/routes/groups', () => ({ GroupsRoute: () => <h1>groups page</h1>, GroupRoute: () => null }))

const personal = { scope: 'me', kind: 'personal', groupId: null, name: '', members: [] }

async function open(path: string, routes: Parameters<typeof stubServer>[0] = {}) {
  stubServer({
    ...routes,
    'GET /api/v1/auth/me': { json: { ...me, user: { ...me.user, avatarHue: 1, theme: 'light', locale: 'en', defaultGroupId: null } } },
    'GET /api/v1/libraries': { json: [personal] },
    'GET /api/v1/accounts': { json: [] },
    'GET /api/v1/group-requests': { json: [] },
    'GET /api/v1/auth/config': { json: { kratosPublicUrl: '/_auth', portalSettingsUrl: null, inviteSignup: true } },
    'GET /api/v1/giveaways?scope=me&mature=0': { json: { configured: false, updatedAt: null, refreshing: false, unownedCount: 0, giveaways: [], sources: [] } },
  })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const router = createAppRouter(client)
  router.update({ ...router.options, history: createMemoryHistory({ initialEntries: [path] }) })
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  )
  return router
}

describe('page changes on a slow link', () => {
  beforeEach(() => {
    settings.arrived = new Promise((ok) => { settings.deliver = ok })
  })

  it('fetches the code of other pages up front and replaces the old page while it is still on its way', async () => {
    const router = await open('/groups')
    await screen.findByRole('heading', { name: 'groups page' })
    await waitFor(() => expect(settings.requests).toBe(1))

    act(() => void router.navigate({ to: '/settings' }))
    await screen.findByRole('status', { name: 'Loading…' })
    expect(screen.queryByRole('heading', { name: 'groups page' })).toBeNull()

    settings.deliver()
    await screen.findByRole('heading', { name: 'settings page' })
    expect(screen.queryByRole('status', { name: 'Loading…' })).toBeNull()
  })
})

describe('searching while covers load', () => {
  const page = (id: number, title: string) => ({
    json: {
      summary: { ...personal, gameCount: 1, members: [{ userId: 1, displayName: 'Deniz', avatarHue: 1, gameCount: 1 }] },
      counts: { all: 1, mine: 1, missing: 0, everyone: 1 }, presentStores: ['steam'], obscureCount: 0, total: 2, filteredTotal: 1,
      games: [{
        id, title, sortTitle: title, coverUrl: `/img/${id}.jpg`, heroUrl: null, owners: [{ userId: 1, stores: ['steam'] }], mine: true, myStores: ['steam'],
        playtimeMinutes: null, lastPlayedAt: null, genres: [], releaseYear: null, summary: null, releaseDate: null, obscure: false,
      }],
      offset: 0, limit: 60, hasMore: false, nextOffset: null,
    },
  })
  const cover = () => document.querySelector('.wall img')

  it('stops the covers on screen until the results are there', async () => {
    vi.spyOn(HTMLImageElement.prototype, 'complete', 'get').mockReturnValue(false)
    let answer = () => {}
    await open('/l/me', {
      'GET /api/v1/libraries/me/recent': { json: [] },
      'GET /api/v1/libraries/me/games?locale=en&limit=60&offset=0': page(1, 'Portal'),
      'GET /api/v1/libraries/me/games?q=hades&locale=en&limit=60&offset=0': () => new Promise((ok) => { answer = () => ok(page(2, 'Hades')) }),
    })
    await screen.findByRole('button', { name: /Portal/ })
    await waitFor(() => expect(cover()).toHaveAttribute('src', '/img/1.jpg'))

    fireEvent.change(screen.getByRole('searchbox'), { target: { value: 'hades' } })
    await waitFor(() => expect(cover()).not.toHaveAttribute('src'))
    expect(screen.getByRole('button', { name: /Portal/ })).toBeVisible()

    answer()
    await screen.findByRole('button', { name: /Hades/ })
    await waitFor(() => expect(cover()).toHaveAttribute('src', '/img/2.jpg'))
  })
})

describe('artwork downloads', () => {
  const art = <GameArt gameId={1} title="Example" kind="hero" sources={['/img/a.jpg']} />
  const image = () => document.querySelector('img')!
  const loaded = (img: HTMLImageElement, value: boolean) => Object.defineProperty(img, 'complete', { value })

  it('stops an unfinished download when the image leaves the page', () => {
    const { unmount } = render(art)
    const img = image()
    loaded(img, false)
    unmount()
    expect(img).not.toHaveAttribute('src')
  })

  it('leaves a finished image alone', () => {
    const { unmount } = render(art)
    const img = image()
    loaded(img, true)
    unmount()
    expect(img).toHaveAttribute('src', '/img/a.jpg')
  })

  it('keeps loading under StrictMode, which detaches and re-attaches elements', () => {
    vi.spyOn(HTMLImageElement.prototype, 'complete', 'get').mockReturnValue(false)
    render(<StrictMode>{art}</StrictMode>)
    expect(image()).toHaveAttribute('src', '/img/a.jpg')
  })
})
