# HTTP API contract

JSON over `/api/v1`. This is the contract between the Go backend and the React app; change both sides together. Conventions are in [architecture.md](architecture.md#http-api): the session is the `ory_kratos_session` cookie, which only Ory Kratos sets; `X-CSRF-Token` on unsafe methods (the `csrfToken` field of `/auth/me`), errors as `{"error":{"code","message"}}`, timestamps as RFC 3339 strings in JSON, ids as numbers. Image URLs in responses are already rewritten to the signed `/img/...` proxy.

`Store` is one of `"steam" | "epic" | "gog" | "amazon"`.

## Library loading model

The web app reads a library (personal or group) in pages of 60 from `/libraries/{scope}/games`; the server searches, filters, sorts and counts (D31). `/libraries/{scope}` still returns the whole library as one `LibrarySnapshot` for other API consumers. Both carry a weak `ETag` (a hash of the response content, so it changes when anything in it changes, including hiding a game); clients revalidate with `If-None-Match` and get `304`. Both are sent `Cache-Control: private, no-cache` (they depend on the caller) and gzip-compressed above 1 KB when the client accepts it. List endpoints (`/libraries`, `/libraries/{scope}/recent`, `/accounts`, `/admin/sync`) return bare JSON arrays. A scope the caller may not read (unknown group, not a member, malformed) is always `404 not_found`.

## Session and profile

| Method | Path | Notes |
|---|---|---|
| GET | `/auth/config` | public: `{kratosPublicUrl, portalSettingsUrl: string \| null, inviteSignup}`: where the browser reaches Kratos, the central account page if there is one, and whether invites can create accounts |
| GET | `/auth/me` | `{user: User, csrfToken}`; the token belongs to the Kratos session |
| POST | `/auth/logout` | drops the session from the server's cache; 204. Call it after getting the `logout_token` and before ending the session at Kratos |
| PATCH | `/me` | any of `displayName, locale, theme, avatarHue, defaultGroupId, hideObscure`; returns `{user}` |

```ts
type User = {
  id: number; username: string; displayName: string;
  role: "admin" | "user"; locale: "en" | "tr" | null;
  theme: "light" | "dark" | "system"; avatarHue: number;
  defaultGroupId: number | null;
  hideObscure: boolean;             // opt-in default to hide obscure/shovelware games (D30)
};
```

### Signing in

The browser talks to Kratos itself, at `kratosPublicUrl`, with [browser flows](https://www.ory.sh/docs/kratos/self-service/flows/user-login) as JSON (`Accept: application/json`, credentials included). With the bundled Kratos that is `/_auth` on this origin, where the server forwards these routes and answers `404` to everything else:

| Method | Path under `/_auth` |
|---|---|
| GET | `/self-service/{login,settings,logout}/browser`, `/self-service/{login,settings}/flows`, `/self-service/logout`, `/self-service/errors` |
| POST | `/self-service/login`, `/self-service/settings` (JSON, up to 64 KB) |
| GET, DELETE | `/sessions`; also `GET /sessions/whoami` and `DELETE /sessions/{id}` |

Failed logins there count against the login rate limit (`429 rate_limited` with `Retry-After`). Errors of the proxy itself use this API's error shape; everything else is Kratos's own.

## Libraries and games

| Method | Path | Notes |
|---|---|---|
| GET | `/libraries` | `Library[]`: personal first, then groups |
| GET | `/libraries/{scope}` | `LibrarySnapshot`; `scope` is `me` or `group-{id}` |
| GET | `/libraries/{scope}/games` | `LibraryPage`: one filtered, sorted page (parameters below) |
| GET | `/libraries/{scope}/recent` | `RecentAddition[]`, one per game, max 20: additions after an account's first sync, then initial imports; newest first within each. `?hideObscure=true` leaves out obscure games (D30) before the cut to 20 |
| GET | `/games/{id}?scope=` | `GameDetail` as seen from that scope |
| PUT | `/games/{id}/hidden` | hide from my group views |
| DELETE | `/games/{id}/hidden` | unhide |

```ts
type Person = { userId: number; displayName: string; avatarHue: number };

type Library = {
  scope: string;                    // "me" | "group-12"
  kind: "personal" | "group";
  groupId: number | null;
  name: string;                     // group name; personal is localized by the client
  members: Person[];                // personal: just me
};

// The library of a snapshot or page, with game counts.
type LibrarySummary = Omit<Library, "members"> & { members: (Person & { gameCount: number })[]; gameCount: number };

type GameCard = {
  id: number;
  title: string;
  sortTitle: string;
  coverUrl: string | null;          // portrait
  heroUrl: string | null;           // landscape
  owners: { userId: number; stores: Store[] }[];
  mine: boolean;                    // I own it in at least one store
  myStores: Store[];
  playtimeMinutes: number | null;   // sum over owners in scope; null if no store reports it
  lastPlayedAt: string | null;      // latest over owners in scope
  genres: string[];
  releaseYear: number | null;
  summary: string | null;           // game description
  releaseDate: string | null;       // YYYY-MM-DD
  obscure: boolean;                 // true when IGDB recognition is minimal and no visible owner played >=10h or within 180d (D30)
};

type LibrarySnapshot = {
  summary: LibrarySummary;
  games: GameCard[];
  generatedAt: string;
};

type LibraryPage = {
  summary: LibrarySummary;          // the same as in the snapshot
  counts: { all: number; mine: number; missing: number; everyone: number }; // over the base set
  presentStores: Store[];           // stores present in the base set
  obscureCount: number;             // obscure games in the scope, hidden or not
  total: number;                    // size of the base set: all games, minus obscure ones with hideObscure
  filteredTotal: number;            // games matching every filter
  games: GameCard[];                // this page only
  offset: number;
  limit: number;
  hasMore: boolean;
  nextOffset: number | null;
};

type RecentAddition = {
  gameId: number; title: string;
  heroUrl: string | null; coverUrl: string | null;
  userId: number; store: Store;     // the most recent ownership shown for this game
  userIds: number[];                // members who added it consecutively with no other game in between (newest first; userIds[0] === userId)
  addedAt: string;                  // when a sync first saw that ownership (UTC)
};

type OwnerEntry = {
  store: Store;
  accountName: string | null;       // only for my own accounts
  playtimeMinutes: number | null;
  lastPlayedAt: string | null;
  launchUrl: string | null;         // only for my own entries
};

type GameDetail = GameCard & {
  owners: { userId: number; displayName: string; avatarHue: number; entries: OwnerEntry[] }[];
  storeLinks: { store: Store; url: string }[];
  hiddenByMe: boolean;
  myPlaytimeMinutes: number | null; // the caller's own non-missing ownerships, any scope, hidden or not; null if none reports playtime
  timeToBeat: {
    hastily: number | null;         // average seconds to reach the credits
    normally: number | null;        // average seconds with some extras
    completely: number | null;      // average seconds for 100% completion
    count: number;                  // total IGDB submissions
    source: "igdb";
  } | null;                         // unchecked, no submissions, or no positive duration
};
```

### `/libraries/{scope}/games` parameters

All are optional; an empty value counts as unset. An invalid value is `400 invalid_query`.

| Parameter | Values | Meaning |
|---|---|---|
| `limit` | integer, default `60` | Page size, clamped to `1..200` |
| `offset` | integer `>= 0`, default `0` | Games to skip; past the end gives `games: []` |
| `own` | `all` (default), `mine`, `missing`, `everyone` | `missing` = in the group but not mine, `everyone` = every member owns it. Ignored in `me` |
| `stores` | comma-separated `Store` | Owned in any of these |
| `owners` | comma-separated user ids | Owned by any of these members. Ignored in `me` |
| `q` | text | Substring of title, sort title or a genre; ignores case and accents (`ı`, `İ` and `i` are equal) |
| `sort` | `title` (default), `recent`, `playtime` | `recent` and `playtime` are descending. Titles break ties (accents and case ignored, numbers by value), then the id, so pages do not overlap |
| `locale` | `en` (default), `tr` | Alphabet used to order titles |
| `hideObscure` | `true`, `false`, `1`, `0` | Leave obscure games out of the base set (D30). The web app passes `user.hideObscure` from **Settings → Preferences** |

Offsets are not a snapshot: a sync between two requests can shift them, so a client appending pages should drop ids it already has.

## Giveaways

`GET /api/v1/giveaways?scope=me|group-{id}&mature=0|1` requires a session. Scope defaults to `me`. Unknown scopes and groups the caller cannot access return `404 not_found`, including when giveaways are unconfigured. Mature giveaways are excluded by default. An invalid `mature` value returns `400 invalid_query`.

```ts
type GiveawaySource = "itad" | "epic" | "amazon_luna";

type GiveawayList = {
  configured: boolean;
  updatedAt: number | null;
  refreshing: boolean;
  unownedCount: number;
  sources: { id: GiveawaySource; enabled: boolean; updatedAt: number | null; ok: boolean; nextSwitchAt: number | null }[];
  giveaways: {
    id: number;
    source: GiveawaySource;
    redeemStore: Store | null;
    requires: "prime" | null;
    title: string;
    shop: { id: number | null; name: string; store: Store | null } | null;
    url: string;
    detailsUrl: string;
    mature: boolean;
    publishedAt: number;
    expiresAt: number | null;
    note: string | null;
    games: {
      itadId: string | null;
      title: string;
      type: "game" | "dlc" | "package" | null;
      drmFree: boolean;
      boxart: string | null;
      banner: string | null;
      gameId: number | null;
      ownedByMe: boolean;
      owners: { userId: number; displayName: string; avatarHue: number }[];
    }[];
  }[];
};
```

All giveaway timestamps are UTC Unix seconds. `configured` is true when at least one source is enabled. `updatedAt` is the most recent successful non-empty refresh. With all sources disabled, it is null and the list is empty. `sources` always contains the three known source IDs. Each source's `updatedAt` is its last successful non-empty refresh, if any. `ok` is true when that source is enabled and its last refresh applied a non-empty snapshot. Failed and empty refreshes preserve the last applied rows. `nextSwitchAt` is when the source's next offer is due (Epic only, otherwise null); it is in the past while the server still waits for that offer, for up to 24 hours. A read never waits for a store, but it queues an Epic refresh when the snapshot is older than 10 minutes or an offer is overdue. `refreshing` is true while an Epic refresh is queued or running, so ask again after a few seconds. Responses are sent with `Cache-Control: private, no-store`. Active giveaways are ordered by earliest expiry, with no expiry last, then by newest publication.

The giveaway `id` is an opaque local integer. `shop.store` identifies the shop hosting the promotion and `redeemStore` identifies where the game can be redeemed. Luna uses `shop: {id: null, name: "Prime Gaming", store: "amazon"}` and `requires: "prime"`. ITAD supplies `games[].itadId`. For Epic and Luna that field is null.

`unownedCount` counts de-duplicated giveaways with at least one game the caller does not own, including games without a local match. `ownedByMe` counts the viewer's non-missing ownership even when they hid that game from groups. `owners` lists visible owners in the requested library scope after filtering out missing ownerships, disabled members and games each owner hid from group views. Artwork fields hold signed image proxy paths.

Show credit to **IsThereAnyDeal** when the results contain an ITAD giveaway. `detailsUrl` opens the source's page, and the HTTPS claim `url` preserves ITAD affiliate tags.

## Store accounts

| Method | Path | Notes |
|---|---|---|
| GET | `/accounts` | `StoreAccount[]` (mine) |
| POST | `/accounts/link/{store}` | `LinkStart` |
| POST | `/accounts/link/{store}/complete` | `{flowId, input}` for paste flows; returns `StoreAccount` |
| GET | `/accounts/link/steam/callback?flow=` | Steam OpenID return URL. Needs the session cookie; always answers `303` to the SPA: `/accounts?linked=steam` or `/accounts?error=<code>` |
| POST | `/accounts/{id}/sync` | 202 with the `StoreAccount` (`syncing`); 429 `sync_cooldown` with `retryAfter` (seconds, also `Retry-After`) during the 5-minute cooldown |
| PUT | `/accounts/{id}/steam-api-key` | `{apiKey}`; validated against Steam before saving; returns the `StoreAccount` and starts a sync |
| DELETE | `/accounts/{id}/steam-api-key` | returns the `StoreAccount` and starts a sync |
| DELETE | `/accounts/{id}` | 204; unlinks (Amazon devices are deregistered best effort) and deletes credentials and ownerships |

Link flow details. `POST /accounts/link/{store}` replaces any open flow of that store. A flow lives 15 minutes, belongs to the user who started it and is single-use (the Steam callback consumes it at once; a paste flow ends on success or any error except `invalid_input`, so a mistyped paste can be retried). `complete` answers with the `StoreAccount` and starts the first sync. Paste endpoint errors: `400 invalid_input`, `400 link_expired`, `400 wrong_flow` (Steam has no paste step), `409 account_linked_elsewhere`, `429 rate_limited`, `502 upstream_error`. Callback `error` codes: `session_required`, `link_expired`, `invalid_input`, `account_linked_elsewhere`, `store_unavailable`, `link_failed`. Steam linking is available only when `GGL_BASE_URL` is set (`400 store_unavailable` otherwise). API key errors: `400 invalid_api_key`, `400 api_key_cannot_read_library`, `400 not_steam_account`.

Account `status` / `statusCode`: `ok`; `warning` with `private_profile` (library hidden) or `empty_fetch` (the store returned nothing, existing data kept); `needs_reauth` with `needs_reauth` or `credentials_unreadable`; `error` with `sync_failed` or `store_unavailable`. `lastError` is a fixed user-safe sentence, never store error text.

```ts
type StoreAccount = {
  id: number; store: Store; displayName: string;
  status: "ok" | "warning" | "needs_reauth" | "error";
  statusCode: string | null;        // e.g. "private_profile", "empty_fetch"
  lastError: string | null;
  lastSyncAt: string | null; lastSuccessAt: string | null;
  syncing: boolean; itemCount: number;
  manualSyncAvailableAt: string | null;
  hasOwnApiKey: boolean;            // Steam only
};

type LinkStart = {
  flowId: string;
  mode: "redirect" | "paste";
  url: string;
  pasteHint: string | null;         // i18n key for paste instructions
};
```

## Groups and invites

Responses are objects with a named envelope (`{"groups": [...]}`, `{"group": {...}}`, `{"invites": [...]}`, `{"users": [...]}`). Non-members get `404 not_found` for every group resource; members who are not the owner get `403 forbidden` for owner actions.

| Method | Path | Notes |
|---|---|---|
| GET | `/groups` | `{groups: Group[]}`, join order, each with my role and `memberCount` |
| POST | `/groups` | `{name}` (1 to 64 chars); creator becomes owner; 201 `{group}` |
| GET | `/groups/{id}` | `{group}` with `members`; members only |
| PATCH | `/groups/{id}` | owner: `{name}`; returns `{group}` |
| DELETE | `/groups/{id}` | owner only; 204 |
| POST | `/groups/{id}/members` | owner: `{username}` sends a consent-based join request; always returns `202 {"status": "sent"}` for valid, nonexistent, disabled, already-pending or already-member usernames (no username enumeration); `400 username_length` / `username_chars` for malformed input |
| DELETE | `/groups/{id}/members/{userId}` | owner removes, or any member leaves (own id); the owner gets `owner_must_transfer` 409 unless alone, in which case the group is deleted; 204 |
| POST | `/groups/{id}/owner` | owner: `{userId}` transfers ownership to a member; the old owner stays a member; returns `{group}`; `member_not_found` 404, `already_owner` 409 |
| GET | `/group-requests` | `{requests: GroupJoinRequest[]}`: pending incoming join requests for the signed-in user whose inviter is still an enabled owner of the group, newest first |
| POST | `/group-requests/{id}/accept` | target user only: joins the group inside a transaction (verifying group, target and inviter authority), sets `defaultGroupId` if null (D4), deletes the request; returns `200 {group}` (summary); `404 not_found` otherwise |
| POST | `/group-requests/{id}/decline` | target user only: deletes the pending request without joining; `204`; `404 not_found` otherwise |
| GET | `/groups/{id}/invites` | owner: `{invites: Invite[]}` (never tokens) |
| POST | `/groups/{id}/invites` | owner: `{maxUses (1-50), expiresInHours (1-720)}`; 201 `{url, invite}`; the URL is shown once |
| DELETE | `/groups/{id}/invites/{inviteId}` | owner; idempotent; 204 |
| GET | `/invites/{token}` | public: `{kind, groupName, valid}`; every invalid link is `{null, null, false}` |
| POST | `/invites/{token}/accept` | signed in: join the invite's group, 200 `{group: {id, name}}`; instance invites give `instance_invite` 409 |
| POST | `/invites/{token}/signup` | `{username, displayName, email, password}`; registers the Kratos identity, creates the user (`invitedBy` recorded) and joins the group for group invites; 201 `{user}`. It does not sign in: the client starts a login flow next. Only with the bundled Kratos, otherwise `403 registration_disabled` |

```ts
type Group = {
  id: number; name: string; role: "owner" | "member";   // my role
  memberCount: number; createdAt: string; joinedAt: string;
  members?: { userId: number; displayName: string; avatarHue: number;
              role: "owner" | "member"; joinedAt: string }[];  // GET/POST/PATCH single group
};
type GroupJoinRequest = {
  id: number;
  groupId: number;
  groupName: string;
  invitedBy: { userId: number; displayName: string; avatarHue: number };
  createdAt: string;
};
type Invite = {
  id: number; status: "active" | "expired" | "revoked" | "used";
  maxUses: number; useCount: number; expiresAt: string;
  revokedAt: string | null; createdAt: string; createdBy: string;
  kind: "instance" | "group";
  groupId: number | null;        // group invites
  groupName: string | null;      // set by GET /admin/invites?kind=group|all
};
```

Invite URLs are `GGL_BASE_URL` + `/invite/<token>` (the path alone when no base URL is configured). A dead link (unknown, expired, revoked, used up) is `404 invite_invalid` on accept and signup. Failed attempts count against a per-IP budget of their own (`429 rate_limited`), separate from login's, so spraying invite links cannot lock logins out. An invite is only usable while its creator still holds the authority it was minted with: a group invite needs a creator who still exists, is enabled and still owns the group; an instance invite needs an enabled admin. Otherwise it behaves like a dead link (`404 invite_invalid`, preview `valid: false`). Disabling or deleting a user revokes their invites; transferring a group's ownership (or deleting its owner) revokes that group's invites, so the new owner creates fresh ones. Pending username join requests follow the same authority rules: none of the target's library is exposed until they accept, there is no owner-side pending list (to prevent username enumeration), ownership transfer or disabling/deleting the inviter or target removes affected requests, and joining via a group invite link cleans up any redundant pending request for that group.

Default group (D4): a user's first joined group becomes `defaultGroupId` when it is null. When they leave, are removed from, or lose (group deleted) their default group, it moves to their earliest-joined remaining group, or null. `PATCH /me` accepts `defaultGroupId` (a group I belong to, or null); anything else is `400 default_group_invalid`.

## Admin

All admin routes need the admin role (`403 forbidden` otherwise).

| Method | Path | Notes |
|---|---|---|
| GET | `/admin/users` | `{users: AdminUser[]}` |
| PATCH | `/admin/users/{id}` | `{disabled}`; returns `{user}`; `last_admin` 409 for the last enabled admin, `cannot_disable_self` 409; disabling locks the user out at once and revokes their invites. Roles come from Kratos (D34) |
| DELETE | `/admin/users/{id}` | 204; removes the user's data here, not their Kratos identity, so signing in again starts an empty account; `cannot_delete_self` / `last_admin` 409; their linked store accounts are unlinked at the stores first where the connector supports it (best effort, failures are logged); groups they own pass to the longest-standing other member, or are deleted when nobody else is in them |
| GET | `/admin/invites` | `{invites}`; `?kind=instance` (default, as before), `group` or `all`; other values `400 invite_kind_invalid`. Group invites show their group |
| POST | `/admin/invites` | instance invite `{maxUses, expiresInHours}`; 201 `{url, invite}` once |
| DELETE | `/admin/invites/{id}` | revokes any invite, instance or group; idempotent; 204; unknown id `404 not_found` |
| POST | `/admin/giveaways/refresh` | CSRF required. Returns `200 {configured, queued}` immediately. `queued` is false when all sources are disabled or the five-minute manual cooldown is active. A queued Epic refresh starts at least a minute after the previous one. |
| GET | `/admin/settings` | `{[key]: {value, locked, source}}`; `source` is `env`, `file`, `db` or `default` |
| PATCH | `/admin/settings` | `{[key]: value \| null}`; null resets to the default; unknown key `unknown_setting` 400, invalid value `setting_invalid` 400, env-set or env-only key `setting_locked` 409; all-or-nothing |

```ts
type AdminUser = {
  id: number; username: string; displayName: string; role: "admin" | "user";
  avatarHue: number; invitedBy: number | null; createdAt: string;
  disabled: boolean; disabledAt: string | null; groupCount: number;
};
```

Settings keys: `giveaway.sources` (locked comma-separated string of enabled source IDs, empty when all are disabled), `sync.interval` (duration string such as `"12h"`, 15m to 720h, editable, set by `GGL_SYNC_INTERVAL` or the `sync_interval` config file key), `igdb.client_id` (env only), `steam.api_key`, `igdb.client_secret`, `steamgriddb.api_key` and `itad.api_key` (secrets, env only; value is `{"set": boolean}`, never the secret). Precedence is environment > config file > admin panel > default, so a key set by the environment or the file reports that `source` and is `locked`, and PATCH returns `setting_locked` for it. Env-only keys are always locked and report `env` when set or `default` when unset. A panel change to `sync.interval` applies to the next scheduled sync without a restart.

Sync and catalog routes:

| Method | Path | Notes |
|---|---|---|
| GET | `/admin/sync` | every store account with its status, for the sync overview; see `AdminSyncAccount` below |
| GET | `/admin/games` | `?q=&limit=`; `{games: AdminGame[]}` sorted by title. `q` matches game titles, store product titles and (as a number) the game id; empty `q` lists all. `limit` 1 to 100 (default 30), else `400 limit_invalid` |
| POST | `/admin/games/merge` | `{targetId, sourceIds}` (1 to 50 ids, duplicates ignored, never the target); moves every product of the sources to the target, locks them (`matchSource: "manual"`), moves the sources' hidden rows to the target and deletes the sources. Returns `{game}` (the target). Bad ids `400 merge_invalid`, unknown game `404 not_found` |
| POST | `/admin/products/{id}/split` | moves a product out of its game into a new canonical game and locks it. Returns `{game, previous}`: the new game and the game it left (`null` when the product was alone, in which case it is only locked). Unknown product `404 not_found` |

All three require the admin role and, for POST, the CSRF header like every other mutating route.

```ts
type AdminProduct = {
  id: number; store: Store; storeProductId: string; title: string;
  matchSource: "igdb" | "title" | "new" | "manual" | null; locked: boolean;
};
type AdminGame = {
  id: number; title: string;
  igdbId: number | null;            // null: only known from the stores
  metadataSource: "igdb" | "store";
  coverUrl: string | null;          // signed image-proxy URL
  products: AdminProduct[];
};
```

```ts
type AdminSyncAccount = {
  id: number; userId: number; username: string; userDisplayName: string;
  store: Store; displayName: string;
  status: "ok" | "warning" | "needs_reauth" | "error"; statusCode: string | null;
  lastError: string | null; lastSyncAt: string | null; lastSuccessAt: string | null;
  nextSyncAt: string; itemCount: number; syncing: boolean;
};
```

## Error codes

Errors are `{"error": {"code", "message"}}`; the status tells the client what to do, the code what to say. `message` is a safe English fallback sentence — the SPA keeps its own EN/TR copy per code and never shows raw server text. Codes are stable `snake_case` strings, so a client switches on the code, not the status. Anything unlisted is `500 internal`.

### Auth

| Status | Code | When |
|---|---|---|
| 400 | `password_invalid`, `password_too_short`, `password_too_long`, `password_rejected`, `email_invalid`, `registration_rejected`, `username_length`, `username_chars`, `display_name_length`, `display_name_chars` | sign-up; `password_rejected` and `registration_rejected` are Kratos's own refusals |
| 400 | `locale_invalid`, `theme_invalid`, `avatar_hue_invalid`, `default_group_invalid` | `PATCH /me` value is not allowed (the group must be one the caller belongs to) |
| 401 | `unauthenticated` | no active Kratos session on a signed-in route |
| 403 | `second_factor_required` | the session still needs the second step (`?aal=aal2`) |
| 403 | `account_disabled` | an admin disabled this user here |
| 403 | `account_link_conflict` | several existing users match this identity; the operator decides with `ggl link-user` |
| 403 | `registration_disabled` | sign-up from an invite with a central Kratos |
| 403 | `forbidden` | signed in but not an admin (admin routes, owner actions) |
| 403 | `csrf_invalid` | unsafe method without a valid `X-CSRF-Token`; the client re-reads `/auth/me` and retries once |
| 403 | `cross_origin` | unsafe method from a cross-origin browser context |
| 404 | `not_found` | unknown or deliberately hidden resource |
| 409 | `username_taken`, `account_exists` | sign-up with a taken username, or an email or username that Kratos already knows |
| 429 | `rate_limited` | attempt budget spent; `Retry-After` in seconds |
| 503 | `auth_unavailable` | Kratos cannot be reached; no request is let through |

### Accounts, linking and sync

| Status | Code | When |
|---|---|---|
| 400 | `invalid_store` | unknown `{store}` in the path |
| 400 | `wrong_flow` | `complete` called for Steam, which has no paste step |
| 400 | `store_unavailable` | the store is disabled on this server, or Steam linking without `GGL_BASE_URL` |
| 400 | `not_steam_account` | Steam API key sent for a non-Steam account |
| 400 | `link_expired` | the link flow expired or was already consumed |
| 400 | `invalid_input` | the store rejected the pasted value |
| 400 | `invalid_api_key` | Steam did not accept the API key |
| 400 | `api_key_cannot_read_library` | the key belongs to a different Steam account than the linked one |
| 404 | `not_found` | account does not exist or belongs to someone else |
| 409 | `account_linked_elsewhere` | this store account is already linked to another user |
| 429 | `rate_limited` | the store is rate limiting requests (no `Retry-After`) |
| 429 | `sync_cooldown` | manual sync inside the 5-minute cooldown; `retryAfter` seconds in the body and the same value in `Retry-After` |
| 502 | `upstream_error` | the store could not be reached or answered unexpectedly |

`GET /accounts/link/steam/callback` never returns JSON: it redirects `303` to `/accounts?linked=steam` or `/accounts?error=<code>` with `session_required`, `link_expired`, `invalid_input`, `account_linked_elsewhere`, `store_unavailable` or `link_failed`.

Account `status` / `statusCode` — fixed pairs written by the sync engine:

| status | statusCode | Meaning |
|---|---|---|
| `ok` | `null` | last sync succeeded |
| `warning` | `private_profile` | the store says the library is private; existing data kept |
| `warning` | `empty_fetch` | the store returned no games; existing data kept (D13) |
| `needs_reauth` | `needs_reauth` | the store refused the saved sign-in |
| `needs_reauth` | `credentials_unreadable` | the stored credentials could not be decrypted |
| `error` | `sync_failed` | the fetch or the apply failed |
| `error` | `store_unavailable` | the connector for that store is not registered |

A store rate limit during a background sync changes nothing but the next attempt; the status and status code stay as they were.

### Groups and invites

| Status | Code | When |
|---|---|---|
| 400 | `group_name_length`, `group_name_chars` | group name is not 1 to 64 characters without control characters |
| 400 | `invite_max_uses_invalid`, `invite_expiry_invalid` | max uses not 1 to 50, expiry not 1 to 720 hours |
| 403 | `forbidden` | member who is not the owner calls an owner action |
| 404 | `not_found` | no such group or join request, or the caller is not authorized to see it (indistinguishable on purpose) |
| 404 | `member_not_found` | the target is not in the group |
| 404 | `invite_invalid` | dead link: unknown, malformed, expired, revoked, used up, or its creator lost the authority it was minted with |
| 409 | `already_member` | that person is already in the group (group invite accept) |
| 409 | `already_owner` | that person already owns the group |
| 409 | `owner_must_transfer` | the owner tried to leave a group that still has other members |
| 409 | `instance_invite` | `accept` on an instance invite (it creates accounts instead) |
| 429 | `rate_limited` | the invite-attempt budget for this IP is spent; `Retry-After` |

### Admin

| Status | Code | When |
|---|---|---|
| 400 | `role_invalid` | `role` is not `admin` or `user` |
| 400 | `unknown_setting` | PATCH `/admin/settings` names a key that does not exist |
| 400 | `setting_invalid` | value does not fit the setting (duration format or range) |
| 400 | `invite_kind_invalid` | `GET /admin/invites?kind=` is not `all`, `instance` or `group` |
| 400 | `limit_invalid` | `GET /admin/games?limit=` is not an integer from 1 to 100 |
| 400 | `merge_invalid` | merge without sources, with more than 50, with an id below 1 or with the target among the sources |
| 403 | `forbidden` | caller is not an admin |
| 404 | `not_found` | unknown user or invite id |
| 409 | `last_admin` | demoting, disabling or deleting the last enabled admin |
| 409 | `cannot_disable_self`, `cannot_delete_self` | an admin targeting their own account |
| 409 | `setting_locked` | the key comes from the environment or the config file |
