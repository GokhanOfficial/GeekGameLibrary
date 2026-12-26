// Mock of the giveaways endpoints. Titles, shops and URLs are invented.
// Flags: `?mock=itadoff` (no ITAD key: only Epic and Luna), `?mock=freeoff` (every source
// disabled), `?mock=nofree` (nothing active), `?mock=freelate` (Epic's next game is overdue).
import type { Giveaway, GiveawayShop, GiveawaySource, GiveawaysData, Store } from '../types'
import { MOCK_MEMBERS, ME_ID } from './fixtures'
import { DAY, HOUR, notFound, type Route } from './http'

type MockItem = { title: string; type?: string; drmFree?: boolean; owners?: number[]; hue: number; noArt?: boolean }
type MockGiveaway = {
  id: number
  title: string
  /** Defaults to `itad`. */
  source?: Exclude<GiveawaySource, 'itad'>
  shop: GiveawayShop
  redeemStore?: Store
  hours: number | null
  games: MockItem[]
}

const EPIC = { id: 1, name: 'Epic Game Store', store: 'epic' } as const
const GOG = { id: 2, name: 'GOG', store: 'gog' } as const
const STEAM = { id: 3, name: 'Steam', store: 'steam' } as const
const OTHER = { id: 5, name: 'Pixel Bazaar', store: null } as const
// The Epic and Luna feeds have no shop ids.
const EPIC_FEED = { id: null, name: 'Epic Games Store', store: 'epic' } as const
const LUNA = { id: null, name: 'Prime Gaming', store: 'amazon' } as const

// Users: 1 me, 2 Ali, 3 Zeynep, 4 Mert, 5 Ece. Already sorted by expiry, like the server.
const SEED: MockGiveaway[] = [
  { id: 101, title: 'Lumen Drift', source: 'epic', shop: EPIC_FEED, redeemStore: 'epic', hours: 9.5, games: [{ title: 'Lumen Drift', hue: 190 }] },
  { id: 102, title: 'Kervan: Çöl Yolu', shop: GOG, hours: 50, games: [{ title: 'Kervan: Çöl Yolu', drmFree: true, owners: [3, 4], hue: 40 }] },
  { id: 103, title: 'Neon Orchard', shop: STEAM, hours: 98, games: [{ title: 'Neon Orchard', owners: [1, 2], hue: 300 }] },
  {
    id: 104,
    title: 'Stonebound Tactics + 2 DLC',
    shop: EPIC,
    hours: 146,
    games: [
      { title: 'Stonebound Tactics', owners: [1, 2], hue: 120 },
      { title: 'Stonebound Tactics: Frost March', type: 'dlc', owners: [1], hue: 140 },
      { title: 'Stonebound Tactics: Ember Keep', type: 'dlc', owners: [1], hue: 100 },
    ],
  },
  { id: 105, title: 'Paper Harbor', source: 'amazon_luna', shop: LUNA, redeemStore: 'epic', hours: 270, games: [{ title: 'Paper Harbor', hue: 220 }] },
  { id: 107, title: 'Tin Comet', source: 'amazon_luna', shop: LUNA, redeemStore: 'gog', hours: 420, games: [{ title: 'Tin Comet', drmFree: true, owners: [2], hue: 260 }] },
  { id: 106, title: 'Moss & Lantern', shop: OTHER, hours: null, games: [{ title: 'Moss & Lantern', drmFree: true, owners: [2, 3, 4, 5], hue: 150, noArt: true }] },
]

/** A gradient banner so the mock cards have artwork without any remote host. */
function banner(item: MockItem): string {
  const svg = `<svg xmlns="http://www.w3.org/2000/svg" width="460" height="215"><defs><linearGradient id="g" x2="1" y2="1"><stop stop-color="hsl(${item.hue} 55% 52%)"/><stop offset="1" stop-color="hsl(${item.hue + 40} 50% 28%)"/></linearGradient></defs><rect width="460" height="215" fill="url(#g)"/><text x="230" y="116" fill="#fff" font-family="sans-serif" font-size="28" font-weight="800" text-anchor="middle">${item.title.replace(/&/g, '&amp;')}</text></svg>`
  return `data:image/svg+xml,${encodeURIComponent(svg)}`
}

export function giveawayRoutes(flag: string, scopeMembers: (scope: string) => number[] | null): Route[] {
  const start = Date.now()

  const list = (memberIds: number[]): Giveaway[] =>
    SEED.map((seed) => ({
      id: seed.id,
      source: seed.source ?? 'itad',
      redeemStore: seed.redeemStore ?? null,
      requires: seed.source === 'amazon_luna' ? 'prime' : null,
      title: seed.title,
      shop: seed.shop,
      url: `https://example.com/giveaway/${seed.id}?ref=mock`,
      detailsUrl: `https://example.com/giveaway/${seed.id}/details`,
      mature: false,
      publishedAt: Math.floor((start - DAY) / 1000),
      expiresAt: seed.hours === null ? null : Math.floor((start + seed.hours * HOUR) / 1000),
      note: null,
      games: seed.games.map((item, i) => ({
        itadId: seed.source ? null : `mock-${seed.id}-${i}`,
        title: item.title,
        type: item.type ?? 'game',
        drmFree: item.drmFree ?? false,
        boxart: null,
        banner: item.noArt ? null : banner(item),
        gameId: null,
        ownedByMe: item.owners?.includes(ME_ID) ?? false,
        owners: MOCK_MEMBERS.filter((m) => memberIds.includes(m.id) && item.owners?.includes(m.id)).map((m) => ({
          userId: m.id,
          displayName: m.displayName,
          avatarHue: m.hue,
        })),
      })),
    }))

  const updatedAt = Math.floor(start / 1000)
  const enabled = (id: GiveawaySource) => flag !== 'freeoff' && !(flag === 'itadoff' && id === 'itad')
  const configured = flag !== 'freeoff'
  // Luna's last refresh failed here, so its rows are older ones that were kept.
  const sources: GiveawaysData['sources'] = (['itad', 'epic', 'amazon_luna'] as const).map((id) => ({
    id,
    enabled: enabled(id),
    updatedAt: enabled(id) ? updatedAt - (id === 'amazon_luna' ? DAY / 1000 : 0) : null,
    ok: enabled(id) && id !== 'amazon_luna',
    nextSwitchAt: id === 'epic' && enabled(id) ? Math.floor((start + (flag === 'freelate' ? -0.2 : 9.5) * HOUR) / 1000) : null,
  }))

  return [
    [
      'GET',
      /^\/giveaways$/,
      ({ query }) => {
        const ids = scopeMembers(query.get('scope') ?? 'me')
        if (!ids) return notFound()
        const giveaways = flag === 'nofree' ? [] : list(ids).filter((g) => enabled(g.source) && !(flag === 'freelate' && g.source === 'epic'))
        const data: GiveawaysData = {
          configured,
          updatedAt: configured ? updatedAt : null,
          refreshing: false,
          sources,
          unownedCount: giveaways.filter((g) => g.games.some((x) => !x.ownedByMe)).length,
          giveaways,
        }
        return { json: data }
      },
    ],
    [
      'POST',
      /^\/admin\/giveaways\/refresh$/,
      () => ({ json: { configured, queued: configured } }),
    ],
  ]
}
