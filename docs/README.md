# Documentation

## Running and using GeekGameLibrary

- [Deployment Guide](deployment.md) — Docker Compose setup, bundled or central Ory Kratos, environment variables, secrets handling, Traefik/Caddy/nginx reverse proxy configs, SQLite backups, health checks, and upgrading.
- [User Guide](user-guide.md) — Signing in, invites, groups, step-by-step store linking (Steam, Epic, GOG, Amazon), syncing, library filters, privacy, and admin tasks.

## Architecture and internals

- [Architecture](architecture.md) — Repository layout, SQLite schema, store connector interface, sync engine, matching, HTTP security, and image proxy.
- [HTTP API Contract](api.md) — `/api/v1` endpoints, request/response types, and error codes.
- [Decisions](decisions.md) — Settled product and architectural decisions (`D1`–`D34`).
- [Roadmap](roadmap.md) — MVP phases and planned post-MVP work.
- [Legacy Notes](legacy-notes.md) — Store API protocol notes and lessons carried forward from the earlier prototype.
- [Vitrin Design Reference](design/vitrin-reference.html) — Visual reference prototype for the frontend UI.

## Project policies

- [README](../README.md) — Project overview, quick start, and acknowledgements.
- [Contributing](../CONTRIBUTING.md) — Local development workflow, testing, code rules, and upstream attribution requirements.
- [Security Policy](../SECURITY.md) — Vulnerability reporting, scope, and encryption architecture.
- [Changelog](../CHANGELOG.md) — Release history.
- [Agent Guide](../AGENTS.md) — Rules and commands for contributors and coding agents.
