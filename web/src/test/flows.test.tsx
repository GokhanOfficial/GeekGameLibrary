import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from '@tanstack/react-router'
import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { ReactNode } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { useCreateGroupInvite, useGroupInvites, useRevokeGroupInvite } from '@/api/groups'
import { keys } from '@/api/queries'
import type { GameCard, Giveaway, GiveawayGame, Group, Invite, LibraryPageData, User } from '@/api/types'
import { LinkWizard } from '@/components/accounts/LinkWizard'
import { GiveawayCard } from '@/components/free/GiveawayCard'
import { MembersSection } from '@/components/groups/MembersSection'
import { InvitesPanel } from '@/components/invites/InvitesPanel'
import { LibraryPage } from '@/components/library/LibraryPage'
import { SessionBanner } from '@/components/shell/SessionBanner'
import { ToastProvider } from '@/components/ui/toast'
import i18n from '@/i18n'
import { parseSearch, stringifySearch, validateLibrarySearch } from '@/lib/search'
import { setSessionState } from '@/lib/session-state'
import { me, stubServer } from './server'

const t = i18n.t.bind(i18n)
const failure = (status: number, code: string) => ({ status, json: { error: { code, message: 'raw server text' } } })

const newClient = () => new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })

function show(ui: ReactNode, client = newClient()) {
  render(
    <QueryClientProvider client={client}>
      <ToastProvider>{ui}</ToastProvider>
    </QueryClientProvider>,
  )
  return { client, user: userEvent.setup({ delay: null }) }
}

/** Shows a page at /l/$scope inside a router that also knows "/" and "/login". */
function showRouted(ui: ReactNode, path: string, client: QueryClient) {
  const root = createRootRoute()
  const at = (p: string, component: () => ReactNode) => createRoute({ getParentRoute: () => root, path: p, component })
  const router = createRouter({
    routeTree: root.addChildren([
      createRoute({ getParentRoute: () => root, path: '/l/$scope', validateSearch: validateLibrarySearch, component: () => ui }),
      at('/', () => 'home'),
      at('/login', () => 'login page'),
    ]),
    history: createMemoryHistory({ initialEntries: [path] }),
    parseSearch,
    stringifySearch,
  })
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  )
  return { router, user: userEvent.setup({ delay: null }) }
}

