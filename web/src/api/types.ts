// Types for the JSON API described in docs/api.md. Keep in sync with the backend.

export type Store = 'steam' | 'epic' | 'gog' | 'amazon'
export const STORES: readonly Store[] = ['steam', 'epic', 'gog', 'amazon']

export type Theme = 'light' | 'dark' | 'system'
export type Locale = 'en' | 'tr'

export type User = {
  id: number
  username: string
  displayName: string
  role: 'admin' | 'user'
  locale: Locale | null
  theme: Theme
  avatarHue: number
  defaultGroupId: number | null
  hideObscure: boolean
}

export type MeResponse = { user: User; csrfToken: string }
/** `GET /auth/config`: where and how to sign in. */
export type AuthConfig = {
  /** Base of the Kratos public API: a path on this origin or an absolute URL. */
  kratosPublicUrl: string
  /** Central account portal; null when the app shows its own security settings. */
  portalSettingsUrl: string | null
  /** Whether invite links can create accounts here. */
  inviteSignup: boolean
}

export type Person = {
  userId: number
  displayName: string
  avatarHue: number
}

/** A library in the switcher. */
export type Library = {
  /** "me" or "group-12" */
  scope: string
  kind: 'personal' | 'group'
  groupId: number | null
  name: string
  members: Person[]
}

export type Member = Person & { gameCount: number }

/** The library a page or snapshot belongs to, with game counts. */
export type LibrarySummary = Omit<Library, 'members'> & { members: Member[]; gameCount: number }

export type GameOwner = { userId: number; stores: Store[] }

export type GameCard = {
  id: number
  title: string
  sortTitle: string
  coverUrl: string | null
  heroUrl: string | null
  owners: GameOwner[]
  mine: boolean
  myStores: Store[]
  playtimeMinutes: number | null
  lastPlayedAt: string | null
  genres: string[]
  releaseYear: number | null
  summary: string | null
  releaseDate: string | null
  obscure: boolean
}

export type OwnFilter = 'all' | 'mine' | 'missing' | 'everyone'
export type SortKey = 'title' | 'recent' | 'playtime'
export type OwnershipCounts = Record<OwnFilter, number>

/** Query of `GET /libraries/{scope}/games`; the page size and offset are added per request. */
export type LibraryGamesParams = {
  own: OwnFilter
  stores: Store[]
  owners: number[]
  q: string
  sort: SortKey
  hideObscure: boolean
  /** Alphabet used to order titles. */
  locale: Locale
}

/** One page of a filtered and sorted library. The base set excludes hidden obscure games. */
export type LibraryPageData = {
  summary: LibrarySummary
  /** Over the base set. */
  counts: OwnershipCounts
  /** Over the base set. */
  presentStores: Store[]
  /** Obscure games in the scope, hidden or not. */
  obscureCount: number
  /** Size of the base set. */
  total: number
  /** Games matching every active filter. */
  filteredTotal: number
  games: GameCard[]
  offset: number
  limit: number
  hasMore: boolean
  nextOffset: number | null
}

export type LibrarySnapshot = {
  summary: LibrarySummary
  games: GameCard[]
  generatedAt: string
}

export type RecentAddition = {
  gameId: number
  title: string
  heroUrl: string | null
  coverUrl: string | null
  userId: number
  userIds: number[]
  store: Store
  addedAt: string
}

export type OwnerEntry = {
  store: Store
  accountName: string | null
  playtimeMinutes: number | null
  lastPlayedAt: string | null
  launchUrl: string | null
}

export type DetailOwner = {
  userId: number
  displayName: string
  avatarHue: number
  entries: OwnerEntry[]
}

/** Completion times from IGDB, in seconds. */
export type TimeToBeat = {
  /** Main story only. */
  hastily: number | null
  /** Main story and some extras. */
  normally: number | null
  /** 100% completion. */
  completely: number | null
  /** Number of player submissions behind the times. */
  count: number
  source: 'igdb'
}

export type GameDetail = Omit<GameCard, 'owners'> & {
  owners: DetailOwner[]
  myPlaytimeMinutes: number | null
  storeLinks: { store: Store; url: string }[]
  hiddenByMe: boolean
  timeToBeat: TimeToBeat | null
}

export type AccountStatus = 'ok' | 'warning' | 'needs_reauth' | 'error'

export type StoreAccount = {
  id: number
  store: Store
  displayName: string
  status: AccountStatus
  statusCode: string | null
  lastError: string | null
  lastSyncAt: string | null
  lastSuccessAt: string | null
  syncing: boolean
  itemCount: number
  manualSyncAvailableAt: string | null
  hasOwnApiKey: boolean
}

/** `GET /invites/{token}`: both fields are null for an invalid link, which reveals nothing. */
export type InviteInfo = {
  kind: InviteKind | null
  groupName: string | null
  valid: boolean
}

export type SignupBody = { username: string; displayName: string; email: string; password: string }
export type UserPatch = Partial<
  Pick<User, 'displayName' | 'locale' | 'theme' | 'avatarHue' | 'defaultGroupId' | 'hideObscure'>
>

export type ApiErrorBody = { error: { code: string; message: string } }

// ---- Store account linking ----

export type LinkMode = 'redirect' | 'paste'

export type LinkStart = {
  flowId: string
  mode: LinkMode
  url: string
  /** i18n key for paste instructions, e.g. "epic.authorization_code". */
  pasteHint: string | null
}

