import type { OwnFilter, SortKey, Store } from '@/api/types'
import { STORES } from '@/api/types'

export type { OwnFilter, SortKey }
export type ViewMode = 'grid' | 'list'

/** Library filter state, mirrored in the URL. Defaults are omitted from the URL. */
export type LibrarySearch = {
  own?: Exclude<OwnFilter, 'all'>
  stores?: Store[]
  owners?: number[]
  q?: string
  sort?: Exclude<SortKey, 'title'>
  view?: 'list'
  game?: number
}

const isStore = (v: string): v is Store => (STORES as readonly string[]).includes(v)

function list(v: unknown): string[] {
  if (Array.isArray(v)) return v.map(String)
  if (typeof v === 'string' && v) return v.split(',')
  if (typeof v === 'number') return [String(v)]
  return []
}

/** Router `validateSearch`: tolerant of hand-edited URLs, never throws. */
export function validateLibrarySearch(raw: Record<string, unknown>): LibrarySearch {
  const out: LibrarySearch = {}
  if (raw.own === 'mine' || raw.own === 'missing' || raw.own === 'everyone') out.own = raw.own
  const stores = list(raw.stores).filter(isStore)
  if (stores.length) out.stores = stores
  const owners = list(raw.owners)
    .map(Number)
    .filter((n) => Number.isInteger(n) && n > 0)
  if (owners.length) out.owners = owners
  const q = typeof raw.q === 'string' || typeof raw.q === 'number' ? String(raw.q).trim() : ''
  if (q) out.q = q
  if (raw.sort === 'recent' || raw.sort === 'playtime') out.sort = raw.sort
  if (raw.view === 'list') out.view = 'list'
  const game = Number(raw.game)
  if (Number.isInteger(game) && game > 0) out.game = game
  return out
}

/**
 * `/accounts` search params. `linked` and `error` are written by the backend when
 * Steam's OpenID returns; `link` opens the link wizard for a store and `fix` opens
 * the Steam help for an account.
 */
export type AccountsSearch = { linked?: Store; error?: string; link?: Store; fix?: number }

export function validateAccountsSearch(raw: Record<string, unknown>): AccountsSearch {
  const out: AccountsSearch = {}
  if (typeof raw.linked === 'string' && isStore(raw.linked)) out.linked = raw.linked
  if (typeof raw.error === 'string' && /^[a-z0-9_]{1,64}$/.test(raw.error)) out.error = raw.error
  if (typeof raw.link === 'string' && isStore(raw.link)) out.link = raw.link
  const fix = Number(raw.fix)
  if (Number.isInteger(fix) && fix > 0) out.fix = fix
  return out
}

export type FreeFilter = 'all' | 'missing' | 'mine'

/** `/free` filters. `f` defaults to `missing`; `owners` is the scope whose owners are shown. */
export type FreeSearch = { f?: Exclude<FreeFilter, 'missing'>; store?: string; owners?: string; q?: string }

export function validateFreeSearch(raw: Record<string, unknown>): FreeSearch {
  const out: FreeSearch = {}
  if (raw.f === 'all' || raw.f === 'mine') out.f = raw.f
  if (typeof raw.store === 'string' && /^[a-z0-9-]{1,40}$/.test(raw.store)) out.store = raw.store
  if (typeof raw.owners === 'string' && /^(me|group-\d{1,15})$/.test(raw.owners)) out.owners = raw.owners
  const q = typeof raw.q === 'string' || typeof raw.q === 'number' ? String(raw.q).trim() : ''
  if (q) out.q = q
  return out
}

export type AdminTab = 'users' | 'invites' | 'settings' | 'sync' | 'matching'
export const ADMIN_TABS: readonly AdminTab[] = ['users', 'invites', 'settings', 'sync', 'matching']
export type AdminSearch = { tab?: Exclude<AdminTab, 'users'> }

export function validateAdminSearch(raw: Record<string, unknown>): AdminSearch {
  const tab = typeof raw.tab === 'string' ? raw.tab : ''
  return tab === 'invites' || tab === 'settings' || tab === 'sync' || tab === 'matching' ? { tab } : {}
}

/** `/login` search: where to go after signing in. */
export type LoginSearch = { redirect?: string }

export function validateLoginSearch(raw: Record<string, unknown>): LoginSearch {
  const redirect = internalPath(raw.redirect)
  return redirect ? { redirect } : {}
}

/** Accepts only a path on this site, so a crafted login link cannot send people elsewhere. */
export function internalPath(raw: unknown): string | null {
  if (typeof raw !== 'string' || !raw.startsWith('/') || raw === '/') return null
  let url: URL
  try {
    url = new URL(raw, 'https://internal.invalid')
  } catch {
    return null
  }
  if (url.origin !== 'https://internal.invalid' || url.pathname.startsWith('//') || url.pathname === '/login') return null
  return url.pathname + url.search + url.hash
}

/** Flat `k=v` query strings; arrays are comma separated (no JSON in URLs). */
export function parseSearch(search: string): Record<string, unknown> {
  const out: Record<string, unknown> = {}
  new URLSearchParams(search).forEach((value, key) => {
    out[key] = value
  })
  return out
}

export function stringifySearch(search: Record<string, unknown>): string {
  const params = new URLSearchParams()
  for (const [key, value] of Object.entries(search)) {
    if (value === undefined || value === null || value === '') continue
    if (Array.isArray(value)) {
      if (value.length) params.set(key, value.join(','))
    } else {
      params.set(key, String(value))
    }
  }
  const s = params.toString()
  return s ? `?${s}` : ''
}
