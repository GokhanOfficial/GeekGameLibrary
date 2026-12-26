# Decisions

Settled product and architecture decisions for GeekGameLibrary. Each entry records what was chosen and why. Change a decision only by adding a new entry that supersedes the old one.

The previous Python/Next.js prototype is preserved at the git tag `legacy-v0`. Nothing from it is reused as code. Knowledge from it is carried in [legacy-notes.md](legacy-notes.md).

## Product

**D1. Self-hosted, invite-only, single instance.**
One Docker deployment serves its operator and the friends they invite. There is no public sign-up and no multi-tenant SaaS mode. The code is public so others can host their own instance.
*Why:* Holding strangers' store tokens multiplies ToS and security exposure, and IGDB's free tier is for non-commercial use.

**D2. The product is for seeing, not sharing.**
Users see their own library and the pooled library of their groups. Store credentials, sessions or tokens are never transferred between users. There is no borrow-request feature; users talk to each other outside the app.
*Why:* Every supported store forbids account sharing. Steam Families is the only sanctioned sharing and has no usable API.

**D3. Groups are the sharing model.**
A user can belong to many groups. A group has one owner and members. Each group has a pooled library. A two-person group covers the "friend" case.

**D4. Default view is the default group's library.**
A user's first joined group becomes their default group; they can change it in settings. A user with no group lands on their own library. A switcher ("My library / Group A / Group B") is always available.

**D5. Pooled library presentation.**
The same game appears once, with owner avatars and store icons on its card. Filters: owned by me, not owned by me but in the group, owned by everyone (co-op), plus store and owner filters. Owned games get a launch link; games the user lacks show who owns them and a store-page link. Each user can hide individual games from group views.

**D6. Stores in the MVP: Steam, Epic Games Store, GOG, Amazon Games.**
A user can link several accounts per store. A store account (store plus external id) can be linked by only one user in the instance.

**D7. MVP scope.**
In: accounts and groups, the four store connectors, manual and periodic sync, unified library (grid and list, search, filters), game detail, group library with ownership info, launch links, Steam and Epic playtime, admin panel, EN and TR UI, light and dark themes, mobile layout.
Epic playtime (owner decision, 2026-12): read-only totals from Epic's library-service playtime endpoint, fetched best-effort during sync; a failed fetch never fails the sync or clears stored playtime. Epic reports no last-played time, and GGL never posts play sessions back to Epic.
Later (long-term plan): wishlist and price tracking, achievements, installed-game detection, notifications, more stores.

## Accounts and access

**D8. Registration flow.**
(The first-admin part is superseded by D34.) There is no open sign-up. The admin creates single-use, expiring invite links. A group owner can add existing users by username or share a group invite link; someone without an account who opens it creates an account and joins the group in one step.
Roles: instance `admin` / `user`; group `owner` / `member`.
Planned change right after the MVP: adding by username becomes a request the target must accept (see roadmap).

**D9. Local username and password authentication.** Superseded by D34.
Passwords are hashed with argon2id. Sessions are server-side rows referenced by an HttpOnly, Secure, SameSite=Lax cookie, revoked on logout and password change. Login is rate-limited. State-changing requests require a CSRF token. No JWT. OIDC may be added later.

## Stores and data

**D10. Store tokens are stored in the database, encrypted.**
Refresh tokens and per-account secrets are encrypted with AES-256-GCM. The master key comes only from the environment; the server refuses to start without a valid key. Deleting a store account or user deletes its credentials immediately.

**D11. Steam linking.**
Users link Steam accounts with Steam OpenID (only the SteamID is received). The instance uses one Steam Web API key from configuration. When a profile's game details are private, the UI says so and offers two fixes: make game details public, or enter that Steam account's own Web API key (stored encrypted), which can read the owner's private library.

**D12. Epic, GOG and Amazon linking uses a guided paste flow.**
The user signs in on the store's own page and pastes back the code or redirect URL it shows. The UI walks through it step by step. These flows are unofficial, ported from legendary, heroic-gogdl and nile.

**D13. Sync never destroys data on an empty or failed fetch.**
If a fetch fails or returns zero items for an account that previously had items, existing ownership rows are kept and the account is put into a warning state. Items that disappear from a non-empty fetch are marked missing and purged after a grace period.

**D14. Sync schedule.**
Each account syncs every 12 hours by default (configurable). Manual sync has a 5-minute cooldown per account. The UI shows last sync time, last error and credential health ("Epic needs to be reconnected").

**D15. Cross-store matching.**
IGDB `external_games` maps store ids to one canonical game. If IGDB has no match, the fallback is a normalized-title match. The admin can split and merge matches manually, and manual decisions are never overwritten by automation. Cover, genres and description prefer IGDB; store artwork is the fallback. IGDB credentials (Twitch client id and secret) come from configuration.