describe('link wizard', () => {
  const START = 'POST /api/v1/accounts/link/gog'
  const COMPLETE = 'POST /api/v1/accounts/link/gog/complete'
  const started = { json: { mode: 'paste', url: 'https://store.example.com/sign-in', flowId: 'flow-1', pasteHint: 'gog.redirect_url' } }

  async function toPasteStep(user: ReturnType<typeof userEvent.setup>) {
    await user.click(screen.getByRole('button', { name: t('accounts.link.begin') }))
    const signIn = await screen.findByRole('link', { name: new RegExp(t('accounts.link.open.button', { store: 'GOG' })) })
    expect(signIn).toHaveAttribute('href', 'https://store.example.com/sign-in')
    expect(signIn).toHaveAttribute('rel', 'noopener noreferrer')
    await user.click(screen.getByRole('button', { name: t('accounts.link.open.nextSkip') }))
    await user.click(screen.getByRole('button', { name: t('accounts.link.copy.next') }))
    return screen.findByRole('textbox')
  }
  const submit = () => screen.getByRole('button', { name: t('accounts.link.submit') })

  it('links after a wrong paste, which it explains without losing the flow', async () => {
    const server = stubServer({
      [START]: started,
      [COMPLETE]: [failure(400, 'invalid_input'), { json: { id: 7, store: 'gog', displayName: 'Deniz on GOG' } }],
    })
    const onClose = vi.fn()
    const { user } = show(<LinkWizard store="gog" onClose={onClose} />)
    const box = await toPasteStep(user)
    expect(submit()).toBeDisabled()

    await user.type(box, 'nonsense')
    await user.click(submit())
    expect(await screen.findByText(t('accounts.link.hint.gog.redirect_url.invalid'))).toBeVisible()
    expect(screen.queryByText('raw server text')).toBeNull()

    await user.clear(box)
    await user.click(box)
    await user.paste('  https://store.example.com/done?code=abc  ')
    await user.click(submit())
    expect(await screen.findByText(t('accounts.link.done.title', { name: 'Deniz on GOG' }))).toBeVisible()
    expect(server.sent(COMPLETE, 1).body).toEqual({ flowId: 'flow-1', input: 'https://store.example.com/done?code=abc' })
    await user.click(screen.getByRole('button', { name: t('common.done') }))
    expect(onClose).toHaveBeenCalledOnce()
  })

  it('starts a new flow when the old one expired', async () => {
    const server = stubServer({
      [START]: [started, { json: { ...started.json, flowId: 'flow-2' } }],
      [COMPLETE]: [failure(410, 'link_expired'), { json: { id: 7, store: 'gog', displayName: 'Deniz' } }],
    })
    const { user } = show(<LinkWizard store="gog" onClose={vi.fn()} />)
    await user.type(await toPasteStep(user), 'code')
    await user.click(submit())
    await user.click(await screen.findByRole('button', { name: t('accounts.link.startOver') }))

    const box = await toPasteStep(user)
    expect(box).toHaveValue('')
    expect(screen.queryByRole('alert')).toBeNull()
    await user.type(box, 'code-2')
    await user.click(submit())
    await screen.findByText(t('accounts.link.done.title', { name: 'Deniz' }))
    expect(server.sent(COMPLETE, 1).body).toEqual({ flowId: 'flow-2', input: 'code-2' })
  })

  it('stays on the first step when the flow cannot start', async () => {
    stubServer({ [START]: failure(502, 'store_unavailable') })
    const { user } = show(<LinkWizard store="gog" onClose={vi.fn()} />)
    await user.click(screen.getByRole('button', { name: t('accounts.link.begin') }))
    expect(await screen.findByRole('alert')).not.toHaveTextContent(/^$/)
    expect(screen.getByRole('button', { name: t('accounts.link.begin') })).toBeEnabled()
  })
})

describe('group members', () => {
  const member = (userId: number, displayName: string, role: 'owner' | 'member') => ({
    userId, displayName, role, avatarHue: 10, joinedAt: `2026-01-0${userId}T00:00:00Z`,
  })
  const group = (role: 'owner' | 'member'): Group => ({
    id: 4, name: 'Friday', role, memberCount: 3, createdAt: '2026-01-01T00:00:00Z', joinedAt: '2026-01-01T00:00:00Z',
    members: [member(3, 'Ada', 'member'), member(2, 'Bora', 'member'), member(1, 'Deniz', 'owner')],
  })
  const removeAda = { name: new RegExp(`${t('groups.members.remove')}\\s*Ada`) }

  it('shows members the list without owner actions', () => {
    show(<MembersSection group={group('member')} meId={2} />)
    const rows = screen.getAllByRole('listitem').map((row) => within(row).getByText(/Ada|Bora|Deniz/).textContent)
    expect(rows).toEqual(['Deniz', 'Bora', 'Ada']) // owner first, then by joining date
    expect(screen.queryAllByRole('button')).toHaveLength(0)
  })

  it('removes a member only after confirmation and keeps the dialog when that fails', async () => {
    const DELETE = 'DELETE /api/v1/groups/4/members/3'
    const server = stubServer({ [DELETE]: [failure(500, 'internal'), { status: 204 }] })
    const { client, user } = show(<MembersSection group={group('owner')} meId={1} />)
    client.setQueryData(['library', 'group-4'], 'cached')

    await user.click(screen.getByRole('button', removeAda))
    const dialog = await screen.findByRole('alertdialog')
    expect(server.calls).toHaveLength(0)
    const confirm = within(dialog).getByRole('button', { name: t('groups.members.remove') })
    await user.click(confirm)
    expect(await within(dialog).findByRole('alert')).toBeVisible()
    expect(client.getQueryState(['library', 'group-4'])?.isInvalidated).toBe(false)

    await user.click(confirm)
    await waitFor(() => expect(dialog).not.toBeInTheDocument())
    expect(server.count(DELETE)).toBe(2)
    expect(client.getQueryState(['library', 'group-4'])?.isInvalidated).toBe(true)
  })

  it('says a request was sent, not that someone was added (D29)', async () => {
    const server = stubServer({ 'POST /api/v1/groups/4/members': { status: 202, json: { status: 'sent' } } })
    const { user } = show(<MembersSection group={group('owner')} meId={1} />)
    const box = screen.getByRole('textbox')
    await user.type(box, '  cem {Enter}')
    expect(await screen.findByText(t('groups.members.invited'))).toBeVisible()
    expect(server.calls[0]!.body).toEqual({ username: 'cem' })
    expect(box).toHaveValue('')
    expect(screen.queryByText('cem')).toBeNull()
  })
})

