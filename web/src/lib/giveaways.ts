// Pure helpers for the free games views. Rendering is driven by the shop name, so sources
// or shops the app does not know about still display sensibly.
import type { TFunction } from 'i18next'
import type { Giveaway, GiveawayOwner, GiveawayShop, GiveawaysData, Store } from '@/api/types'
import { STORES } from '@/api/types'

const HOUR = 3_600_000
const DAY = 24 * HOUR

export function knownStore(shop: GiveawayShop | null): Store | null {
  return STORES.find((s) => s === shop?.store) ?? null
}

/** Short shop name. Amazon runs several storefronts, so it keeps the name the server sent. */
export function shopLabel(t: TFunction, shop: GiveawayShop): string {
  const store = knownStore(shop)
  return store && store !== 'amazon' ? t(`store.${store}.short`) : shop.name
}

type ShopWording = Store | 'prime' | 'other'

/** Which wording ("Epic'te al", "Prime Gaming'de al") a shop gets; `other` takes no suffix. */
export function shopWording(shop: GiveawayShop): ShopWording {
  if (/prime gaming/i.test(shop.name)) return 'prime'
  const store = knownStore(shop)
  if (store === 'amazon') return /amazon games/i.test(shop.name) ? 'amazon' : 'other'
  return store ?? 'other'
}

/** The store whose library the game ends up in. */
export function destinationStore(g: Giveaway): Store | null {
  return g.redeemStore ?? knownStore(g.shop)
}

/** The redeem store when it is worth naming, i.e. not the shop's own. */
export function redeemElsewhere(g: Giveaway): Store | null {
  return g.redeemStore && g.redeemStore !== g.shop?.store ? g.redeemStore : null
}

export const PRIME_KEY = 'prime-gaming'

export type StoreOption = { key: string; label: string; store: Store | null }

/**
 * The store filter options a giveaway falls under: where the game ends up (else the unknown shop
 * itself), plus Prime Gaming for its offers, whichever store they are redeemed on.
 */
export function storeOptions(t: TFunction, g: Giveaway): StoreOption[] {
  const out: StoreOption[] = []
  const { shop } = g
  const prime = shop !== null && shopWording(shop) === 'prime'
  const store = destinationStore(g)
  if (store) out.push({ key: store, label: t(`store.${store}.short`), store })
  else if (shop && !prime) {
    const slug = shop.name
      .toLowerCase()
      .replace(/[^a-z0-9]+/g, '-')
      .replace(/^-|-$/g, '')
      .slice(0, 40)
    out.push({ key: slug || 'other-shop', label: shop.name, store: null })
  }
  if (prime) out.push({ key: PRIME_KEY, label: shop.name, store: 'amazon' })
  return out
}

/** "Missing": at least one included game the caller does not own (as the server counts it). */
export const isMissing = (g: Giveaway) => g.games.some((x) => !x.ownedByMe)
export const isOwned = (g: Giveaway) => g.games.length > 0 && g.games.every((x) => x.ownedByMe)

export const isActive = (g: Giveaway, now: number) => g.expiresAt === null || g.expiresAt * 1000 > now

/**
 * Display order: giveaways with something left to claim first, then fully owned ones; each
 * group by time left (soonest first, open-ended last), then newest, then id.
 */
export function byClaimOrder(a: Giveaway, b: Giveaway): number {
  return (
    Number(isOwned(a)) - Number(isOwned(b)) ||
    (a.expiresAt ?? Infinity) - (b.expiresAt ?? Infinity) ||
    b.publishedAt - a.publishedAt ||
    a.id - b.id
  )
}

/** A store's new offer is due but the server does not have it yet. */
export const isOfferLate = (data: GiveawaysData, now: number) =>
  data.sources.some((s) => s.nextSwitchAt !== null && s.nextSwitchAt * 1000 <= now)

/** How long an answer received at `at` (ms) stays current. */
export function giveawaysFreshMs(data: GiveawaysData | undefined, at: number): number {
  if (!data) return 0
  if (data.refreshing) return 5_000
  if (isOfferLate(data, at)) return 30_000
  // Look again soon after the next offer starts or a listed one ends.
  const changes = [...data.sources.map((s) => s.nextSwitchAt), ...data.giveaways.map((g) => g.expiresAt)]
    .filter((x) => x !== null)
    .map((x) => x * 1000 - at)
    .filter((ms) => ms > 0)
  return Math.min(5 * 60_000, ...changes.map((ms) => ms + 10_000))
}

export function deadlinesOf(list: Giveaway[]): (string | null)[] {
  return list.map((g) => (g.expiresAt === null ? null : new Date(g.expiresAt * 1000).toISOString()))
}

/** A single game is named after itself; a bundle keeps the giveaway's title. */
export function displayTitle(g: Giveaway): string {
  return (g.games.length === 1 ? g.games[0]?.title : g.title) || g.title
}

/** Everyone but me who owns any of these games, each once. */
export function otherOwners(games: Giveaway['games'], meId: number): GiveawayOwner[] {
  const byId = new Map<number, GiveawayOwner>()
  for (const game of games) for (const o of game.owners) if (o.userId !== meId) byId.set(o.userId, o)
  return [...byId.values()]
}

export type TimeLeft = { unit: 'minutes' | 'hours' | 'days'; count: number; soon: boolean }

export function timeLeft(expiresAt: number | null, now: number): TimeLeft | null {
  if (expiresAt === null) return null
  const ms = expiresAt * 1000 - now
  if (ms <= 0) return null
  const soon = ms < DAY
  if (ms < HOUR) return { unit: 'minutes', count: Math.max(1, Math.floor(ms / 60_000)), soon }
  if (soon) return { unit: 'hours', count: Math.floor(ms / HOUR), soon }
  return { unit: 'days', count: Math.floor(ms / DAY), soon }
}

/** Folds case and accents (Turkish "ı"/"i" included) for title search. */
export function foldTitle(s: string): string {
  return s
    .toLocaleLowerCase('tr')
    .replace(/ı/g, 'i')
    .normalize('NFD')
    .replace(/[̀-ͯ]/g, '')
}