export type LinkCompleteBody = { flowId: string; input: string }

// ---- Free games (giveaways) ----

export type GiveawaySource = 'itad' | 'epic' | 'amazon_luna'

export type GiveawaySourceStatus = {
  id: GiveawaySource
  enabled: boolean
  /** Unix seconds of the last successful non-empty refresh. */
  updatedAt: number | null
  ok: boolean
  /** When the next offer is due (Unix seconds); in the past while the server still waits for it. */
  nextSwitchAt: number | null
}

export type GiveawayShop = {
  /** Only IsThereAnyDeal shops have one. */
  id: number | null
  name: string
  /** A `Store` when the app knows the shop; other values and null are possible. */
  store: string | null
}

export type GiveawayOwner = { userId: number; displayName: string; avatarHue: number }

export type GiveawayGame = {
  /** Only IsThereAnyDeal supplies one. */
  itadId: string | null
  title: string
  type: string | null
  drmFree: boolean
  /** Signed image-proxy URLs. */
  boxart: string | null
  banner: string | null
  gameId: number | null
  ownedByMe: boolean
  /** Members of the requested scope who own it. */
  owners: GiveawayOwner[]
}

export type Giveaway = {
  id: number
  source: GiveawaySource
  /** Where the game is activated, which can differ from the shop giving it away. */
  redeemStore: Store | null
  requires: 'prime' | null
  title: string
  shop: GiveawayShop | null
  url: string
  detailsUrl: string
  mature: boolean
  /** Unix seconds. */
  publishedAt: number
  expiresAt: number | null
  note: string | null
  games: GiveawayGame[]
}

/** `GET /giveaways?scope=`; soonest expiry first. */
export type GiveawaysData = {
  /** At least one source is enabled. */
  configured: boolean
  updatedAt: number | null
  /** A newer snapshot is on its way; ask again shortly. */
  refreshing: boolean
  /** Active giveaways with at least one game the caller does not own. */
  unownedCount: number
  /** Always every known source, enabled or not. */
  sources: GiveawaySourceStatus[]
  giveaways: Giveaway[]
}

// ---- Groups and invites ----

export type GroupRole = 'owner' | 'member'

export type GroupMember = {
  userId: number
  displayName: string
  avatarHue: number
  role: GroupRole
  joinedAt: string
}

export type Group = {
  id: number
  name: string
  /** My role in this group. */
  role: GroupRole
  memberCount: number
  createdAt: string
  joinedAt: string
  /** Present on single-group responses only. */
  members?: GroupMember[]
}

export type GroupJoinRequestInviter = {
  userId: number
  displayName: string
  avatarHue: number
}

export type GroupJoinRequest = {
  id: number
  groupId: number
  groupName: string
  invitedBy: GroupJoinRequestInviter
  createdAt: string
}

export type InviteStatus = 'active' | 'expired' | 'revoked' | 'used'

/** Instance invites create accounts; group invites add the newcomer to one group. */
export type InviteKind = 'instance' | 'group'
/** `GET /admin/invites?kind=` also accepts `all`. */
export type InviteKindFilter = InviteKind | 'all'

export type Invite = {
  id: number
  status: InviteStatus
  maxUses: number
  useCount: number
  expiresAt: string
  revokedAt: string | null
  createdAt: string
  createdBy: string
  kind: InviteKind
  groupId: number | null
  groupName: string | null
}

export type InviteCreateBody = { maxUses: number; expiresInHours: number }
/** The URL is returned once, at creation. */
export type InviteCreated = { url: string; invite: Invite }

// ---- Admin ----

export type AdminUser = {
  id: number
  username: string
  displayName: string
  role: 'admin' | 'user'
  avatarHue: number
  invitedBy: number | null
  createdAt: string
  disabled: boolean
  disabledAt: string | null
  groupCount: number
}

export type AdminUserPatch = { disabled?: boolean }

export type SettingSource = 'env' | 'file' | 'db' | 'default'

/** A plain value, or `{set}` for secrets (the secret itself is never sent). */
export type SettingValue = string | number | boolean | null | { set: boolean }

export type SettingEntry = { value: SettingValue; locked: boolean; source: SettingSource }
export type AdminSettings = Record<string, SettingEntry>

/** One row of the admin sync overview: an account plus its owner. */
export type AdminSyncAccount = {
  id: number
  userId: number
  username: string
  /** The owning user's display name. */
  userDisplayName: string
  store: Store
  /** The store account's own display name. */
  displayName: string
  status: AccountStatus
  statusCode: string | null
  lastError: string | null
  lastSyncAt: string | null
  lastSuccessAt: string | null
  nextSyncAt: string
  itemCount: number
  syncing: boolean
}

/** How a store product got its canonical game. `manual` products are locked. */
export type MatchSource = 'igdb' | 'title' | 'new' | 'manual'

export type AdminProduct = {
  id: number
  store: Store
  storeProductId: string
  title: string
  matchSource: MatchSource | null
  locked: boolean
}

/** A canonical game with the store products behind it (admin matching screen). */
export type AdminGame = {
  id: number
  title: string
  /** IGDB game id; null when the game is only known from the stores. */
  igdbId: number | null
  metadataSource: 'igdb' | 'store'
  /** Signed image-proxy URL. */
  coverUrl: string | null
  products: AdminProduct[]
}

export type AdminSplitResult = { game: AdminGame; previous: AdminGame | null }