**D16. Images go through a signed, uncached proxy.**
The server never stores images. Image URLs are rewritten to `/img/<signature>/<id>.<ext>`, signed with HMAC so the endpoint cannot be used as an open proxy. The endpoint needs no session, only fetches from an allowlist of store and IGDB CDN hosts, enforces size and time limits, and responds with `Cache-Control: public, max-age=2592000, immutable` so browsers and a CDN in front can cache.

## Technology

**D17. Backend: Go, single binary.**
Standard `net/http` routing, `modernc.org/sqlite` (pure Go, no cgo), `sqlc` for typed queries, `goose` for migrations, `log/slog` for logs, an in-process scheduler.
*Why:* Low memory on a small shared server and trivial multi-arch builds. Python's only real advantage was legendary for Epic; that logic is ported instead.

**D18. Database: SQLite only.**
No PostgreSQL support is planned for this project. Data lives in a `/data` volume.

**D19. Frontend: React, Vite, TypeScript, Tailwind CSS, shadcn/ui.**
Built into static files and embedded in the Go binary. The whole app ships as one container. The look is a Heroic/Steam-style cover grid, designed from scratch, with no templated "dark background plus one neon accent" look.

**D20. Configuration.**
A config file plus environment variables, and an admin panel for runtime settings. A value set in the file or environment is shown as locked in the panel. Secrets (master key, API secrets) come from the environment.

**D21. Internationalization.**
English and Turkish from the start, detected from the browser and switchable per user. Code, comments and docs are in English.

**D22. License: AGPL-3.0-or-later.**
It is compatible with the GPL-3.0 projects we port logic from (legendary, heroic-gogdl, nile) and prevents closed hosted forks. Ported code keeps attribution to its source project and commit.

**D23. Upstream tracking.**
A weekly GitHub Action checks the upstream files our store connectors were ported from and opens an issue when they change.

**D24. Distribution.**
GitHub Actions builds and tests, then pushes multi-arch (amd64, arm64) images to GHCR. Deployments only pull and restart images. The repository contains no personal domains, hostnames or credentials; examples use `example.com`.

