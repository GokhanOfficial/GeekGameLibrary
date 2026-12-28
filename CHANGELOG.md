# Changelog

All notable changes to GeekGameLibrary are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

**Breaking: sign-in moved to [Ory Kratos](https://www.ory.sh/kratos/).** Read [Moving to Ory Kratos](docs/deployment.md#moving-to-ory-kratos) and back up the database before upgrading.

### Added

- Sign in with a passkey or a password, with an authenticator app and recovery codes as an optional second step, without leaving the page. Passkeys, password, two-step verification and sessions are managed in **Settings**, or in a central account portal (`PORTAL_SETTINGS_URL`).
- `docker-compose.yml` runs the app with a small bundled Kratos (SQLite); `docker-compose.central.yml` connects to a central one. New settings: `KRATOS_PUBLIC_URL`, `KRATOS_INTERNAL_URL`, `PORTAL_SETTINGS_URL`, `ADMIN_ROLE_NAME`, `ADMIN_EMAILS`.
- Existing users keep all their data: they are linked once to their Kratos identity by the id from the former OIDC sign-in, then by verified email. `ggl link-user` links the rest by hand.
- When the session ends or the server is unreachable, a banner says so and the open page stays.
- Free-to-keep giveaways from Epic Games Store, Amazon Luna (Prime), and optional IsThereAnyDeal, with hourly refreshes and personal or group ownership. Choose sources with `GGL_GIVEAWAY_SOURCES`.
- Game details include IGDB completion estimates and submission counts when available.
- Epic Games Store library sync now includes total playtime for each game when available.
- `ggl backup` copies the database while the server runs. The server also copies it to `/data/backups` before it applies migrations, and does not migrate when that fails.

### Changed

- `GET /api/v1/libraries` returns `Library` objects without `gameCount`; library pages and snapshots still have the counts. Opening the app no longer waits for them.
- An idle server uses less memory: database connections are capped and closed when unused.
- The web app downloads only the fonts a page needs.
- The library loads in pages of 60 games as you scroll; searching, filtering and sorting happen on the server (`GET /api/v1/libraries/{scope}/games`). `GET /api/v1/libraries/{scope}/recent` accepts `?hideObscure=true`. Search now also matches genres.
- The library's "recently played" strip (Steam only) is now a "recently added" strip covering all stores, with new additions ranked ahead of initial account imports. `GET /api/v1/libraries/{scope}/recent` returns `RecentAddition` objects (`addedAt`, `store`, `coverUrl`) instead of `lastPlayedAt`.

### Removed

- The unused title search index and the unused `raw` and `logo_url` columns (migration 13). The server copies the database first.
- Local passwords, first-run setup, server-side sessions and the OIDC client, with `GGL_SETUP_TOKEN`, all `GGL_OIDC_*` settings, `compose.example.yml` and the endpoints `/setup`, `/setup/status`, `/auth/login`, `/auth/password`, `/auth/sessions` and `/auth/oidc/*`.
- Changing the admin role in the admin panel. Kratos (`metadata_public.role`) or `ADMIN_EMAILS` decides who is an administrator.

### Security

- Invite tokens no longer appear in request logs.
- The login rate limit can no longer be avoided by asking the bundled Kratos for HTML answers, and a login that needs another step no longer clears earlier failures.
- Nor can it be avoided by naming the user in another field or spelling (`password_identifier`, `IDENTIFIER`), and a login that names the user in both fields is refused.
- A Steam sign-in with a repeated OpenID parameter is refused.
- An administrator who loses the role loses the instance invites they made, also if the role returns. A group can no longer be handed to a disabled member.
- A client that stops reading an image no longer blocks the image proxy for others.
- A hidden game stays hidden when your copy is split off or matched to another game.

### Fixed

- Pages change at once on a slow connection. The next page used to wait, with the old one frozen, until all artwork had loaded.
- The game detail panel shows its artwork whole (the cover beside the text, the banner above it on narrow screens), list view names whose playtime and last-played columns it shows, and the member dots under the selected library are no longer covered.
- `kratos/user.sh` waits for Kratos to answer instead of a fixed two seconds, so creating an account no longer fails on a slow machine.
- One game SteamGridDB fails on no longer keeps all others without a banner; it is tried again after six hours.
- New games get their cover, summary and banner even while IGDB's completion times or IGDB itself are unavailable.
- The admin game search ignores case and accents in every language ("şehir", "pokemon").
- A panic while syncing, matching, refreshing giveaways or checking a session no longer ends the server. A sync that panics is recorded as failed, keeps the library, and keeps the rotated Epic and GOG sign-in.
- Asking for a manual sync while one is already running no longer uses up the 5-minute cooldown.
- Stopping the server no longer waits for store matching to finish; it resumes after the restart.
- The open library shows new games shortly after a sync finishes, also a scheduled one, without a reload.
- Epic Games Store giveaways now include revealed holiday mystery-game offers reported with a zero original price and skip `holidaysale-mysterygame*` placeholder slugs when building claim URLs.
- SteamGridDB batch banner requests now accept `207 Multi-Status` responses so partial misses do not fail the entire batch.
- Expanded editions, complete and platinum editions, and titles with articles, apostrophes or Roman numerals match the same game in every store. Migration 14 looks up matched Steam and GOG games once more.
- A title shared by several IGDB games (an original and its remake) no longer joins one of them at random.
- Epic and GOG games stay in the library when the store drops their catalog entry.
- A failed Steam artwork lookup no longer replaces working images, store banners replace the IGDB fallback, and a game that gains a Steam copy is looked up at SteamGridDB again.
- A SteamGridDB entry that fails inside a batch is retried after six hours instead of 30 days, and titles with slashes, accents or editions find their banner.
- IGDB server errors are retried once, and a failing title search no longer holds back other games or their metadata.
- Store accounts are asked to sign in again only when the store says the sign-in is invalid, not on a firewall page or another refusal.
- A Prime giveaway listed by both Amazon Luna and IsThereAnyDeal appears once, and Epic giveaways with a `/home` page address are no longer skipped.
- The search box keeps the space before the next word, and the admin panel names the free games sources setting.
- Games added while a store's artwork was unavailable get their images with a later sync.
- A store answer that lists only items you do not own no longer marks the whole library as missing.
- Reconnecting a store account or changing a Steam API key during a sync no longer loses the new sign-in; the account syncs again right after.
- Reconnecting a Steam account, or setting or removing its API key, works again after the master key changed.
- Reconnecting a Steam account whose own API key Steam rejected removes that key instead of asking to reconnect again, and setting or removing a key clears the "reconnect" status at once, also when Steam is rate limiting.
- Deleting a user also removes the products and games nobody else owns.
- Hiding a game only you own from a group closes its detail panel with a short notice instead of showing a load error.
- Editions of expanded games match the base game, "The Forest" and "Forest" are told apart, and titles with both an edition and a Roman numeral are found.
- More games owned outside Steam get a SteamGridDB banner: by the Steam AppID IGDB lists (migration 15, filled with the next metadata refresh), and by the title without its edition.
- A long `Retry-After` no longer stops giveaway refreshes for hours, and an IsThereAnyDeal rate limit is shown as such.

## [0.1.0] - 2026-12-07

First public release of GeekGameLibrary.

### Added

- **Single-binary server & embedded SPA:** Go backend (`CGO_ENABLED=0`) with embedded React/Vite/TypeScript frontend, SQLite storage in WAL mode (`modernc.org/sqlite`), embedded goose migrations, and multi-arch (`linux/amd64`, `linux/arm64`) distroless container images.
- **Authentication & security:**
  - First-run admin setup with optional `GGL_SETUP_TOKEN` gate.
  - Local accounts with argon2id password hashing, sliding 30-day server-side sessions (`__Host-ggl_session` over HTTPS), stateless session-bound CSRF tokens, cross-origin request protection, and per-IP/per-username login rate limiting (plus separate invite-token rate limiting).
  - Session management (view and revoke active sessions; password changes revoke all other sessions).
  - HKDF-SHA256 key derivation from `GGL_MASTER_KEY` and AES-256-GCM encryption with row-bound AAD for stored store credentials and link-flow state.
  - Reverse proxy client IP resolution via `GGL_TRUSTED_PROXIES` and opt-in `GGL_TRUST_CF_CONNECTING_IP`.
- **Groups & invites:**
  - Instance invites (admin) and group invite links (group owner) with configurable max uses (1–50), expiry (1–720 hours), one-time URL reveal, authority checks, and revocation.
  - Sharing groups with owner/member roles, member management, ownership transfer, and per-user default library selection.
- **Store connectors:**
  - **Steam:** OpenID 2.0 linking, instance-wide `GGL_STEAM_API_KEY`, playtime and recently played tracking, and per-account Steam Web API key support for private libraries.
  - **Epic Games Store:** Guided authorization-code paste flow, library and catalog sync, DLC/non-game filtering.
  - **GOG:** Guided redirect-URL paste flow, Galaxy OAuth token refresh, library and metadata sync.
  - **Amazon Games:** Guided PKCE redirect-URL paste flow, device registration/deregistration, and entitlements sync.
  - Multiple linked accounts per store per user; store accounts are unique to one user per instance.
- **Sync engine & matching:**
  - Automatic background sync every 12 hours by default (configurable from 15m to 720h) and manual sync with a 5-minute per-account cooldown.
  - Sync safety: failed or empty fetches never delete existing ownership data; items missing from a non-empty fetch are purged after a 30-day grace period.
  - Cross-store game matching through IGDB `external_games` (Steam and GOG ids; Epic and Amazon by title), with normalized-title fallback and a background backfill that resumes after restarts.
  - IGDB metadata (cover, genres, description) with store artwork as the fallback, refreshed every 30 days.
- **Library & UI ("Vitrin"):**
  - Personal and pooled group libraries with cover grid and list views, virtualized scrolling, recently played strip, search, sorting (A–Z, recently played, playtime), ownership filters (*All*, *I own it*, *I don't own it*, *Everyone owns it*), store filters, owner filters, and keyboard navigation.
  - Game detail panel with ownership breakdown, launcher links for owned games, store page links, and per-game *Hide from my groups* toggle.
  - Signed, uncached `/img/...` image proxy with host allowlist, size/timeout caps, and immutable cache headers.
  - English and Turkish localization, light/dark/system themes, and responsive mobile layout.
- **Admin panel:** Users management (promote/demote, disable/enable, delete), instance and group invite overview/revocation, runtime settings (`sync.interval`, locked env/file status, secret presence indicators), system-wide sync health overview, and a Matching tab to search, merge and split games (manual decisions are locked).
- **Upstream watch:** A weekly workflow opens an issue when a file the store connectors were ported from changes upstream.