describe('invite links', () => {
  const invite = (id: number, status: Invite['status']): Invite => ({
    id, status, maxUses: 5, useCount: 1, expiresAt: '2030-01-08T00:00:00Z', revokedAt: null, createdAt: '2030-01-01T00:00:00Z',
    createdBy: 'Deniz', kind: 'group', groupId: 4, groupName: 'Friday',
  })
  function Panel() {
    const list = useGroupInvites(4, true)
    return (
      <InvitesPanel
        scope="group" invites={list.data} loading={list.isPending} error={list.error}
        create={useCreateGroupInvite(4)} revoke={useRevokeGroupInvite(4)} defaultUses={5}
      />
    )
  }
  const LIST = 'GET /api/v1/groups/4/invites'
  const CREATE = 'POST /api/v1/groups/4/invites'

  it('rejects a bad number of uses locally and shows a new link exactly once', async () => {
    const url = 'https://games.example.com/invite/token'
    const server = stubServer({ [LIST]: { json: { invites: [] } }, [CREATE]: { status: 201, json: { url, invite: invite(1, 'active') } } })
    const { user } = show(<Panel />)
    expect(await screen.findByText(t('invites.none'))).toBeVisible()
    const uses = screen.getByRole('spinbutton')
    const create = screen.getByRole('button', { name: t('invites.create') })
    for (const bad of ['0', '51', '1.5']) {
      await user.clear(uses)
      await user.type(uses, bad)
      await user.click(create)
      expect(screen.getByText(t('invites.usesRange'))).toBeVisible()
    }
    expect(server.count(CREATE)).toBe(0)

    await user.clear(uses)
    await user.type(uses, '50')
    await user.click(create)
    expect(await screen.findByDisplayValue(url)).toBeVisible()
    expect(server.sent(CREATE).body).toEqual({ maxUses: 50, expiresInHours: 168 })
    await user.click(screen.getByRole('button', { name: t('invites.reveal.done') }))
    expect(screen.queryByDisplayValue(url)).toBeNull()
  })

  it('offers revoking for active links only and refreshes the list', async () => {
    const server = stubServer({
      [LIST]: [{ json: { invites: [invite(1, 'active'), invite(2, 'used'), invite(3, 'revoked')] } }, { json: { invites: [invite(1, 'revoked')] } }],
      'DELETE /api/v1/groups/4/invites/1': { status: 204 },
    })
    const { user } = show(<Panel />)
    await user.click(await screen.findByRole('button', { name: t('invites.revoke') })) // fails if there are several
    const dialog = await screen.findByRole('alertdialog')
    await user.click(within(dialog).getByRole('button', { name: t('invites.revoke') }))
    await waitFor(() => expect(server.count(LIST)).toBe(2))
    expect(server.count('DELETE /api/v1/groups/4/invites/1')).toBe(1)
    await waitFor(() => expect(screen.queryByRole('button', { name: t('invites.revoke') })).toBeNull())
  })

  it('does not present a failed load as an empty list', async () => {
    stubServer({ [LIST]: failure(500, 'internal') })
    show(<Panel />)
    expect(await screen.findByText(t('invites.loadError'))).toBeVisible()
    expect(screen.queryByText(t('invites.none'))).toBeNull()
  })
})

