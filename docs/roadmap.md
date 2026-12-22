# Roadmap

## MVP phases

| Phase | Scope |
|---|---|
| F0 | Clean slate, repository skeleton (Go module, Vite app, CI, Dockerfile, license, docs) |
| F1 | UI design directions as HTML prototypes; pick one |
| F2 | Core: config, crypto, users, sessions, invites, groups, admin panel foundations |
| F3 | Store connectors: Steam, GOG, Epic, Amazon; upstream-watch workflow |
| F4 | Sync engine, IGDB matching, image proxy |
| F5 | Frontend pages built on the chosen design |
| F6 | EN/TR translations, documentation, deployment |

Live testing with real store accounts starts once the account-linking flows work. End-user testing comes after the MVP is complete.

## After the MVP

Done after the MVP:

- Consent for group membership (D29): adding a user by username sends a pending request the target must accept before joining, nothing of their library is visible until then, and the response does not reveal whether the username exists.
- Sign-in, passkeys and two-step verification through Ory Kratos (D34), replacing local passwords and OIDC (D9, D27).
- Epic Games Store, Amazon Luna, and optional IsThereAnyDeal giveaways with personal and group ownership (D32).

Later:

- Wishlist and price tracking (IsThereAnyDeal, subject to its terms)
- Achievements
- Installed-game detection through a small optional desktop helper
- Notifications (email, Discord)
- More stores: Ubisoft Connect, EA app, itch.io, Battle.net, Humble
