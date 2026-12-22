# Security Policy

## Reporting a vulnerability

Please **do not** report security vulnerabilities through public GitHub issues, discussions, or pull requests.

Instead, report them privately using **GitHub Security Advisories** ("Report a vulnerability" under the repository's **Security** tab).

Include as much of the following as you can:

- A clear description of the vulnerability and its potential impact.
- Step-by-step reproduction instructions or a minimal proof of concept.
- The version or commit SHA tested and relevant configuration (with all secrets redacted).

We aim to acknowledge reports promptly and coordinate a fix before public disclosure.

## Scope

### In scope

- Session validation against Ory Kratos, account linking, the `/_auth/` proxy, the bundled Kratos configuration, CSRF protection, cross-origin checks, and rate limiting.
- Authorization boundaries (instance admin vs regular user, group owner vs member, non-member group isolation, hidden-game visibility).
- Cryptographic handling of `GGL_MASTER_KEY`, derived subkeys, and encrypted database rows.
- Signed image proxy (`/img/...`) signature validation, host allowlist, SSRF protection, and response limits.
- Store connector credential handling, URL/redirect validation, and SQLite query safety.
- Container and build security.

### Out of scope

- Availability or breaking changes of unofficial third-party store APIs (Epic, GOG, Amazon).
- Operator misconfigurations such as exposing the app over plain HTTP, omitting `GGL_TRUSTED_PROXIES` behind a reverse proxy, enabling `GGL_TRUST_CF_CONNECTING_IP` without Cloudflare, or exposing `.env` / `GGL_MASTER_KEY`.
- Vulnerabilities requiring physical or root access to the host running the container.

## What is stored encrypted and how

GeekGameLibrary is designed so sensitive secrets are never stored in plaintext or written to temporary files:

- **Master key (`GGL_MASTER_KEY`):** Provided only via environment variable (32 random bytes, base64). Never logged, printed, or stored in SQLite. Three distinct 32-byte subkeys are derived via **HKDF-SHA256** (`token-encryption`, `image-signing`, `csrf`).
- **Encrypted at rest (AES-256-GCM with row-bound AAD):**
  - `store_credentials`: OAuth refresh/access tokens for Epic, GOG, and Amazon, Amazon device serials, and optional per-account Steam Web API keys. Each ciphertext is bound to its table and row ID via AAD (`store_credentials` + account ID) so rows cannot be swapped.
  - `pending_auth`: Short-lived (15-minute) in-flight link state such as PKCE verifiers, temporary device serials, and Steam OpenID nonces.
  - Unlinking a store account or deleting a user deletes its stored credentials immediately.
- **Hashed (one-way):**
  - Invite tokens are stored only as **SHA-256** hashes; raw tokens are never stored in the database or written to logs.
- **Kept by Ory Kratos, not by GeekGameLibrary:**
  - Passwords (argon2id in the bundled configuration), passkeys, two-step secrets, recovery codes and sessions. GeekGameLibrary stores only the identity id. Session cookies are held in memory as SHA-256 hashes for at most 20 seconds.
- **Never stored:**
  - User store passwords (users always authenticate on the store's own website).
  - Decrypted credentials on disk.
  - Raw external artwork (streamed through the signed `/img/...` proxy without disk storage).