describe('giveaway card', () => {
  const game = (patch: Partial<GiveawayGame> = {}): GiveawayGame => ({
    itadId: null, title: 'Example Game', type: null, drmFree: false, boxart: null, banner: null, gameId: 1, ownedByMe: false, owners: [], ...patch,
  })
  const giveaway = (games: GiveawayGame[]): Giveaway => ({
    id: 1, source: 'itad', redeemStore: 'epic', requires: null, title: 'Example Game', shop: { id: 16, name: 'Epic Games Store', store: 'epic' },
    url: 'https://example.com/claim?x=%2f&ref=ITAD&x=A+B', detailsUrl: 'https://example.com/d', mature: false, publishedAt: 10, expiresAt: null, note: null, games,
  })
  const owner = (userId: number, displayName: string) => ({ userId, displayName, avatarHue: 1 })
  const card = (g: Giveaway, onClaim = vi.fn(), pending = false) => {
    const { user } = show(<GiveawayCard giveaway={g} meId={1} group ownersPending={pending} now={0} onClaim={onClaim} />)
    return { user, onClaim, link: screen.getByRole('link') }
  }

  it('keeps the claim URL unchanged and reports the claim (D32)', async () => {
    const { user, onClaim, link } = card(giveaway([game({ owners: [owner(1, 'Deniz'), owner(2, 'Ada')] })]))
    link.addEventListener('click', (e) => e.preventDefault()) // jsdom cannot navigate
    expect(link.getAttribute('href')).toBe('https://example.com/claim?x=%2f&ref=ITAD&x=A+B')
    expect(screen.getByText(t('free.own.one', { name: 'Ada' }))).toBeVisible() // I am not listed among "others"
    await user.click(link)
    expect(onClaim).toHaveBeenCalledOnce()
  })

  it('does not count opening an owned giveaway as a claim', async () => {
    const { user, onClaim, link } = card(giveaway([game({ ownedByMe: true })]))
    link.addEventListener('click', (e) => e.preventDefault())
    expect(screen.getByText(t('free.own.mine'))).toBeVisible()
    await user.click(link)
    expect(onClaim).not.toHaveBeenCalled()
  })

  it('counts a bundle as owned only when every game is', () => {
    card(giveaway([game({ ownedByMe: true }), game({ title: 'Second', gameId: 2 })]))
    expect(screen.getByText(t('free.own.partial', { owned: 1, total: 2 }))).toBeVisible()
  })

  it('does not show the owners of another group while they load', () => {
    card(giveaway([game({ owners: [owner(2, 'Ada')] })]), vi.fn(), true)
    expect(screen.queryByText(/Ada/)).toBeNull()
  })
})

describe('session banner', () => {
  afterEach(() => act(() => setSessionState('ok')))

  it('keeps the page and offers signing in again with a way back', async () => {
    showRouted(<><SessionBanner /><p>open page</p></>, '/l/me?q=zelda', newClient())
    expect(await screen.findByText('open page')).toBeVisible()
    expect(screen.queryByRole('alert')).toBeNull()
    act(() => setSessionState('ended'))
    expect(screen.getByText('open page')).toBeVisible()
    const link = within(screen.getByRole('alert')).getByRole('link')
    expect(new URL(link.getAttribute('href')!, 'https://games.example.com').searchParams.get('redirect')).toBe('/l/me?q=zelda')
  })

  it('disappears when the server answers again', async () => {
    stubServer({ 'GET /api/v1/auth/me': { json: me } })
    const { user } = showRouted(<SessionBanner />, '/l/me', newClient())
    await act(async () => setSessionState('unreachable'))
    await user.click(await screen.findByRole('button', { name: t('common.retry') }))
    await waitFor(() => expect(screen.queryByRole('alert')).toBeNull())
  })
})

