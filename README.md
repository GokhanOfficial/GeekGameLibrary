<h1><img src="web/public/favicon.svg" alt="" width="40" height="40" align="top"> GeekGameLibrary</h1>

A self-hosted, invite-only web app that brings your **Steam**, **Epic Games Store**, **GOG**, and **Amazon Games** libraries into one place and lets groups of friends browse a pooled library together.

GeekGameLibrary is built for **seeing** who owns what — never for sharing accounts or credentials. Store tokens are encrypted at rest and never exposed to other users.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/library-dark.webp">
  <img src="docs/images/library-light.webp" alt="A group's pooled library: a strip of recently added games above filters and a cover grid, where each cover shows which members own it and on which stores">
</picture>

<sub>All screenshots show invented games and people.</sub>

## Features

- **One library from four stores:** Link one or more accounts per store. Games owned on several stores appear once, with a cover grid or list, search, sorting (A–Z, recently played, playtime), keyboard navigation and a recently added strip.
- **Group view:** Filter by *I own it*, *I don't own it* or *Everyone owns it*, and by store or member. Games you own get launcher links; for the others you see who has them and a link to the store page.
- **Game details:** Who owns a game and on which store, playtime where the store reports it, and completion time estimates from IGDB when available.
- **Free games:** Current free-to-keep giveaways from Epic Games Store and Amazon Luna (Prime), and from IsThereAnyDeal with an API key, marked with what you or your group already own.
- **Invite-only accounts and groups:** Sign in with a passkey or a password, with optional two-step verification, through a bundled [Ory Kratos](https://www.ory.sh/kratos/) or one you already run.
- **Per-game privacy:** Hide games you own from group views without removing them from your own library.
- **Safe syncing:** Automatic sync (every 12 hours by default) plus manual sync with a 5-minute cooldown. Failed or empty fetches never delete existing ownership data.
- **Admin panel:** Users, invites, runtime settings, sync health and game matching (search, merge, split).
- **Interface:** English and Turkish, light, dark and system themes, and a layout for phones.

## Screenshots

| Game details | What the others have |
| :---: | :---: |
| <img src="docs/images/game-detail.webp" alt="Detail panel of one game with time to beat, the three members who own it with their store and playtime, store page links and the hide switch"> | <img src="docs/images/filter-not-owned.webp" alt="List view filtered to games the signed-in user does not own, showing genre, owners, playtime and last played"> |
| Time to beat, owners, playtime and launch button | List view filtered to *I don't own it* |

| Free games | Phone: library | Phone: game details |
| :---: | :---: | :---: |
| <img src="docs/images/free-games.webp" alt="Free games page with cards showing time left, store, who in the group owns each game and a claim button" width="420"> | <img src="docs/images/phone-library.webp" alt="The group library on a phone, with a bottom navigation bar" width="180"> | <img src="docs/images/phone-game-detail.webp" alt="Game details on a phone, with the banner on top and the navigation bar below" width="180"> |
| Giveaways and who already has them | Cover grid | Banner, time to beat and owners |

## How it works

GeekGameLibrary ships as a **single static Go binary** (`CGO_ENABLED=0`) with the **React single-page app embedded** and a single **SQLite** database (WAL mode) stored in `/data/ggl.db`.

- **Sign-in by Ory Kratos:** Kratos keeps passwords, passkeys and sessions; GeekGameLibrary stores none of them. The bundled Kratos is one small container with its own SQLite file, reached only through the app under `/_auth/`. The sign-in form is part of the app, so nobody is ever redirected.
- **Encryption at rest:** Store refresh tokens, per-account Steam API keys, and in-flight link state are encrypted with AES-256-GCM using a subkey derived via HKDF-SHA256 from `GGL_MASTER_KEY`.
- **Signed image proxy:** Artwork is never saved to disk. The server rewrites image URLs to HMAC-signed `/img/...` URLs, fetches only from an allowlist of store, IGDB, SteamGridDB and IsThereAnyDeal CDN hosts with size and timeout caps, and sends immutable cache headers.
- **Cross-store matching:** With IGDB credentials, store products are matched onto canonical games through IGDB's store ids, and covers, genres and descriptions come from IGDB. Without them, or when IGDB does not know a product, matching falls back to normalized titles. Admins can merge and split games by hand; manual decisions are never overwritten.

## Quick start (Docker Compose)

1. Get the compose file and the Kratos configuration next to it, and create `.env`:

   ```sh
   git clone https://github.com/GokhanOfficial/GeekGameLibrary.git
   cd GeekGameLibrary
   cp .env.example .env
   ```

2. Generate the secrets and edit `.env`:

   ```sh
   openssl rand -base64 32   # GGL_MASTER_KEY
   openssl rand -hex 16      # KRATOS_SECRET_COOKIE
   openssl rand -hex 16      # KRATOS_SECRET_CIPHER
   ```

   Set at least:
   - `GGL_MASTER_KEY` — the 32-byte base64 key (**back it up**; losing it makes stored store credentials unreadable).
   - `GGL_BASE_URL` — the public HTTPS URL of your instance (for example `https://games.example.com`). Required: passkeys are bound to its host name, and sign-in cookies only work over HTTPS (or on `http://localhost`).
   - `GGL_TRUSTED_PROXIES` — the IP or CIDR of your reverse proxy (for example `172.16.0.0/12`) so login rate limiting tracks real client IPs.
   - `KRATOS_SECRET_COOKIE` and `KRATOS_SECRET_CIPHER` — the two 32-character secrets of the bundled Kratos.
   - `GGL_STEAM_API_KEY` *(optional)* — instance-wide Steam Web API key for syncing public Steam libraries.
   - `GGL_IGDB_CLIENT_ID` and `GGL_IGDB_CLIENT_SECRET` *(optional, recommended)* — Twitch application credentials for IGDB matching and metadata.

3. Start the containers behind a TLS-terminating reverse proxy:

   ```sh
   docker compose up -d
   ```

4. Create the first administrator (asks for an email, a username and a password):

   ```sh
   docker compose exec kratos sh /etc/config/kratos/user.sh create --admin
   ```

5. Open `https://games.example.com` and sign in. Everyone else joins through invite links you create in the admin panel.

**Already running a central Ory Kratos?** Use [`docker-compose.central.yml`](docker-compose.central.yml) and set `KRATOS_PUBLIC_URL` and `KRATOS_INTERNAL_URL`; see [Central Kratos](docs/deployment.md#central-kratos). **Upgrading from 0.1?** Read [Moving to Ory Kratos](docs/deployment.md#moving-to-ory-kratos) first.

The app container listens on port `8080`, runs as a non-root distroless user (`65532:65532`), and persists its SQLite database in the `/data` volume. See the [Deployment Guide](docs/deployment.md) for reverse proxy configs (Traefik, Caddy, nginx), backups, and the complete environment variable reference.

## Documentation

- [Documentation Index](docs/README.md)
- [Deployment Guide](docs/deployment.md) — Docker Compose, environment variables, reverse proxies, backups, upgrading
- [User Guide](docs/user-guide.md) — signing in, invites, groups, linking each store, syncing, library filters, admin panel
- [Architecture](docs/architecture.md) — system layout, data model, sync, image proxy, HTTP security
- [HTTP API Contract](docs/api.md) — `/api/v1` endpoints, types, error codes
- [Decisions](docs/decisions.md) — product and architectural decisions
- [Roadmap](docs/roadmap.md) — post-MVP plans
- [Contributing](CONTRIBUTING.md) · [Security Policy](SECURITY.md) · [Changelog](CHANGELOG.md)

## Development

Requires **Go 1.27+**, **Node 24**, and **`make`**. All builds use `CGO_ENABLED=0`.

```sh
make generate                  # regenerate internal/db/sqlc (installs pinned sqlc into ./bin)
make migration name=<name>     # create a new goose SQL migration in internal/db/migrations
make test                      # go test ./... and the web tests
make lint                      # go vet, golangci-lint (if installed), web lint and typecheck
make build                     # npm ci && npm run build in web/, then static bin/ggl
export GGL_MASTER_KEY=$(openssl rand -base64 32)
make dev-kratos                # Ory Kratos on 127.0.0.1:4433 (Docker)
make run                       # backend on :8080 with data in ./data
make web-dev                   # Vite dev server proxying /api, /_auth, /img, /healthz to 127.0.0.1:8080
```

See [CONTRIBUTING.md](CONTRIBUTING.md) for development guidelines and mock-API frontend workflow.

## Acknowledgements

Store connector authentication, library queries, and launcher URI handling port or reference work from the following open-source projects:

- [legendary](https://github.com/legendary-gl/legendary) (GPL-3.0) — Epic Games Store OAuth, library, and catalog integration
- [heroic-gogdl](https://github.com/Heroic-Games-Launcher/heroic-gogdl) (GPL-3.0) — GOG Galaxy OAuth constants and token exchange
- [Heroic Games Launcher](https://github.com/Heroic-Games-Launcher/HeroicGamesLauncher) (GPL-3.0) — GOG library releases flow and store artwork conventions
- [nile](https://github.com/imLinguin/nile) (GPL-3.0) — Amazon Games PKCE device registration, token refresh, and entitlements sync
- [PlayniteExtensions](https://github.com/JosefNemec/PlayniteExtensions) (MIT) — Epic and Amazon catalog filtering and launcher URI formats
- [Lutris](https://github.com/lutris/lutris) (GPL-3.0) — reference for GOG authorization parameters

## Disclaimer

The Epic Games Store, GOG, and Amazon Games integrations rely on **unofficial, undocumented launcher APIs**. These stores may change their endpoints, authentication flows, or terms at any time without notice, which can temporarily or permanently break syncing.

GeekGameLibrary is an independent open-source project and is **not affiliated with, endorsed by, or sponsored by** Valve Corporation (Steam), Epic Games, GOG, Amazon, or Twitch/IGDB. All trademarks belong to their respective owners.

## License

[AGPL-3.0-or-later](LICENSE).
