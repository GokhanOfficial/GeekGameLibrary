// In-browser mock of the /api/v1 backend, installed as a fetch shim.
// Only imported when VITE_MOCK_API=1 (see main.tsx); production bundles exclude it.
//
// Flags via ?mock=<flag> (kept in sessionStorage): `setup` (fresh instance),
// `setuptoken` (fresh instance that also asks for the setup token, value
// "demo-setup-token"), `anon` (signed out), `large` (3000 games), `empty` (no
// groups, no games), `user` (signed in as a regular user, no admin), `steamfail`
// (Steam link returns an error), `envsync` (sync.interval locked by the
// environment), `itadoff` (no ITAD key; Epic and Luna giveaways only), `freeoff`
// (every giveaway source disabled), `nofree` (no active giveaways).
// Groups, invites, admin and linking routes live in community.ts.
import type {
  AccountStatus,
  DetailOwner,
  GameCard,
  GameDetail,
  InviteInfo,
  LibraryGamesParams,
  LibrarySnapshot,
  LibrarySummary,
  RecentAddition,
  Store,
  StoreAccount,
  User,
  UserPatch,
} from '../types'
import { STORES } from '../types'
import { communityRoutes, STEAM_PENDING_KEY } from './community'
import { giveawayRoutes } from './giveaways'
import { err, notFound, type Body, type Result, type Route } from './http'
import { libraryPage } from './library'
import { matchingRoutes } from './matching'
import {
  generateLargeFixture,
  ME_ID,
  MOCK_ACCOUNT_SEED,
  MOCK_GAMES,
  MOCK_GROUPS,
  MOCK_MEMBERS,
  MOCK_TIME_TO_BEAT,
  type MockGame,
} from './fixtures'

const CDN = 'https://shared.steamstatic.com/store_item_assets/steam/apps'
const HOUR = 3_600_000
const SESSION_KEY = 'ggl.mock.session'
const FLAG_KEY = 'ggl.mock.flag'


function readFlag(): string {
  try {
    const fromUrl = new URLSearchParams(location.search).get('mock')
    if (fromUrl) sessionStorage.setItem(FLAG_KEY, fromUrl)
    return sessionStorage.getItem(FLAG_KEY) ?? ''
  } catch {
    return ''
  }
}

const slugOf = (title: string) =>
  title
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/(^-|-$)/g, '')

const memberOf = (id: number) => MOCK_MEMBERS.find((m) => m.id === id)

function launchUrl(store: Store, game: MockGame): string {
  const slug = slugOf(game.title)
  switch (store) {
    case 'steam':
      return `steam://rungameid/${game.id}`
    case 'epic':
      return `com.epicgames.launcher://apps/${slug}?action=launch&silent=true`
    case 'gog':
      return `goggalaxy://openGameView/${slug}`
    case 'amazon':
      return `amazon-games://play/${slug}`
  }
}

function storeUrl(store: Store, game: MockGame): string {
  const slug = slugOf(game.title)
  switch (store) {
    case 'steam':
      return `https://store.steampowered.com/app/${game.id}`
    case 'epic':
      return `https://store.epicgames.com/p/${slug}`
    case 'gog':
      return `https://www.gog.com/game/${slug.replace(/-/g, '_')}`
    case 'amazon':
      return 'https://gaming.amazon.com/'
  }
}

function timeToBeatOf(id: number): GameDetail['timeToBeat'] {
  const row = MOCK_TIME_TO_BEAT[id]
  if (!row) return null
  const [hastily, normally, completely] = row.slice(0, 3).map((h) => (h === null ? null : Math.round(h * 3600)))
  return {
    hastily: hastily ?? null,
    normally: normally ?? null,
    completely: completely ?? null,
    count: row[3],
    source: 'igdb',
  }
}

