# Architecture

GeekGameLibrary is one Go binary that serves a JSON API, an embedded React single-page app, and a signed image proxy, backed by one SQLite file. Decisions behind this design are in [decisions.md](decisions.md).

```
browser ──► /api/v1/*   JSON API (Kratos session cookie + CSRF)
        ──► /_auth/*    Ory Kratos public API, allowlisted (bundled Kratos only)
        ──► /img/*      signed image proxy (no session, cacheable)
        ──► /*          embedded SPA (index.html fallback)

Go binary ─┬─ httpapi ── auth, users, invites, groups, library, accounts, admin
           ├─ sync ───── scheduler ─► stores/{steam,epic,gog,amazon}
           ├─ matching ─ IGDB client + title normalizer
           ├─ giveaways ─ scheduled snapshots and library ownership ─► ITAD, Epic, Amazon Luna
           ├─ imgproxy
           ├─ kratos ─── /sessions/whoami ─► bundled or central Ory Kratos
           └─ db (SQLite, WAL) ── /data/ggl.db
```

## Repository layout

```
cmd/ggl/                 main package: flags, config load, wiring, graceful shutdown
internal/
  config/                config file + env loading, validation, lock tracking for the admin panel
  crypto/                AES-256-GCM sealing, HKDF subkeys (token encryption, image signing, CSRF)
  db/
    migrations/          goose SQL migrations (embedded)
    queries/             sqlc query files
    sqlc/                generated code (do not edit)
  auth/                  session check and cache, account linking, CSRF, rate limiting
  kratos/                Ory Kratos client (whoami, registration)
  users/ groups/ invites/
  library/               unified, personal and group library queries and filters
  stores/                connector interface, shared types, registry
    steam/ epic/ gog/ amazon/
  safe/                  recovers panics in background goroutines
  textfold/              case and accent folding for search
  sync/                  scheduler, per-account runner, sync-safety rules
  matching/              IGDB client, normalization, match/merge/split
  itad/                  IsThereAnyDeal API client and rate limiting
  giveaways/             source adapters, giveaway snapshots, deduplication and ownership lookups
  imgproxy/              URL signing, allowlist, streaming fetch
  httpapi/               router, middleware, handlers, error mapping
  httpjson/              shared JSON response/decoding helpers and the error shape
web/                     Vite + React app; `web/embed.go` embeds `web/dist`
kratos/                  configuration and account script of the bundled Ory Kratos
docs/                    decisions, architecture, roadmap, legacy notes
.github/workflows/       CI, image publish, upstream watch
```

Generated code (`internal/db/sqlc`) is committed. Tools (`sqlc`, `goose`) are pinned with Go `tool` directives in `go.mod`.

## Data model

All ids are integers unless noted. Timestamps are UTC Unix seconds.