describe('library page', () => {
  const user: User = { id: 1, username: 'deniz', displayName: 'Deniz', role: 'user', locale: null, theme: 'system', avatarHue: 1, defaultGroupId: null, hideObscure: false }
  const card = (id: number, title: string): GameCard => ({
    id, title, sortTitle: title, coverUrl: null, heroUrl: null, owners: [{ userId: 1, stores: ['steam'] }], mine: true, myStores: ['steam'],
    playtimeMinutes: null, lastPlayedAt: null, genres: [], releaseYear: null, summary: null, releaseDate: null, obscure: false,
  })
  const data = (games: GameCard[], total = games.length): LibraryPageData => ({
    summary: { scope: 'me', kind: 'personal', groupId: null, name: 'Deniz', gameCount: total, members: [{ userId: 1, displayName: 'Deniz', avatarHue: 1, gameCount: total }] } as LibraryPageData['summary'],
    counts: { all: total, mine: total, missing: 0, everyone: total }, presentStores: ['steam'], obscureCount: 0, total, filteredTotal: games.length,
    games, offset: 0, limit: 60, hasMore: false, nextOffset: null,
  })
  const GAMES = 'GET /api/v1/libraries/me/games?locale=en&limit=60&offset=0'
  const rest = {
    'GET /api/v1/libraries/me/recent': { json: [] },
    'GET /api/v1/libraries/me/recent?limit=20': { json: [] },
    'GET /api/v1/accounts': { json: [] },
    'GET /api/v1/libraries': { json: [] },
    'GET /api/v1/group-requests': { json: { requests: [] } },
  }
  function open(path = '/l/me') {
    const client = newClient()
    client.setQueryData(keys.me, { user, csrfToken: 'csrf' })
    return { client, ...showRouted(<LibraryPage scope="me" />, path, client) }
  }

  it('offers a retry after a failed load', async () => {
    stubServer({ ...rest, [GAMES]: [failure(500, 'internal'), { json: data([card(1, 'Portal')]) }] })
    const { user: u } = open()
    expect(await screen.findByText(t('library.error'))).toBeVisible()
    await u.click(screen.getByRole('button', { name: t('library.retry') }))
    expect(await screen.findByRole('button', { name: /Portal/ })).toBeVisible()
  })

  it('stops showing a cached library that is gone', async () => {
    stubServer({ ...rest, [GAMES]: [{ json: data([card(1, 'Portal')]) }, failure(404, 'not_found')] })
    const { client } = open()
    expect(await screen.findByRole('button', { name: /Portal/ })).toBeVisible()
    await act(() => client.refetchQueries({ queryKey: ['library'] }))
    expect(await screen.findByText(t('library.notFound'))).toBeVisible()
    expect(screen.queryByRole('button', { name: /Portal/ })).toBeNull()
  })

  it('shows a game once when a sync shifts it onto the next page (D31)', async () => {
    const server = stubServer({
      ...rest,
      [GAMES]: { json: { ...data([card(1, 'Portal'), card(2, 'Hades')], 3), hasMore: true, nextOffset: 60 } },
      [GAMES.replace('offset=0', 'offset=60')]: { json: data([card(2, 'Hades'), card(3, 'Celeste')], 3) },
    })
    open()
    expect(await screen.findByRole('button', { name: /Celeste/ })).toBeVisible()
    expect(server.count(GAMES.replace('offset=0', 'offset=60'))).toBe(1)
    expect(screen.getAllByRole('button', { name: /Hades/ })).toHaveLength(1)
  })

  it('asks the server with the filters of the URL', async () => {
    const FILTERED = 'GET /api/v1/libraries/me/games?stores=gog&q=zelda&sort=playtime&locale=en&limit=60&offset=0'
    const server = stubServer({ ...rest, [FILTERED]: { json: data([], 5) } })
    open('/l/me?stores=gog&q=zelda&sort=playtime')
    await waitFor(() => expect(server.count(FILTERED)).toBe(1))
  })
})