export function installMockApi(): void {
  const flag = readFlag()
  const games: MockGame[] = flag === 'large' ? generateLargeFixture(3000) : MOCK_GAMES
  const groups = flag === 'empty' ? [] : structuredClone(MOCK_GROUPS)
  const hidden = new Set<number>()
  const now = Date.now()

  const me: User = {
    id: ME_ID,
    username: 'deniz',
    displayName: 'Deniz',
    role: flag === 'user' ? 'user' : 'admin',
    locale: null,
    theme: 'system',
    avatarHue: 70,
    defaultGroupId: groups[0]?.id ?? null,
    hasPassword: true,
    hideObscure: false,
  }

  let needsSetup = flag === 'setup' || flag === 'setuptoken'
  // ?mock=setuptoken simulates GGL_SETUP_TOKEN on the server: setup asks for it.
  const setupTokenRequired = flag === 'setuptoken'
  const SETUP_TOKEN = 'demo-setup-token'
  let signedIn = flag === 'anon' || needsSetup ? false : true
  try {
    const stored = sessionStorage.getItem(SESSION_KEY)
    if (stored === '1') signedIn = true
    if (stored === '0') signedIn = false
  } catch {
    // storage unavailable: keep the default
  }
  const setSession = (v: boolean) => {
    signedIn = v
    try {
      sessionStorage.setItem(SESSION_KEY, v ? '1' : '0')
    } catch {
      // ignore
    }
  }

  const accounts: StoreAccount[] = MOCK_ACCOUNT_SEED.map((a, i) => {
    const status: AccountStatus = a.ok ? 'ok' : (a.status ?? 'needs_reauth')
    return {
      id: i + 1,
      store: a.store,
      displayName: a.displayName,
      status,
      statusCode: a.ok ? null : (a.code ?? 'credentials_unreadable'),
      lastError: null,
      lastSyncAt: new Date(now - a.hoursAgo * HOUR).toISOString(),
      lastSuccessAt: a.ok ? new Date(now - a.hoursAgo * HOUR).toISOString() : null,
      syncing: false,
      itemCount: a.items,
      manualSyncAvailableAt: null,
      hasOwnApiKey: a.hasOwnApiKey ?? false,
    }
  })
  let accountSeq = accounts.length + 1

  // Coming back from the fake Steam redirect: the new account exists on the next page load.
  try {
    if (sessionStorage.getItem(STEAM_PENDING_KEY) === '1') {
      sessionStorage.removeItem(STEAM_PENDING_KEY)
      accounts.push({
        id: accountSeq++,
        store: 'steam',
        displayName: 'deniz_new',
        status: 'ok',
        statusCode: null,
        lastError: null,
        lastSyncAt: null,
        lastSuccessAt: null,
        syncing: true,
        itemCount: 0,
        manualSyncAvailableAt: null,
        hasOwnApiKey: false,
      })
      const fresh = accounts[accounts.length - 1]
      setTimeout(() => {
        if (!fresh) return
        fresh.syncing = false
        fresh.itemCount = 9
        fresh.lastSyncAt = new Date().toISOString()
        fresh.lastSuccessAt = fresh.lastSyncAt
      }, 2500)
    }
  } catch {
    // storage unavailable
  }

  /** Fake sync: shows the syncing state for a moment, then reports success. */
  function simulateSync(acc: StoreAccount) {
    acc.syncing = true
    setTimeout(() => {
      acc.syncing = false
      if (acc.status === 'ok') {
        acc.lastSyncAt = new Date().toISOString()
        acc.lastSuccessAt = acc.lastSyncAt
        if (acc.itemCount === 0) acc.itemCount = 12
      }
      acc.manualSyncAvailableAt = new Date(Date.now() + 5 * 60_000).toISOString()
    }, 1600)
  }

  const myGroups = () => groups.filter((g) => g.memberIds.includes(ME_ID))

  const scopeMembers = (scope: string): number[] | null => {
    if (scope === 'me') return [ME_ID]
    const id = Number(/^group-(\d+)$/.exec(scope)?.[1])
    return myGroups().find((g) => g.id === id)?.memberIds ?? null
  }

  const gamesIn = (memberIds: number[]) =>
    games
      .map((game) => ({ game, own: game.own.filter(([u]) => memberIds.includes(u)) }))
      .filter((x) => x.own.length > 0)

  function toCard(game: MockGame, own: MockGame['own'], memberIds: number[]): GameCard {
    const byUser = new Map<number, Store[]>()
    for (const [u, s] of own) byUser.set(u, [...(byUser.get(u) ?? []), s])
    const myStores = STORES.filter((s) => game.own.some(([u, st]) => u === ME_ID && st === s))
    const played = own.filter((o) => o[2] != null)
    // Epic reports playtime totals but never a last-played time, so only Steam entries count.
    const steamPlayed = played.some((o) => o[1] === 'steam')
    const lastIn = memberIds.includes(game.lastBy)
    return {
      id: game.id,
      title: game.title,
      sortTitle: game.title.toLowerCase().replace(/^the /, ''),
      coverUrl: game.art ? `${CDN}/${game.id}/library_600x900.jpg` : null,
      heroUrl: game.art ? `${CDN}/${game.id}/library_hero.jpg` : null,
      owners: [...byUser.entries()].map(([userId, stores]) => ({
        userId,
        stores: STORES.filter((s) => stores.includes(s)),
      })),
      mine: myStores.length > 0,
      myStores,
      playtimeMinutes: played.length ? played.reduce((t, o) => t + (o[2] ?? 0), 0) : null,
      lastPlayedAt: steamPlayed
        ? new Date(now - (lastIn ? game.lastHours : game.lastHours + 720) * HOUR).toISOString()
        : null,
      genres: game.genres,
      releaseYear: game.year,
      summary: game.summary,
      releaseDate: `${game.year}-06-15`,
      obscure: Boolean(game.obscure),
    }
  }

  function summaryOf(scope: string): LibrarySummary | null {
    const ids = scopeMembers(scope)
    if (!ids) return null
    const list = gamesIn(ids)
    const group = myGroups().find((g) => `group-${g.id}` === scope)
    return {
      scope,
      kind: group ? 'group' : 'personal',
      groupId: group?.id ?? null,
      name: group?.name ?? 'My library',
      members: ids.map((id) => {
        const m = memberOf(id)
        return {
          userId: id,
          displayName: m?.displayName ?? 'Unknown',
          avatarHue: m?.hue ?? 0,
          gameCount: list.filter((x) => x.own.some(([u]) => u === id)).length,
        }
      }),
      gameCount: list.length,
    }
  }

  const routes: Route[] = [
    ['GET', /^\/setup\/status$/, () => ({ json: { needsSetup, setupTokenRequired: needsSetup && setupTokenRequired } })],
    [
      'POST',
      /^\/setup$/,
      ({ body }) => {
        if (!needsSetup) return { status: 409, json: err('already_set_up', 'This instance is already set up.') }
        if (setupTokenRequired && body.setupToken !== SETUP_TOKEN) {
          return {
            status: 403,
            json: err('setup_token_invalid', 'The setup token is missing or wrong.'),
          }
        }
        needsSetup = false
        me.username = String(body.username ?? 'admin')
        me.displayName = String(body.displayName ?? me.username)
        setSession(true)
        return { status: 201, json: { user: me, csrfToken: 'mock-csrf-token' } }
      },
    ],
    [
      'POST',
      /^\/auth\/login$/,
      ({ body }) => {
        if (!body.username || !body.password) {
          return { status: 401, json: err('invalid_credentials', 'Wrong username or password') }
        }
        if (body.password === 'wrong') {
          return { status: 401, json: err('invalid_credentials', 'Wrong username or password') }
        }
        setSession(true)
        return { json: { user: me, csrfToken: 'mock-csrf-token' } }
      },
    ],
    [
      'POST',
      /^\/auth\/logout$/,
      () => {
        setSession(false)
        return { status: 204 }
      },
    ],
    [
      'GET',
      /^\/auth\/me$/,
      () => (signedIn ? { json: { user: me, csrfToken: 'mock-csrf-token' } } : { status: 401, json: err('unauthenticated', 'Sign in required') }),
    ],
    [
      'PATCH',
      /^\/me$/,
      ({ body }) => {
        const patch = body as UserPatch
        if (patch.defaultGroupId !== undefined && patch.defaultGroupId !== null) {
          if (!myGroups().some((g) => g.id === patch.defaultGroupId)) {
            return { status: 400, json: err('default_group_invalid', 'Pick a group you belong to.') }
          }
        }
        if (typeof patch.displayName === 'string') {
          const name = patch.displayName.trim()
          if (name.length < 1 || name.length > 64) {
            return { status: 400, json: err('display_name_length', 'Display name must be 1 to 64 characters.') }
          }
          patch.displayName = name
        }
        Object.assign(me, patch)
        return { json: { user: me } }
      },
    ],
    [
      'GET',
      /^\/libraries$/,
      () => ({
        json: ['me', ...myGroups().map((g) => `group-${g.id}`)]
          .map(summaryOf)
          .filter((s): s is LibrarySummary => s !== null),
      }),
    ],
    [
      'GET',
      /^\/libraries\/([^/]+)\/recent$/,
      ({ params, query }) => {
        const scope = params[0] ?? ''
        const ids = scopeMembers(scope)
        if (!ids) return notFound()
        const hideObscure = query.get('hideObscure') === 'true'
        const recent: RecentAddition[] = gamesIn(ids)
          .filter(({ game }) => !(hideObscure && game.obscure))
          .map(({ game }) => ({ game, by: ids.includes(game.lastBy) ? game.lastBy : (ids[0] ?? ME_ID) }))
          .sort((a, b) => a.game.lastHours - b.game.lastHours)
          .slice(0, 12)
          .map(({ game, by }) => {
            const userId = scope === 'me' ? ME_ID : by
            return {
              gameId: game.id,
              title: game.title,
              heroUrl: game.art ? `${CDN}/${game.id}/library_hero.jpg` : null,
              coverUrl: game.art ? `${CDN}/${game.id}/library_600x900.jpg` : null,
              userId,
              userIds: [userId],
              store: game.own.find(([u]) => u === userId)?.[1] ?? 'steam',
              // The mock has no import history; reuse the activity age.
              addedAt: new Date(now - game.lastHours * HOUR).toISOString(),
            }
          })
        return { json: recent }
      },
    ],
    [
      'GET',
      /^\/libraries\/([^/]+)\/games$/,
      ({ params, query }) => {
        const scope = params[0] ?? ''
        const ids = scopeMembers(scope)
        const summary = summaryOf(scope)
        if (!ids || !summary) return notFound()
        const list = (key: string) => query.get(key)?.split(',').filter(Boolean) ?? []
        const filters: LibraryGamesParams = {
          own: (query.get('own') as LibraryGamesParams['own'] | null) ?? 'all',
          stores: list('stores') as Store[],
          owners: list('owners').map(Number),
          q: query.get('q') ?? '',
          sort: (query.get('sort') as LibraryGamesParams['sort'] | null) ?? 'title',
          hideObscure: query.get('hideObscure') === 'true',
          locale: query.get('locale') === 'tr' ? 'tr' : 'en',
        }
        const cards = gamesIn(ids).map(({ game, own }) => toCard(game, own, ids))
        const limit = Number(query.get('limit') ?? 60)
        return { json: libraryPage(summary, cards, filters, limit, Number(query.get('offset') ?? 0)) }
      },
    ],
    [
      'GET',
      /^\/libraries\/([^/]+)$/,
      ({ params }) => {
        const scope = params[0] ?? ''
        const ids = scopeMembers(scope)
        const summary = summaryOf(scope)
        if (!ids || !summary) return notFound()
        const snapshot: LibrarySnapshot = {
          summary,
          games: gamesIn(ids).map(({ game, own }) => toCard(game, own, ids)),
          generatedAt: new Date(now).toISOString(),
        }
        return { json: snapshot }
      },
    ],
    [
      'GET',
      /^\/games\/(\d+)$/,
      ({ params, query }) => {
        const game = games.find((x) => x.id === Number(params[0]))
        const ids = scopeMembers(query.get('scope') ?? 'me')
        if (!game || !ids) return notFound()
        const own = game.own.filter(([u]) => ids.includes(u))
        if (own.length === 0) return notFound()
        const card = toCard(game, own, ids)
        const owners: DetailOwner[] = card.owners.map((o) => {
          const m = memberOf(o.userId)
          return {
            userId: o.userId,
            displayName: m?.displayName ?? 'Unknown',
            avatarHue: m?.hue ?? 0,
            entries: own
              .filter(([u]) => u === o.userId)
              .map(([, store, minutes]) => ({
                store,
                accountName: o.userId === ME_ID ? (accounts.find((a) => a.store === store)?.displayName ?? null) : null,
                playtimeMinutes: minutes ?? null,
                lastPlayedAt: store === 'steam' && minutes != null ? card.lastPlayedAt : null,
                launchUrl: o.userId === ME_ID ? launchUrl(store, game) : null,
              })),
          }
        })
        const myPlayed = game.own.filter(([u, , minutes]) => u === ME_ID && minutes != null)
        const detail: GameDetail = {
          ...card,
          owners,
          myPlaytimeMinutes: myPlayed.length ? myPlayed.reduce((t, o) => t + (o[2] ?? 0), 0) : null,
          storeLinks: STORES.filter((s) => game.own.some(([, st]) => st === s)).map((store) => ({
            store,
            url: storeUrl(store, game),
          })),
          hiddenByMe: hidden.has(game.id),
          timeToBeat: timeToBeatOf(game.id),
        }
        return { json: detail }
      },
    ],
    [
      'PUT',
      /^\/games\/(\d+)\/hidden$/,
      ({ params }) => {
        hidden.add(Number(params[0]))
        return { status: 204 }
      },
    ],
    [
      'DELETE',
      /^\/games\/(\d+)\/hidden$/,
      ({ params }) => {
        hidden.delete(Number(params[0]))
        return { status: 204 }
      },
    ],
    ['GET', /^\/accounts$/, () => ({ json: accounts })],
    [
      'POST',
      /^\/accounts\/(\d+)\/sync$/,
      ({ params }) => {
        const acc = accounts.find((a) => a.id === Number(params[0]))
        if (!acc) return notFound()
        if (acc.manualSyncAvailableAt && Date.parse(acc.manualSyncAvailableAt) > Date.now()) {
          const retryAfter = Math.ceil((Date.parse(acc.manualSyncAvailableAt) - Date.now()) / 1000)
          return {
            status: 429,
            json: { ...err('sync_cooldown', 'This account was synced a moment ago. Try again later.'), retryAfter },
            headers: { 'Retry-After': String(retryAfter) },
          }
        }
        simulateSync(acc)
        return { status: 202 }
      },
    ],
    [
      'GET',
      /^\/invites\/([^/]+)$/,
      ({ params }) => {
        const token = params[0] ?? ''
        const info: InviteInfo =
          token === 'group-demo'
            ? { kind: 'group', groupName: 'Cuma Gecesi', valid: true }
            : token === 'instance-demo'
              ? { kind: 'instance', groupName: null, valid: true }
              : { kind: 'instance', groupName: null, valid: false }
        return { json: info }
      },
    ],
    [
      'POST',
      /^\/invites\/([^/]+)\/signup$/,
      ({ body }) => {
        me.username = String(body.username ?? 'newcomer')
        me.displayName = String(body.displayName ?? me.username)
        setSession(true)
        return { status: 201, json: { user: me, csrfToken: 'mock-csrf-token' } }
      },
    ],
    [
      'POST',
      /^\/invites\/([^/]+)\/accept$/,
      ({ params }) => {
        const token = params[0] ?? ''
        if (token === 'instance-demo') {
          return {
            status: 409,
            json: err('instance_invite', 'This invite creates new accounts; sign out to use it.'),
          }
        }
        const group = groups[0]
        if (token !== 'group-demo' || !group) {
          return { status: 404, json: err('invite_invalid', 'This invite link is invalid or has expired.') }
        }
        if (!group.memberIds.includes(ME_ID)) group.memberIds.push(ME_ID)
        return { json: { group: { id: group.id, name: group.name } } }
      },
    ],
  ]

  routes.push(
    ...communityRoutes({
      me,
      groups,
      accounts,
      flag,
      setSession,
      simulateSync,
      nextAccountId: () => accountSeq++,
    }),
  )
  routes.push(...matchingRoutes())
  routes.push(...giveawayRoutes(flag, scopeMembers))

  const PUBLIC =/^\/(setup|auth\/login|auth\/me|invites\/)/
  const realFetch = window.fetch.bind(window)
  const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms))

  window.fetch = async (input, init) => {
    const raw = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url
    const url = new URL(raw, location.origin)
    if (url.origin !== location.origin || !url.pathname.startsWith('/api/v1/')) {
      return realFetch(input, init)
    }
    const path = url.pathname.slice('/api/v1'.length)
    const method = (init?.method ?? (input instanceof Request ? input.method : 'GET')).toUpperCase()
    let body: Body = {}
    if (typeof init?.body === 'string' && init.body) {
      try {
        body = JSON.parse(init.body) as Body
      } catch {
        body = {}
      }
    }
    await sleep(40 + Math.random() * 80)

    if (!signedIn && !PUBLIC.test(path)) {
      return respond({ status: 401, json: err('unauthenticated', 'Sign in required') })
    }
    for (const [m, pattern, handler] of routes) {
      if (m !== method) continue
      const match = pattern.exec(path)
      if (!match) continue
      return respond(await handler({ params: match.slice(1).map(decodeURIComponent), query: url.searchParams, body }))
    }
    return respond(notFound())
  }
}

function respond(r: Result): Response {
  const status = r.status ?? 200
  const headers = new Headers(r.headers)
  if (r.json !== undefined) headers.set('Content-Type', 'application/json')
  const bodyless = status === 204 || r.json === undefined
  return new Response(bodyless ? null : JSON.stringify(r.json), { status, headers })
}