| Table | Purpose | Key columns |
|---|---|---|
| `users` | Accounts | `username` (unique, case-insensitive), `display_name`, `kratos_id` (unique, null until linked), `role` (`admin`/`user`, mirrors Kratos), `locale`, `theme`, `default_group_id`, `hide_obscure`, `disabled_at` |
| `invites` | Instance and group invites | `token_hash`, `kind` (`instance`/`group`), `group_id`, `created_by`, `expires_at`, `max_uses`, `use_count` |
| `groups` | Sharing groups | `name`, `created_by` |
| `group_members` | Membership | PK (`group_id`, `user_id`), `role` (`owner`/`member`), `joined_at` |
| `group_join_requests` | Pending username join invitations | `group_id`, `target_user_id`, `invited_by`, `created_at`; unique (`group_id`, `target_user_id`) |
| `store_accounts` | Linked store accounts | `user_id`, `store`, `external_id`, `display_name`, `status` (`ok`/`warning`/`needs_reauth`/`error`), `last_sync_at`, `last_error`, `next_sync_at`, `item_count`; unique (`store`, `external_id`) |
| `store_credentials` | Encrypted secrets per account | PK `account_id`, `ciphertext`, `key_version`, `expires_at` |
| `pending_auth` | In-flight link flows (PKCE verifier, device serial, OpenID nonce) | `user_id`, `store`, `ciphertext`, `expires_at` |
| `games` | Canonical games | `title`, `sort_title`, `normalized_title`, `igdb_id` (unique, nullable), `summary`, `genres` (JSON), `release_date`, artwork URLs, IGDB recognition counts (`igdb_rating_count`, `igdb_critic_count`, `igdb_hypes`, `igdb_age_ratings_count`), IGDB completion estimates in seconds (`ttb_hastily_s`, `ttb_normally_s`, `ttb_completely_s`), submission count (`ttb_count`, NULL until fetched) and `ttb_checked_at` |
| `store_products` | A product in one store's catalog | unique (`store`, `store_product_id`), `title`, `game_id`, `match_source` (`igdb`/`title`/`new`/`manual`), `match_locked`, store artwork URLs, `launch_ref`, `store_url`, `external_ids` (JSON, connector ids for IGDB), `igdb_id` (what IGDB resolved them to), `igdb_checked_at` |
| `ownerships` | Account owns product | PK (`account_id`, `product_id`), `playtime_minutes`, `last_played_at`, `first_seen_at`, `missing_since` |
| `hidden_games` | User hides a game from group views | PK (`user_id`, `game_id`) |
| `giveaways` | Source snapshots of free-to-keep offers (D32) | Integer primary key, unique `(source, external_id)`, shop and redemption store, claim and details URLs, active window, `last_seen_at`, `missing_since` |
| `giveaway_games` | Games included in each giveaway | PK (`giveaway_id`, `position`), nullable ITAD UUID, store product IDs, artwork URLs, nullable canonical `game_id` |
| `itad_games` | Cached shop ID lookup results, including misses | ITAD UUID `itad_id`, `shop_ids` (JSON), `checked_at` |
| `giveaway_sync` | Giveaway refresh health | Primary key `source`, last successful `updated_at`, nullable `last_error` code, `next_switch_at` (when Epic's next offer is due, in the past while the server waits for it), `next_switch_offer` (the ID announced for that time, null when the time is only the end of the last offer) |
| `user_oidc_identities` | Identities from the former OIDC sign-in, read only to link accounts (D34) | PK (`issuer`, `subject`), `user_id`, `email`, `created_at` |
| `settings` | Admin-panel runtime settings | `key`, `value` (JSON) |

Visibility rule: a game is visible in group G to a member when at least one member of G owns it through a non-missing ownership and that owner has not hidden it. A user's own library ignores `hidden_games`.

## Store connectors

Each store implements one interface in `internal/stores`:

```go
type Connector interface {
    Store() Store
    // Starts a link flow. Returns either a redirect URL (Steam OpenID) or
    // paste instructions plus a sign-in URL (Epic, GOG, Amazon). Any state
    // that must survive until completion goes into pending_auth.
    BeginLink(ctx context.Context, req BeginLinkRequest) (LinkStart, error)
    // Finishes the flow from the callback or pasted value and returns the
    // account identity plus credentials to encrypt and store.
    CompleteLink(ctx context.Context, req CompleteLinkRequest) (LinkedAccount, error)
    // Lists owned products. May return refreshed credentials, which the
    // caller persists before using the result.
    FetchLibrary(ctx context.Context, acct AccountRef, creds Credentials) (LibraryResult, error)
}
```

Errors are classified so sync can react: `ErrNeedsReauth`, `ErrRateLimited`, `ErrPrivateProfile`, transient network errors and permanent errors.

Ported code (Epic from legendary, GOG from heroic-gogdl, Amazon from nile) carries a header comment naming the upstream repository, file and commit. Those references feed the upstream-watch workflow.

## Sync

- The scheduler wakes every minute and runs accounts whose `next_sync_at` has passed. Concurrency is bounded globally and limited to one run per account.
- A run fetches the library, persists refreshed credentials first, then upserts `store_products` and `ownerships` in one transaction.
- Sync safety (D13): a failed or empty fetch for an account that had items changes nothing except status. Rows absent from a successful non-empty fetch get `missing_since`; they are hidden from views and purged after 30 days.
- After a sync, newly seen products are queued for matching. Matching never blocks a sync.

## Matching

Order of rules for one product (`internal/matching`):

0. `match_locked` products are never touched (no lookup, no move, no write).
1. IGDB, by id: the connector's `ExternalIDs` (stored in `store_products.external_ids`) are looked up in IGDB `external_games`.
2. IGDB, by title, for products without an id hit: games are asked for by slug and name in batches; the background job also searches titles that had no candidate (a sync never does, so its misses stay unchecked for the job). DLC, bundles and the like are ignored, editions collapse to their `version_parent` (two hops), and a title that matches several different games resolves to none unless only one is on PC.

   On a hit (1 or 2) the product gets `match_source = 'igdb'` and:
   - a game with that `igdb_id` exists: the product joins it;
   - otherwise the product's current game adopts the id when it has none and none of its other products resolved to a different IGDB game;
   - otherwise a same-title game without an id adopts it, if it has no locked product and none resolved elsewhere;
   - otherwise the product moves to a new game that carries the id.

   Other such same-title games are absorbed (unless a second IGDB game shares the title), so the result does not depend on sync order. A game left without products is deleted; its `hidden_games` rows move to the game the product went to. Products with a hit are applied before the rest of their batch.
3. No IGDB hit (or no credentials, or IGDB unreachable): a product without a game joins the game with the same normalized title (case, punctuation, edition suffixes, trademark symbols, roman numerals), `match_source = 'title'`. Games backed by IGDB win ties, then games without locked products.
4. Otherwise a game is created from the product, `match_source = 'new'`.

After a sync and after each background pass, duplicate games without an id, locked product or resolved product are merged into the single IGDB game known by their title (`normalized_title` or `igdb_normalized_title`, IGDB's own name), else into the oldest of them.

The pipeline is idempotent: re-running it with the same IGDB answers changes nothing. An existing placement is only changed when IGDB says something else or duplicate reconciliation applies.

Progress is stored in the database, so it survives restarts: `store_products.igdb_checked_at` (NULL: never looked up), `store_products.igdb_id` (what the ids resolved to) and `games.metadata_updated_at`. `internal/matching` runs inside the sync (`MatchUnmatched` after each run: IGDB for new products, title fallback if IGDB fails) and as a background job (`Service.Run`) that looks up every unlocked, never-checked product in batches of 100, re-checks products IGDB did not know 30 days ago, and refreshes IGDB metadata (`summary`, `genres`, `release_date`, `cover_url`, `hero_url`, `metadata_source = 'igdb'`, plus the recognition counts `igdb_rating_count`, `igdb_critic_count`, `igdb_hypes`, `igdb_age_ratings_count` used by D30) of games older than 30 days (or missing recognition counts). A failed batch ends the IGDB part of the pass and is retried after 15 minutes; nothing is marked checked on failure. SteamGridDB banners run after it either way: a title that fails waits six hours, and three failures in a row end the pass. Without `GGL_IGDB_CLIENT_ID` and `GGL_IGDB_CLIENT_SECRET` one info line is logged and only the title rules run.

The same metadata pass fetches IGDB completion times for matched games when their metadata is due or `ttb_checked_at` is missing or older than 30 days (D33). Games with fresh metadata can receive completion times without a regular metadata request. The pass sends one completion-time request per batch of up to 100 games. A failed request leaves the times and their timestamp untouched and stores the metadata fetched with it. A successful result with no row for a game records zero submissions and NULL times. A wholly empty result preserves cached estimates and records the check, with zero submissions for previously unchecked games.

Library and detail responses read the game row, which holds IGDB art when IGDB has it and the first product's store art otherwise (D15). Artwork URLs always go through the image proxy signer.

`internal/igdb` is the API client: Twitch app token cached and renewed before expiry (and once on a 401), at most 4 requests per second and 8 open requests, Apicalypse values escaped, response size capped, cross-origin redirects refused, errors without response bodies. Lookups are batched per `external_game_source` (50 uids per request). `docs/legacy-notes.md` lists which store ids map to which IGDB source.

Admin merge and split (`POST /admin/games/merge`, `POST /admin/products/{id}/split`) move products, set `match_source = 'manual'` and `match_locked`, so automation never undoes them. A merge also moves the sources' `hidden_games` rows to the target (duplicates ignored), deletes the emptied sources and, when the target has no `igdb_id`, adopts the first source's. A split of a product that is alone in its game only locks it.

## Giveaway sync

Each source has its own worker and schedule (`internal/giveaways/schedule.go`), so a slow source never delays another. ITAD and Luna refresh hourly. Epic refreshes every 30 minutes, and every 5 minutes from 15:00 to 18:00 UTC because it normally switches at 11:00 New York time. The next switch is the earliest announced start, or the end of the last running offer when nothing is announced. It is stored in `giveaway_sync` with the ID of the announced offer. Epic is checked 5 seconds after that time and then every 2 minutes until the offer is there, for at most 24 hours. Announced offers are often placeholders with another ID, so any offer that started at the switch (or up to 5 minutes before it) ends the wait, as does the announced offer itself whenever it started. A new start date for the same ID moves the switch. Failed fetches, restarts, offers that were already running, and answers that no longer list the announced offer do not end the wait. Epic is also checked every 2 minutes after the last running offer ended, even if the next announcement is later; the API then reports the announced time, so the page does not call a game late that nobody announced.

`GET /giveaways` queues an Epic refresh, without waiting for it, when the snapshot is older than 10 minutes or an offer is overdue. Concurrent readers share one refresh, and Epic refreshes always start at least a minute apart. The response tells the web app when to look again: after 5 seconds while a refresh runs, every 30 seconds while an offer is overdue, 10 seconds after the next switch or expiry, and otherwise every 5 minutes. Hidden tabs pause and catch up on focus.

An Epic answer that reports errors, or holds a null or unreadable entry, is partial: a giveaway that is absent or unreadable in it stays visible. An offer whose own entry shows that it is not free now (a regular price, an inactive status, or no running free promotion) is hidden after any answer, also when the answer has no giveaway at all.

Each enabled source supplies a normalized snapshot at startup and on its schedule. Admins can queue a manual refresh with a five-minute cooldown between accepted manual requests. If Epic was asked less than a minute ago, its part runs when that minute is over. A non-empty snapshot is applied transactionally per source. A failed or empty fetch records a status code and preserves that source's rows. Expiration is enforced on reads, and rows that expired or went missing at least seven days ago are purged after the source's next successful non-empty refresh.

ITAD reads up to ten pages of 50 giveaways. A full final page signals an incomplete snapshot. Its Steam, GOG and Epic identifiers are looked up in batches and cached for 72 hours. The client sends its API key in the `ITAD-API-Key` header and shares the cooldown from `Retry-After` across requests. Epic reads current zero-price promotions from the public US storefront JSON. Luna uses an in-memory anonymous cookie jar and bootstraps a CSRF token from the regional claims page before one GraphQL request. Authentication or CSRF rejection allows one fresh bootstrap and retry. Both anonymous clients use bounded responses and honor `Retry-After` on HTTP 429.

Ownership resolves Epic games by their `namespace:catalogItemID`, falling back to a unique normalized title (Epic store first, then any store) when no catalog item matches (for example edition promotions and vaulted holiday mystery offers whose offer item is a shared placeholder). Luna resolves a unique normalized title within the redemption store inferred from the claim slug. ITAD uses exact shop IDs followed by a unique normalized title. Reads also resolve giveaway games that were unmatched when the snapshot was stored so newly synced claims show as owned immediately. Reads use the established library visibility rules and suppress cross-source duplicates before computing the count. Claim links are HTTPS, and artwork uses existing signed image proxy hosts.

## HTTP API

- JSON under `/api/v1`. Errors use one shape: `{"error": {"code": "...", "message": "..."}}`. Internal error text never reaches clients.
- Session (D34): the `ory_kratos_session` cookie, set by Ory Kratos. For every request with one, the server calls `KRATOS_INTERNAL_URL/sessions/whoami` with that cookie only and requires `active: true`. Positive answers are cached in memory for 20 seconds under the SHA-256 of the cookie, and parallel requests share one call; failures are never cached. `POST /auth/logout` drops the session and refuses it from then on, even if a parallel check was under way. Without an answer from Kratos the request gets `503 auth_unavailable`. A missing second factor is `403 second_factor_required`.
- Users and roles: `users.kratos_id` finds the user. The first time, an existing user is linked in one transaction, by the id of the former OIDC sign-in or by verified email, or a new one is created. Admin means `metadata_public.role` equals `ADMIN_ROLE_NAME` or a verified email is in `ADMIN_EMAILS`, decided from the same whoami answer. A user disabled in the admin panel is refused whatever Kratos says.
- `/_auth/` proxy: only when `KRATOS_PUBLIC_URL` is a path. It forwards an allowlist of public login, settings, logout and session routes (see [api.md](api.md#signing-in)), only the cookies Kratos owns, and POST bodies only as JSON. Registration and the admin API are unreachable through it.
- CSRF: the token is `base64url(HMAC-SHA256(csrfKey, Kratos session id))`, so it is stateless and bound to one session. `/auth/me` returns it and the SPA keeps it in memory; unsafe methods must echo it in `X-CSRF-Token` (constant-time compare). In addition, every unsafe API request from a cross-origin browser context is rejected using `Sec-Fetch-Site` / `Origin` (Go's `http.CrossOriginProtection`, with the `GGL_BASE_URL` origin trusted); this is the only CSRF defense for anonymous endpoints (invite sign-up, the `/_auth/` proxy). JSON bodies require `Content-Type: application/json`, are capped at 64 KiB and reject unknown fields.
- Request logs never contain an invite token: everything after `/invite/` or `/invites/` is redacted. Sign-up accepts passwords of 10 characters to 256 bytes and usernames of 3 to 32 of `[A-Za-z0-9_.-]`; Kratos applies its own policy on top.
- Login rate limiting covers the bundled Kratos (a central one needs its own) and is in memory, per client IP (IPv6 by /64; 20 free failures) and per IP/username pair (5 free failures). Each further failure locks the key for 30 s doubling up to 15 min; responses are 429 with `Retry-After`. An attempt is reserved before it is forwarded and counts against the budget while in flight, so a parallel burst cannot pass the check before the first failure is recorded: at most free failures + 1 attempts per key run at once, the rest get 429 (`Retry-After: 1`), and a reservation turns into a failure or is released on success. Invalid invite tokens have their own per-IP budget (10 free failures, same backoff), separate from login, so spraying invite links cannot lock logins out. The client address comes from `X-Forwarded-For` (right-most address that is not a trusted proxy) only when the peer is in `GGL_TRUSTED_PROXIES`; `CF-Connecting-IP` is honored on top of that only with `GGL_TRUST_CF_CONNECTING_IP=true`. The server logs a startup warning when `GGL_BASE_URL` is https but no trusted proxy is configured, because every client then shares the proxy's address.
- Invite links and username join requests carry their creator's authority: at use/accept time (inside the consuming transaction) a group invite or join request needs a creator who still exists, is enabled and still owns the group, an instance invite one who is still an enabled admin. Disabling or deleting a user revokes their invites and deletes affected pending join requests, and a group ownership transfer (also on user removal) revokes the group's invites and pending join requests. Submitting a username to `POST /api/v1/groups/{id}/members` creates a pending request without direct membership and returns a uniform `202` response to prevent username enumeration; nothing of the target's library is visible until they accept.
- An hourly janitor deletes expired `pending_auth` rows.
- The SPA is served from the embedded `web/dist`, with an `index.html` fallback for client routes.
- `/healthz` returns liveness; the binary has a `healthcheck` subcommand for container health checks without curl.

## Image proxy

`/img/<sig>/<payload>.<ext>`. The payload is the base64url source URL; the signature is HMAC-SHA256 with a key derived from the master key. The handler checks the signature and the host allowlist, streams the response with a size cap and timeout, never writes to disk, and sets long-lived public cache headers.

## Configuration

Order of precedence: environment > config file > admin-panel setting > default. Values from the environment or file are reported as locked to the admin panel. Environment variables use the `GGL_` prefix, except the Kratos and administrator ones, which are shared with other apps behind the same Kratos.

| Setting | Env | Notes |
|---|---|---|
| Master key | `GGL_MASTER_KEY` | Required. 32 random bytes, base64. Startup fails without a valid key. |
| Public base URL | `GGL_BASE_URL` | Needed for sign-in, invite links and Steam OpenID return URLs. |
| Data dir | `GGL_DATA_DIR` | Default `/data`. |
| Trusted proxies | `GGL_TRUSTED_PROXIES` | Comma-separated IPs/CIDRs of reverse proxies whose `X-Forwarded-For` is trusted for the client IP. Default: none (a startup warning is logged when `GGL_BASE_URL` is https). List only proxies that overwrite this header. |
| Trust CF-Connecting-IP | `GGL_TRUST_CF_CONNECTING_IP`, file key `trust_cf_connecting_ip` | Default `false`. When `true`, trusted proxies' `CF-Connecting-IP` header identifies the client. Enable it only behind Cloudflare (or a proxy that overwrites the header); any other proxy passes a client-supplied value through, which lets an attacker pick their rate-limit identity. Has no effect without `GGL_TRUSTED_PROXIES`. |
| Ory Kratos | `KRATOS_PUBLIC_URL`, `KRATOS_INTERNAL_URL` | Required. Browser and server address of the Kratos public API. A path such as `/_auth` as public URL turns on the built-in proxy and sign-up from invites. |
| Account portal | `PORTAL_SETTINGS_URL` | Optional. The app links there instead of rendering the Kratos settings flow. |
| Administrators | `ADMIN_ROLE_NAME`, `ADMIN_EMAILS` | `metadata_public.role` value (default `admin`) and an optional list of verified addresses. |
| Steam Web API key | `GGL_STEAM_API_KEY` | Instance-wide key. |
| IGDB credentials | `GGL_IGDB_CLIENT_ID`, `GGL_IGDB_CLIENT_SECRET` | Twitch application (environment only). Optional: without both, products are matched by title only. With them, a background job matches every product through IGDB and fills metadata. |
| Giveaway sources | `GGL_GIVEAWAY_SOURCES` / `giveaway_sources` | Comma-separated source IDs. Defaults to `itad,epic,amazon_luna`. |
| IsThereAnyDeal API key | `GGL_ITAD_API_KEY` | Optional, environment only. Required for ITAD. The settings API reports only whether the key is set. |
| Sync interval | `GGL_SYNC_INTERVAL`, file key `sync_interval` | Default `12h`, between 15m and 720h. The admin-panel setting `sync.interval` (same range) applies only when neither the environment nor the file sets it; `internal/settings` is the single runtime source and the sync engine reads the value at every scheduling decision. |

## Frontend

React, Vite, TypeScript, Tailwind CSS, shadcn/ui. TanStack Router for type-safe routes and TanStack Query for server state. i18next for EN and TR. Light and dark themes come from CSS variables and follow the system theme unless the user picks one. The app is built in CI and embedded into the binary.

UI notes: Vitrin tokens live in `web/src/index.css` (light, and `.dark` on `<html>`); component CSS ported from the prototype is in `web/src/styles/`. Library filter state lives in URL search params (`web/src/lib/search.ts`) and is sent to the server, which searches, filters, sorts and pages (`internal/library/page.go`, D31); the app appends pages of 60 with a TanStack infinite query. The cover wall is virtualized (`@tanstack/react-virtual`), with the detail panel as a virtual row below the selected tile, or at the top when that tile is not loaded. Artwork gives way to data, because both share one connection: covers download a few at a time (`web/src/lib/images.ts`) and stop while the visitor waits for an answer (`web/src/hooks/use-data-before-images.ts`), so new artwork uses the refs from `images.ts` instead of a bare `<img>`. `npm run dev:mock` (vite mode `mock`) replaces `fetch` with an in-browser fake API from `web/src/api/mock/`; the import is compiled out of every other build. Mock flags via `?mock=`: `large` (3000 games), `anon`, `portal` (central sign-in service), `empty`, `itadoff` (no ITAD key: Epic and Amazon Luna giveaways only), `freeoff` (every giveaway source disabled), `nofree` (no active giveaways), `freelate` (Epic's next giveaway is overdue).

## Deployment

A multi-stage Dockerfile: Node builds `web/dist`, Go builds a static binary, and the final image is distroless and non-root with `/data` as a volume. `publish.yml` runs the CI jobs and, only when they pass, publishes `linux/amd64` and `linux/arm64` images to GHCR. `docker-compose.yml` runs the app with a bundled Ory Kratos (SQLite) behind a reverse proxy; `docker-compose.central.yml` connects it to a central one.
