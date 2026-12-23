# Deployment Guide

GeekGameLibrary is designed to run as a single self-hosted Docker container behind a TLS-terminating reverse proxy.

## Requirements

- **Container runtime:** Docker Engine with Docker Compose v2 (multi-arch images are published for `linux/amd64` and `linux/arm64`).
- **Reverse proxy with HTTPS:** Traefik, Caddy, nginx, or equivalent. Plain HTTP is only meant for local development.
- **Persistent storage:** A Docker volume or bind mount for `/data`, which holds the SQLite database (`/data/ggl.db`).
- **Optional external credentials:**
  - A [Steam Web API key](#steam-web-api-key) (`GGL_STEAM_API_KEY`) to sync public Steam profiles automatically.
  - [IGDB / Twitch credentials](#igdb-credentials) (`GGL_IGDB_CLIENT_ID`, `GGL_IGDB_CLIENT_SECRET`), for cross-store matching and game metadata.
  - A [SteamGridDB API key](#steamgriddb-api-key) (`GGL_STEAMGRIDDB_API_KEY`), for high-quality horizontal banners (`920×430` / `460×215`).
  - An [IsThereAnyDeal API key](#isthereanydeal-api-key) (`GGL_ITAD_API_KEY`) to add IsThereAnyDeal to the free-to-keep catalog.

## Docker Compose deployment

This runs two containers: the app, and a small [Ory Kratos](https://www.ory.sh/kratos/) that keeps the accounts in its own SQLite file. To use a Kratos you already run, see [Central Kratos](#central-kratos).

1. Get the repository (the Kratos container mounts its `kratos/` directory) and create `.env`:

   ```sh
   git clone https://github.com/GokhanOfficial/GeekGameLibrary.git
   cd GeekGameLibrary
   cp .env.example .env
   chmod 600 .env
   ```

2. Generate the required secrets:

   ```sh
   openssl rand -base64 32   # GGL_MASTER_KEY
   openssl rand -hex 16      # KRATOS_SECRET_COOKIE
   openssl rand -hex 16      # KRATOS_SECRET_CIPHER
   ```

3. Edit `.env` for your domain (`games.example.com` below):

   ```env
   GGL_MASTER_KEY=<output of openssl rand -base64 32>
   GGL_BASE_URL=https://games.example.com
   GGL_TRUSTED_PROXIES=172.16.0.0/12
   KRATOS_SECRET_COOKIE=<output of openssl rand -hex 16>
   KRATOS_SECRET_CIPHER=<another output of openssl rand -hex 16>
   GGL_STEAM_API_KEY=<your Steam Web API key>
   ```

   Choose `GGL_BASE_URL` with care: passkeys are bound to its host name and stop working when it changes.

4. Configure your reverse proxy (see [Reverse proxy examples](#reverse-proxy-examples)) and start the stack. The proxy only needs to reach the app, which forwards `/_auth/` to Kratos itself:

   ```sh
   docker compose up -d
   ```

5. Create the first administrator. The command asks for an email, a username and a password:

   ```sh
   docker compose exec kratos sh /etc/config/kratos/user.sh create --admin
   ```

6. Open `https://games.example.com` and sign in.

Published image tags on GHCR follow `.github/workflows/publish.yml`: `latest` and `edge` (from `main`), semver for releases, and commit SHA. An image is published only after all CI jobs passed for the same commit. Pin one in `docker-compose.yml` if you want to choose when to upgrade.

> **Never publish port `4434`.** The Kratos admin API has no authentication. It listens on `127.0.0.1` inside the Kratos container only, and `docker-compose.yml` publishes no Kratos port at all.

> **Bind mounts and permissions:** The container runs as distroless `nonroot` (UID/GID `65532`). If you use a host bind mount instead of a named Docker volume, ensure the host directory is writable by `65532:65532`.

## Environment variables

Configuration follows strict precedence: **environment variable > YAML config file (`GGL_CONFIG`) > admin panel setting > default**. Values set via environment variables or the config file appear as locked in the admin panel. Secrets are accepted from the environment only and are never read from the YAML file. Empty values in `.env` are treated as unset.

| Variable | Default | Required | YAML key | Description |
|---|---|---|---|---|
| `GGL_MASTER_KEY` | *(none)* | **Yes** | *(env only)* | 32 random bytes, standard base64 (`openssl rand -base64 32`). Server refuses to start without a valid key. |
| `GGL_BASE_URL` | *(empty)* | Bundled Kratos | `base_url` | Public absolute `http://` or `https://` URL (e.g. `https://games.example.com`). Required for the bundled Kratos, Steam OpenID linking, full invite URLs, HSTS, and trusted cross-origin checks. |
| `GGL_DATA_DIR` | `/data` | No | `data_dir` | Directory containing the SQLite database (`ggl.db`). Keep `/data` inside the container. |
| `GGL_LISTEN` | `:8080` | No | `listen` | TCP address the HTTP server binds to. |
| `GGL_LOG_FORMAT` | `text` | No | `log_format` | Structured log output format: `text` or `json`. |
| `GGL_CONFIG` | *(empty)* | No | *(env only)* | Path to an optional YAML configuration file (e.g. `/data/config.yaml`). Unknown YAML keys cause startup to fail. |
| `GGL_TRUSTED_PROXIES` | *(empty)* | Behind a proxy | `trusted_proxies` | Comma-separated IP addresses or CIDRs of reverse proxies allowed to supply the client IP via `X-Forwarded-For`. |
| `GGL_TRUST_CF_CONNECTING_IP` | `false` | No | `trust_cf_connecting_ip` | When `true`, honor `CF-Connecting-IP` from peers in `GGL_TRUSTED_PROXIES`. Enable **only** behind Cloudflare or a proxy that overwrites this header. |
| `KRATOS_PUBLIC_URL` | *(none)* | **Yes** | `kratos_public_url` | Where browsers reach the Kratos public API: a URL (`https://id.example.com`) for a central Kratos, or a path (`/_auth`) that the app proxies. `docker-compose.yml` sets it. |
| `KRATOS_INTERNAL_URL` | *(none)* | **Yes** | `kratos_internal_url` | Where the app reaches the same API, for example `http://kratos:4433`. `docker-compose.yml` sets it. |
| `PORTAL_SETTINGS_URL` | *(empty)* | No | `portal_settings_url` | Account page of a central sign-in service. When set, the app links there instead of showing its own security settings. |
| `ADMIN_ROLE_NAME` | `admin` | No | `admin_role_name` | Value of `metadata_public.role` that makes an identity an administrator. |
| `ADMIN_EMAILS` | *(empty)* | No | `admin_emails` | Comma-separated addresses that are administrators too, once Kratos has verified them. |
| `KRATOS_SECRET_COOKIE`, `KRATOS_SECRET_CIPHER` | *(none)* | Bundled Kratos | *(env only)* | 32 characters each (`openssl rand -hex 16`). Used by the Kratos container only. |
| `GGL_STEAM_API_KEY` | *(empty)* | No | *(env only)* | Instance-wide Steam Web API key used to sync public Steam libraries. Without it, Steam accounts can only sync with a per-account key. |
| `GGL_SYNC_INTERVAL` | `12h` | No | `sync_interval` | Automatic sync period per store account (Go duration, `15m` to `720h`). Leave unset in env/file if you want to edit it live in **Admin → Settings**. |
| `GGL_IGDB_CLIENT_ID` | *(empty)* | No | *(env only)* | Twitch application client ID for IGDB. Enables IGDB matching and metadata; without it, matching uses titles only. |
| `GGL_IGDB_CLIENT_SECRET` | *(empty)* | No | *(env only)* | Twitch application client secret for IGDB (shown only as Set/Not set in **Admin → Settings**). |
| `GGL_STEAMGRIDDB_API_KEY` | *(empty)* | No | *(env only)* | Optional SteamGridDB v2 API key for static horizontal game banners (`920×430` / `460×215`). Shown only as Set/Not set in **Admin → Settings**. |
| `GGL_GIVEAWAY_SOURCES` | `itad,epic,amazon_luna` | No | `giveaway_sources` | Comma-separated giveaway sources. Unknown IDs prevent startup. |
| `GGL_ITAD_API_KEY` | *(empty)* | No | *(env only)* | Optional IsThereAnyDeal API key for giveaways. The admin settings API reports only whether it is set. |

## Accounts and sign-in

### Managing accounts of the bundled Kratos

`kratos/user.sh` runs inside the Kratos container, because the admin API is reachable only there:

```sh
docker compose exec kratos sh /etc/config/kratos/user.sh create            # a regular account
docker compose exec kratos sh /etc/config/kratos/user.sh create --admin    # an administrator
docker compose exec kratos sh /etc/config/kratos/user.sh password alice    # new password, signs out every device
docker compose exec kratos sh /etc/config/kratos/user.sh reset-2fa alice   # lost authenticator and recovery codes
docker compose exec kratos kratos list identities -e http://127.0.0.1:4434
docker compose exec kratos kratos delete identity <identity-id> -e http://127.0.0.1:4434
```

Everyone else normally joins through an invite link. The bundled Kratos sends no email, so a forgotten password is reset with the command above.

### Administrators

An identity is an administrator when its `metadata_public.role` equals `ADMIN_ROLE_NAME` (`admin` by default), or when one of its **verified** email addresses is in `ADMIN_EMAILS`. Nobody else is, whatever the database says, and the admin panel cannot change it. With the bundled Kratos, promote an existing person created with `user.sh` through `ADMIN_EMAILS`; addresses typed in at sign-up are not verified and do not count.

### Central Kratos

`docker-compose.central.yml` runs only the app. Set in `.env`:

```env
KRATOS_PUBLIC_URL=https://id.example.com
KRATOS_INTERNAL_URL=http://ory-kratos:4433
KRATOS_NETWORK=kratos          # Docker network the central Kratos is attached to
ADMIN_ROLE_NAME=admin
# PORTAL_SETTINGS_URL=https://auth.example.com/settings
```

The central Kratos must allow the app to use it from the browser:

- `session.cookie.domain` and `cookies.domain` cover both hosts (`example.com` for `id.example.com` and `games.example.com`).
- `serve.public.cors` allows the app's origin with credentials, the methods `GET`, `POST` and `DELETE`, and the header `Content-Type`.
- `selfservice.methods.passkey.config.rp.id` is the shared parent domain, and `rp.origins` lists the app's origin.
- `session.whoami.required_aal: highest_available`, if people who set up two-step verification must always use it.
- It limits login attempts itself: the browser reaches it directly, so the app's login rate limit does not apply.

Accounts are created and disabled there. Invite links can then only add existing people to groups. Anyone who can sign in to the central Kratos gets an account here on their first visit.

### Moving to Ory Kratos

Versions up to 0.1 kept passwords and sessions themselves, or used OIDC. The upgrade changes how people sign in and keeps every library, group, store account and setting.

1. **Back up `/data/ggl.db`.** The upgrade removes the old password hashes and sessions; going back needs this backup.
2. Set the Kratos variables, and remove `GGL_SETUP_TOKEN` and every `GGL_OIDC_*` variable. The server warns at startup about leftovers.
3. Upgrade the image. Everyone has to sign in again.

On their first sign-in, people get their existing account when one of these matches, in this order:

- `metadata_public.legacy_casdoor_id` of the identity equals the subject of their former OIDC sign-in;
- a verified email of the identity equals the email of their former OIDC sign-in, ignoring case.

If several accounts match, signing in is refused until you decide. Accounts that had only a local password match nothing, and must be linked **before their first sign-in**. Create the identity, look up its id, and link it:

```sh
docker compose exec kratos sh /etc/config/kratos/user.sh create
docker compose exec kratos kratos list identities -e http://127.0.0.1:4434
docker compose exec ggl /ggl link-user <username> <identity-id>
```

Someone who signed in too early has a second, empty account under a similar name. Delete that one in the admin panel, then run `link-user`.

## Secrets handling

### Kratos secrets

`KRATOS_SECRET_COOKIE` and `KRATOS_SECRET_CIPHER` protect sign-in cookies and the secrets Kratos encrypts in its database. Back them up with the master key. Changing the cookie secret signs everyone out.

### Master key (`GGL_MASTER_KEY`)

The master key is never used directly. At startup, GeekGameLibrary derives three isolated 32-byte subkeys via HKDF-SHA256:

- **Token encryption (`token-encryption`):** Encrypts stored store refresh tokens, per-account Steam API keys (`store_credentials`), and in-flight link state (`pending_auth`) using AES-256-GCM with row-bound authenticated data.
- **Image signing (`image-signing`):** HMAC-SHA256 signs `/img/...` proxy URLs.
- **CSRF (`csrf`):** Derives stateless session-bound CSRF tokens.

**Operational rules for `GGL_MASTER_KEY`:**

- **Back it up securely** (for example in a password manager or encrypted secrets store) alongside your database backups.
- **Never lose it:** Without the exact master key, existing `store_credentials` rows cannot be decrypted. Accounts will move to `Reconnect needed` (`credentials_unreadable`) and every user will have to re-link their store accounts.
- **Never rotate it casually:** Multi-version key rotation is not yet implemented in v0.1.0. Changing `GGL_MASTER_KEY` immediately invalidates all stored store tokens, active CSRF tokens, and previously signed image URLs.
- Keep `.env` out of version control and restrict its filesystem permissions (`chmod 600 .env`).

## HTTPS requirement

Always run GeekGameLibrary behind HTTPS in production and set `GGL_BASE_URL=https://games.example.com`.

When `GGL_BASE_URL` uses `https://`:

- Sign-in works: Kratos marks its cookies `Secure`, and browsers allow passkeys only over HTTPS. `http://localhost` is the one exception.
- Responses include `Strict-Transport-Security: max-age=31536000`.
- Cross-origin protection trusts the exact origin from `GGL_BASE_URL`.
- Steam OpenID 2.0 linking works (Steam linking is disabled if `GGL_BASE_URL` is empty).

## Reverse proxies and client IP headers

### Why `GGL_TRUSTED_PROXIES` matters

GeekGameLibrary rate-limits failed login attempts per client IP (20 free failures, then exponential backoff up to 15 minutes) and per username (5 free failures), with a separate per-IP budget for invalid invite tokens (10 free failures).

If the app sits behind a reverse proxy and `GGL_TRUSTED_PROXIES` is empty:

- Every request appears to come from the proxy's IP address.
- All visitors share a single IP rate-limit bucket, so one attacker's failed logins can lock everyone else out.
- The server logs a startup warning whenever `GGL_BASE_URL` is `https://` and `GGL_TRUSTED_PROXIES` is empty.

Set `GGL_TRUSTED_PROXIES` to the exact IP address or Docker subnet of the proxy as seen by the container (for example `172.16.0.0/12`, `10.0.0.0/8`, or the single host bridge IP like `172.17.0.1`). Only list proxies that **overwrite or append reliably to `X-Forwarded-For`** — GeekGameLibrary reads the right-most address in `X-Forwarded-For` that is not itself a trusted proxy.

### Behind Cloudflare

When Cloudflare proxies the site and another reverse proxy (Traefik, nginx) sits between Cloudflare and the container, `X-Forwarded-For` ends with a Cloudflare edge address. Add [Cloudflare's IP ranges](https://www.cloudflare.com/ips/) to `GGL_TRUSTED_PROXIES` next to your own proxy's address so the app skips them and finds the visitor:

```env
GGL_TRUSTED_PROXIES=10.0.0.0/24,173.245.48.0/20,103.21.244.0/22,...,2c0f:f248::/32
```

This keeps working if someone reaches your origin directly, because your proxy then reports their real address. Use `GGL_TRUST_CF_CONNECTING_IP` instead only when the origin accepts traffic exclusively from Cloudflare.

### `GGL_TRUST_CF_CONNECTING_IP`

Enable `GGL_TRUST_CF_CONNECTING_IP=true` **only** when traffic passes through Cloudflare (or a proxy that unconditionally overwrites `CF-Connecting-IP`). Any other proxy passes a client-supplied `CF-Connecting-IP` header through unchanged, which would let an attacker spoof their rate-limit identity on every request. This setting has no effect unless `GGL_TRUSTED_PROXIES` is also configured.

### Reverse proxy examples

All examples below expose GeekGameLibrary at `https://games.example.com`.

#### Traefik (Docker labels)

Attach the container to your Traefik proxy network (remove the host `ports:` binding so traffic flows only through Traefik):

```yaml
services:
  ggl:
    image: ghcr.io/gokhanofficial/geekgamelibrary:0.1
    restart: unless-stopped
    env_file: .env
    volumes:
      - ggl-data:/data
    networks:
      - proxy
    labels:
      - "traefik.enable=true"
      - "traefik.http.routers.ggl.rule=Host(`games.example.com`)"
      - "traefik.http.routers.ggl.entrypoints=websecure"
      - "traefik.http.routers.ggl.tls=true"
      - "traefik.http.routers.ggl.tls.certresolver=letsencrypt"
      - "traefik.http.services.ggl.loadbalancer.server.port=8080"

networks:
  proxy:
    external: true

volumes:
  ggl-data:
```

Set `GGL_TRUSTED_PROXIES` to the `proxy` Docker network CIDR (or Traefik's container IP).

#### Traefik (file provider)

If Traefik routes to `127.0.0.1:8080` using a dynamic file configuration:

```yaml
http:
  routers:
    ggl:
      rule: "Host(`games.example.com`)"
      entryPoints:
        - websecure
      service: ggl
      tls:
        certResolver: letsencrypt

  services:
    ggl:
      loadBalancer:
        servers:
          - url: "http://127.0.0.1:8080"
```

#### Caddy

```caddyfile
games.example.com {
    reverse_proxy 127.0.0.1:8080
}
```

Caddy automatically obtains and renews TLS certificates and forwards `Host`, `X-Forwarded-For`, and `X-Forwarded-Proto`. Set `GGL_TRUSTED_PROXIES` to the proxy address as seen by the container (for example the Docker bridge gateway IP when Caddy runs on the host).

#### nginx

```nginx
server {
    listen 80;
    listen [::]:80;
    server_name games.example.com;
    return 301 https://$host$request_uri;
}

server {
    listen 443 ssl http2;
    listen [::]:443 ssl http2;
    server_name games.example.com;

    ssl_certificate     /etc/letsencrypt/live/games.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/games.example.com/privkey.pem;

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_read_timeout 60s;
    }
}
```

Using `X-Forwarded-For $remote_addr` overwrites any client-spoofed header when nginx is the edge proxy. If another trusted proxy (such as Cloudflare) sits in front of nginx, configure nginx's `real_ip` module or pass `$proxy_add_x_forwarded_for` together with the matching `GGL_TRUSTED_PROXIES` / `GGL_TRUST_CF_CONNECTING_IP` settings.

## Data volume and backups

The app's state lives in `/data/ggl.db` (volume `ggl-data`), and the accounts of the bundled Kratos in `/var/lib/sqlite/db.sqlite` (volume `kratos-data`). Back up both: users are tied to their Kratos identity ids. GeekGameLibrary opens SQLite in **WAL mode** (`journal_mode=WAL`), which creates sibling `ggl.db-wal` and `ggl.db-shm` files while running.

**Do not copy `ggl.db` directly while the container is running.** Without the matching WAL state the copy can be corrupt. Use `ggl backup`, which takes a consistent, checked copy while the server keeps running:

```sh
docker compose exec ggl /ggl backup --keep 14
# prints the path, for example /data/backups/ggl-20260101T030000Z.db
docker compose cp ggl:/data/backups/ggl-20260101T030000Z.db ./backups/
```

`--dir <directory>` writes somewhere else, for example to a second mounted volume that uid `65532` can write to. `--keep <count>` deletes all but the newest copies made by this command in that directory; without it they are all kept. Run the command from cron (with `docker compose exec -T`) for regular backups.

> `/data/backups` is on the same volume as the database. It helps against a bad upgrade or a mistake, not against losing the volume: copy backups to another machine too.

### Backups before migrations

When a new version has database migrations, the server first copies the database to `/data/backups/pre-migration-v<schema version>.db` and logs the path. If that copy fails (for example because the disk is full), it does not migrate and does not start. The copies of the last three migrated versions are kept.

### What backups contain

Backups hold everything the database held at that moment, including the encrypted credentials of store accounts and users deleted since, and, before the move to Ory Kratos, old password hashes. They are readable by the server's user only. Delete old copies when that matters to you.

### Restoring

```sh
docker compose stop ggl
# Remove the WAL files too: they belong to the database being replaced.
docker run --rm --user 65532:65532 -v <project>_ggl-data:/data alpine sh -c \
  'rm -f /data/ggl.db-wal /data/ggl.db-shm && cp /data/backups/pre-migration-v11.db /data/ggl.db && chmod 600 /data/ggl.db'
docker compose start ggl
```

`docker volume ls` shows the full volume name. To go back to an older version, set its image tag before starting: a newer one migrates the restored database again.

### The Kratos database

Stop `kratos` and copy `db.sqlite` from the `kratos-data` volume, or use `sqlite3 .backup` on it.

Always store a separate encrypted backup of `GGL_MASTER_KEY` — a database backup alone cannot decrypt stored store tokens without the key.

## Upgrading

1. Run `docker compose exec ggl /ggl backup` and copy the file off the host (see [Data volume and backups](#data-volume-and-backups)). The server also makes its own copy before it migrates.
2. Update the files and, if pinned, the image tag, then pull and recreate the containers. Coming from 0.1, read [Moving to Ory Kratos](#moving-to-ory-kratos) first.

   ```sh
   git pull
   docker compose pull
   docker compose up -d
   ```

3. Embedded database migrations (`goose`) run automatically at startup before the HTTP server opens for traffic. Check `docker compose logs ggl` for the `starting` log line showing `version` and `migrations_applied`.

## Health check

The container image includes a built-in Docker health check that runs every 30 seconds (`timeout=5s`, `start-period=10s`, `retries=3`):

```dockerfile
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 CMD ["/ggl", "healthcheck"]
```

Because the runtime image is distroless (no shell or `curl`), the binary provides a `healthcheck` subcommand that probes `http://127.0.0.1:<port>/healthz` (derived from `GGL_LISTEN`) and exits `0` on HTTP 200 or `1` otherwise.

You can also probe `GET /healthz` from an external monitor or reverse proxy. It pings SQLite (2-second timeout) and returns:

- `200 OK` with `{"status":"ok"}`
- `503 Service Unavailable` with `{"status":"unavailable"}`

## Steam Web API key

To allow syncing public Steam libraries automatically across all users on your instance:

1. Sign in to [https://steamcommunity.com/dev/apikey](https://steamcommunity.com/dev/apikey) with a non-limited Steam account.
2. Enter your instance's domain name (for example `games.example.com`) and agree to the Steam Web API Terms of Use.
3. Copy the 32-character key and set `GGL_STEAM_API_KEY` in `.env`, then restart the container.

If `GGL_STEAM_API_KEY` is not set, GeekGameLibrary logs a warning at startup. Users can still link Steam accounts (as long as `GGL_BASE_URL` is set), and each user can supply their own per-account Steam Web API key in the UI to sync their own library.

## IGDB credentials

With `GGL_IGDB_CLIENT_ID` and `GGL_IGDB_CLIENT_SECRET` set, a background job looks up every store product in IGDB's `external_games` and attaches it to the canonical IGDB game, so the same game bought on two stores shows up once. Cover art, genres and descriptions then come from IGDB, with store artwork as the fallback. The job resumes where it stopped after a restart, refreshes metadata every 30 days, and re-checks products IGDB did not know after 30 days.

How well a store maps depends on IGDB's data: Steam and GOG ids match well (about 97% of a real test library). Epic and Amazon products are matched by title, because IGDB keys them by ids their library APIs do not return; when the title matches a Steam or GOG game, they still get its IGDB metadata. When an automatic match is wrong, fix it in **Admin → Matching**: merge games that belong together or split a store product into its own game. Manual decisions lock the product and are never overwritten.

Without IGDB credentials everything works, but matching uses normalized titles only and metadata comes from the stores. The job logs one line at startup saying so.

To create Twitch/IGDB client credentials:

1. Go to the Twitch Developer Console at [https://dev.twitch.tv/console](https://dev.twitch.tv/console) and sign in (two-factor authentication is required by Twitch).
2. Register a new application (set OAuth Redirect URL to `http://localhost` or your instance URL; GeekGameLibrary uses the client credentials flow).
3. Copy the **Client ID** into `GGL_IGDB_CLIENT_ID` and generate a **Client Secret** for `GGL_IGDB_CLIENT_SECRET`.

## SteamGridDB API key

With `GGL_STEAMGRIDDB_API_KEY` set, the background matcher fetches community-ranked static horizontal banners (`920×430` / `460×215`) from SteamGridDB v2 (by Steam AppID when linked, otherwise by exact title). Without it, horizontal banners use store artwork (Steam `header`, Epic, GOG, Amazon) with IGDB landscape artwork as fallback.

1. Sign in at [https://www.steamgriddb.com/profile/preferences/api](https://www.steamgriddb.com/profile/preferences/api) and generate a free API key.
2. Set `GGL_STEAMGRIDDB_API_KEY` in the server environment and restart. Existing games are backfilled automatically, or you can click **Refresh banners** in **Admin → Settings**.

## IsThereAnyDeal API key

Epic and Amazon Luna giveaway feeds are enabled by default. ITAD is included when `GGL_ITAD_API_KEY` is set and `itad` is present in `GGL_GIVEAWAY_SOURCES`. The server refreshes at startup and hourly. An admin can queue a refresh with `POST /api/v1/admin/giveaways/refresh` subject to a five-minute manual cooldown.

Set `GGL_GIVEAWAY_SOURCES=epic` to use only Epic, or `GGL_GIVEAWAY_SOURCES=itad` with no ITAD key to disable giveaways. The YAML file accepts the same list as `giveaway_sources`. Changes take effect after restart. Luna uses the server's regional catalog and requires Prime to claim games. Epic uses the US storefront.

1. Sign in to [IsThereAnyDeal](https://isthereanydeal.com/apps/my/) and register an application for your instance to obtain its API key.
2. Set `GGL_ITAD_API_KEY` in the server environment and restart.

Each operator is responsible for following the terms for personal use and requesting approval for other private use. [IsThereAnyDeal API terms](https://github.com/IsThereAnyDeal/API/blob/master/dist/openapi.json).

## Resource usage notes

GeekGameLibrary is lightweight and built to run comfortably on a small shared VPS or Raspberry Pi:

- **Idle memory:** Typically a few tens of megabytes for the static Go binary and SQLite page cache.
- **Bundled Kratos:** One more small process with its own SQLite file. Each password check uses 64 MB for a moment (argon2id).
- **Background sync:** Bounded to at most 3 concurrent store account syncs globally and 1 active run per account.
- **Image proxy:** Streams artwork directly without writing to disk, capped at 15 MiB per image, 30-second upstream timeout, and 16 concurrent upstream fetches. Responses carry `Cache-Control: public, max-age=2592000, immutable` so browsers and CDNs cache artwork efficiently.
- **Disk usage:** Only SQLite metadata is stored (no cached images); a few thousand games across a group of friends typically take a few megabytes on disk.