**D26. Visual direction: "Vitrin".**
The UI follows the prototype in [design/vitrin-reference.html](design/vitrin-reference.html): a slim left rail of library avatars (my library and each group, with member-color dots), a "recently played" strip of landscape art, segmented ownership filters with counts plus store chips, keyboard navigation hints, and a portrait cover grid with owner avatar stacks, store glyphs and an "I own it" check. Rounded type (M PLUS Rounded 1c), soft surfaces and both themes as designed. Implementation stays faithful to it; deviations need a reason.
Deviation (owner decision): the prototype's large library header card (group name, counts, member list) is dropped. The rail already identifies the library, so the page opens directly on the games; member selection lives in the owner filter.
Deviation (owner decision): the landscape strip shows recently added games across all stores (additions after an account's first sync ahead of its initial import) instead of Steam-only recently played games.

**D25. Testing.**
Core rules (permissions, group visibility, matching, sync safety) are test-driven. Store connectors are tested against recorded, anonymized responses; CI never uses real tokens. Live end-to-end testing with real store accounts happens on a private test deployment.

**D27. Optional OpenID Connect (OIDC) authentication.** Superseded by D34.
Extends D9. Instances may enable OIDC via `GGL_OIDC_ISSUER`, `GGL_OIDC_CLIENT_ID` and `GGL_OIDC_CLIENT_SECRET` (requires `GGL_BASE_URL`); when unset, authentication remains local username and password only. The flow uses OIDC discovery, Authorization Code with PKCE (`S256`), single-use encrypted state/nonce rows bound to an HttpOnly cookie, and JWKS signature verification. Verified identities are linked by `(issuer, subject)` in `user_oidc_identities` and issue normal server-side sessions (no JWTs to the browser). With `GGL_OIDC_AUTO_REGISTER=true` (the default when OIDC is enabled), authenticated OIDC members get an account automatically on first sign-in. When no users exist yet and `GGL_SETUP_TOKEN` is set, the first OIDC user is prompted for the setup token before receiving the `admin` role. `GGL_OIDC_DISABLE_LOCAL_LOGIN=true` optionally disables local password login and setup.

**D28. Horizontal banner priority and optional SteamGridDB enrichment.**
Refines D15 and D16 for landscape banners (`hero_url`). Portrait covers (`cover_url`), genres and descriptions still prefer IGDB, but horizontal banners follow **SteamGridDB (optional) → store artwork (Steam `header_2x`/`header`, Epic, GOG, Amazon) → IGDB landscape-only fallback**. IGDB `artworks` are unordered and frequently contain portrait posters or concept art, so IGDB never overwrites an existing `hero_url` and filters out non-landscape images (`width <= height`). When `GGL_STEAMGRIDDB_API_KEY` (env-only secret, D20) is set, a background pass fetches static horizontal grids (`920×430` / `460×215`) from SteamGridDB v2 (by Steam AppID in batches, or by exact normalized title for non-Steam games) and `cdn2.steamgriddb.com` / `cdn.steamgriddb.com` are allowlisted in the image proxy. Admins can trigger a full banner refresh (and restore store banners over legacy IGDB heroes) via `POST /api/v1/admin/banners/refresh`.

**D29. Consent-based group join requests.**
Supersedes the direct-add part of D8. Adding an existing user by username (`POST /api/v1/groups/{id}/members`) never inserts into `group_members` directly; it creates a pending row in `group_join_requests` that only the target user can accept or decline (`GET /api/v1/group-requests`, `POST /api/v1/group-requests/{id}/{accept,decline}`). Until acceptance, the target is not a member and none of their library is visible to the group. To prevent username enumeration, `POST /api/v1/groups/{id}/members` returns a uniform `202 Accepted` (`{"status":"sent"}`) for valid, nonexistent, disabled, already-pending and already-member usernames, and there is no owner-side pending request list. Pending requests carry the inviter's authority (revoked on ownership transfer or when the inviter/target is disabled or deleted, verified again inside the accept transaction), follow D4 for `default_group_id` on accept, and are cleaned up when the target joins the group via an invite link instead.

**D30. Opt-in hiding of obscure / shovelware games.**
Steam's Web API (`GetOwnedGames`) does not expose the desktop client's Hidden category, and `store.steampowered.com/appreviews` redirects server-side requests. To let users declutter bundle filler and trading-card shovelware without forcing it on anyone, the regular IGDB metadata pass (`internal/igdb` `Games()`) requests four existing `/v4/games` fields at zero extra quota cost: `total_rating_count`, `aggregated_rating_count`, `hypes` and `age_ratings`, stored on `games` (`igdb_rating_count`, `igdb_critic_count`, `igdb_hypes`, `igdb_age_ratings_count`). A game in a library snapshot is flagged `obscure: true` only when all of the following hold: (1) IGDB metadata has been positively fetched (`igdb_id IS NOT NULL` and `igdb_rating_count >= 0`, so unenriched or non-IGDB games are never flagged), (2) `igdb_rating_count <= 2`, `igdb_critic_count == 0`, `igdb_hypes == 0` and `igdb_age_ratings_count == 0`, and (3) no visible owner in the scope has ≥ 10 hours (`600` minutes) of playtime (checked per owner so group sums of 3–9 hour trading-card idle runs do not mask shovelware) or played the game within the last 180 days. Hiding is strictly opt-in per user via `users.hide_obscure` (default `0`), controlled from **Settings → Preferences** via `PATCH /api/v1/me`.

**D31. Server-side paginated infinite scroll.**
Replaces the load-everything snapshot as the web app's listing, because a library of a few thousand games costs hundreds of kilobytes and thousands of signed image URLs on every open. The app reads `GET /api/v1/libraries/{scope}/games` in pages of 60 and requests the next one as the end of the loaded rows approaches; search, filters, sorting and counts run on the server. The server still loads and aggregates the whole scope per request and does this in Go rather than in SQL, so visibility (hidden games, disabled members), the D30 classification and Turkish-aware search have one implementation; only the returned page is turned into cards and signed. Offset pagination is enough here: the order is total (id tie-break), and the client drops repeats if a sync shifts offsets. A selected game (`?game=<id>`) whose tile is not loaded (refresh, shared link, recent strip) opens its detail panel at the top of the wall and stays there until the selection or filters change; the app does not fetch pages to find the tile. `GET /api/v1/libraries/{scope}` keeps returning the full snapshot.

**D32. Free-to-keep giveaways from several sources.**
Signed-in users can see current free-to-keep games and ownership in their personal or group scope. The server polls Epic Games Store, Amazon Luna's Free Games with Prime catalog, and IsThereAnyDeal (ITAD) at startup and then on a schedule per source. Luna and ITAD are polled hourly. Epic is polled every 30 minutes, every 5 minutes from 15:00 to 18:00 UTC, and every 2 minutes from the time its next offer is due until that offer appears, for up to 24 hours. Opening the free games page also triggers an Epic refresh in the background when the snapshot is older than 10 minutes or an offer is overdue. All triggers together cause at most one Epic refresh per minute. Operators control the sources with the comma-separated `GGL_GIVEAWAY_SOURCES` or the `giveaway_sources` config file key (D20). ITAD also requires the operator's env-only `GGL_ITAD_API_KEY`. Admins can queue a refresh.

Each source has its own snapshot and refresh status. A failed or empty fetch keeps that source's rows (D13). An Epic offer that the feed itself lists as no longer free is hidden after any answer. Expired giveaways and entries absent from a successful non-empty fetch are hidden immediately and eligible for purge after seven days on a successful non-empty refresh from the same source.

Reads deduplicate overlapping giveaways for the same redemption store by store product ID, falling back to normalized title when either entry lacks an ID. The priority is Epic with an exact catalog identifier, Luna, then ITAD. Epic ownership uses its catalog identifiers, Luna uses a unique normalized title for the redemption store, and ITAD uses cached shop identifiers with a unique title fallback. Personal and group owner visibility follows library rules. Artwork uses the signed image proxy (D16).

ITAD claim URLs are passed through verbatim, including affiliate tags. The UI credits ITAD whenever an ITAD entry is displayed. The operator supplies their own key and is responsible for respecting ITAD's personal-use terms. [IsThereAnyDeal API terms](https://github.com/IsThereAnyDeal/API/blob/master/dist/openapi.json).

Epic's promotions endpoint and Luna's GraphQL endpoint are unofficial and may change or become unavailable. Luna catalogs follow the server's region through Amazon's geo-redirect. Epic uses the US storefront. Amazon's Conditions of Use prohibit data-gathering robots. The Luna integration limits exposure to anonymous, read-only access to the public catalog, normally about two requests per hour per self-hosted instance. Operators can omit `amazon_luna` from `GGL_GIVEAWAY_SOURCES` to disable it. [Amazon Conditions of Use](https://www.amazon.com/gp/help/customer/display.html?nodeId=508088).

GamerPower was evaluated and omitted because its catalog overlaps ITAD and lacks Prime coverage. Reddit was evaluated and omitted because its robots.txt disallows the relevant crawling.

**D33. Time to beat from IGDB.**
The game detail card shows average completion times from IGDB's [Game Time to Beat endpoint](https://api-docs.igdb.com/#game-time-to-beat). Times are stored in seconds for rushing to credits, completing the main game with some extras, and reaching 100% completion. The metadata pass with IGDB credentials fetches one extra request per batch and backfills unchecked games immediately. It refreshes estimates with regular metadata or when the last check is more than 30 days old. A failed request preserves the values and check timestamp and is retried by the next background pass. A successful empty batch records the check and preserves any cached estimates. HowLongToBeat has no public API, its [robots.txt](https://howlongtobeat.com/robots.txt) disallows `/api`, and its owner's [terms of use](https://www.ziffdavis.com/terms-of-use) prohibit automated scraping. Completion times are available on game details only.

**D34. Ory Kratos is the only identity and session system.**
Supersedes D9, D27 and the first-admin part of D8 (owner decision, 2026-12). GeekGameLibrary holds no passwords, runs no sign-in protocol and issues no session of its own. The browser signs in against Kratos with JSON flows inside the app's own login page, and the `ory_kratos_session` cookie is the session. The same build works with a central Kratos and with the bundled `oryd/kratos` container (SQLite); one setting, `KRATOS_PUBLIC_URL`, tells them apart.

- *Every request is checked with Kratos.* The server sends only the session cookie to `/sessions/whoami` and requires `active: true`. Positive answers are cached in memory for 20 seconds under the SHA-256 of the cookie; signing out clears them at once. When Kratos cannot be reached, requests fail with 503: there is no fallback.
- *Admin fails closed.* A user is an administrator when `metadata_public.role` equals `ADMIN_ROLE_NAME`, or when a **verified** email is listed in `ADMIN_EMAILS`, decided on every request. `users.role` only mirrors the last answer. The admin panel can no longer change roles, because Kratos would overrule it.
- *Existing users are linked once, without touching their data.* `users.kratos_id` is set on the first sign-in: by verified email, compared case-insensitively, and only among users not linked yet. More than one candidate is refused (`account_link_conflict`) and left to the operator (`ggl link-user`). No candidate means a new user. Usernames are never matched, since anyone could pick one.
- *The app proxies the bundled Kratos.* `/_auth/` forwards an allowlist of public routes, with the login rate limit in front. Registration is not on the list, and the admin API listens on the loopback of its own container only. No additional reverse proxy is needed.
- *Invites create accounts only with the bundled Kratos.* The server registers the identity after checking the invite. A central Kratos decides on its own who gets an account, so there an invite only adds existing people to a group.
