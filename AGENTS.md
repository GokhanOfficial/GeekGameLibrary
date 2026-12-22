# GeekGameLibrary: agent guide

Self-hosted, invite-only web app that unifies users' Steam, Epic, GOG and Amazon libraries and shows pooled libraries for groups of friends. Read [docs/decisions.md](docs/decisions.md) and [docs/architecture.md](docs/architecture.md) before changing anything structural. Store API knowledge is in [docs/legacy-notes.md](docs/legacy-notes.md).

## Rules

- The repository is public. Never commit personal domains, hostnames, emails, tokens, real store responses or anything identifying. Use `example.com` and anonymized fixtures.
- Code, comments, commit messages and docs are in English. UI strings go through i18n (EN and TR).
- Do not reopen settled decisions in `docs/decisions.md`. If a change requires a different decision, stop and report it.
- Never weaken security defaults: no optional auth, no default secrets, no raw error text in responses, no decrypted credentials on disk.
- Ory Kratos is the only identity and session system (D34). Do not add password handling, session tables or OIDC code to the app, and never expose the Kratos admin API (port 4434).
- Sync must never delete ownership data on a failed or empty fetch (D13).
- Code ported from GPL projects (legendary, heroic-gogdl, nile) keeps a header naming the upstream repo, file and commit.
- Generated code in `internal/db/sqlc` is produced by `sqlc`; edit the queries, not the output.
- Workers do not commit, push or widen scope; the orchestrator commits.

## Commands

Run from the repository root. Go 1.27 (auto-fetched via the `toolchain` line), Node 24 and `make` are required; `CGO_ENABLED=0` everywhere.

- `make generate`: regenerate `internal/db/sqlc` (installs the pinned `sqlc` into `./bin` via `scripts/install-sqlc.sh`). Commit the output; CI fails on a diff.
- `make migration name=<snake_case>`: new goose migration in `internal/db/migrations` (`go tool goose`).
- `make test`: `go test ./...`, then `npm test` (Vitest) in `web/`.
- `make lint`: `go vet`, `golangci-lint` (uses `./bin/golangci-lint` or `$PATH`, skipped if absent; CI always runs it), then `npm run lint` and `npm run typecheck` in `web/`.
- `make build`: `npm ci && npm run build` in `web/`, then a static `bin/ggl` with the SPA embedded.
- `make run`: backend on `:8080`, data in `./data`; needs `GGL_MASTER_KEY` (`openssl rand -base64 32`) and a Kratos on `127.0.0.1:4433` (`make dev-kratos`).
- `make web-dev`: Vite dev server proxying `/api`, `/_auth`, `/img`, `/healthz` to `127.0.0.1:8080` (run `make run` alongside).
- `docker build -t ggl:dev .`: full image build (never on a production host: deployments only pull published images).

## Friction log

Note recurring agent friction as one line in `docs/ax-scratchpad.md`.
