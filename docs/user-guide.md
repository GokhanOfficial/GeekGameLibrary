# User Guide

GeekGameLibrary brings your Steam, Epic Games Store, GOG, and Amazon Games libraries into one view and pools libraries with groups of friends so you can see who owns what.

---

## Signing in

Open the site and sign in on the login page. Nothing redirects you elsewhere.

- **Passkey:** click **Sign in with a passkey** and confirm with your fingerprint, face, screen lock or security key.
- **Password:** open the **Password** tab and enter your username or email and your password.
- **Second step:** if your account has two-step verification, enter the code from your authenticator app, or click **Use a recovery code**.

If your session ends while you are using the site, a banner tells you and the page stays as it is. Sign in from the banner to continue where you were.

The person who runs the server creates the first administrator (see the [Deployment Guide](deployment.md#docker-compose-deployment)). Everyone else joins through an invite link, or signs in with their account at the central sign-in service when the server uses one.

---

## Inviting users

GeekGameLibrary is invite-only. There are two kinds of invite links. On a server with a central sign-in service, accounts are created there: invite links then only add people who already have one to a group.

### Instance invites (Admin)

An instance admin can invite new people to create accounts without adding them to any specific group:

1. Open the profile menu (top-right avatar) → **Admin** → **Invites**.
2. Set the **Number of uses** (`1` to `50`) and **Valid for** duration (`1` hour to `30` days).
3. Click **Create invite link**.
4. **Copy the link immediately.** For safety, the full URL is displayed only once. If you lose it, revoke it and create a new one.

### Group invite links (Group Owner)

A group owner can create an invite link directly from their group's page (**Groups** → open group → **Invite links**):

- **Someone without an account** who opens the link creates their account and joins the group in one step.
- **Someone who already has an account** signs in and clicks **Join group**.

Group owners can also add an existing user directly by username on the group's **Members** section.

> Invite links stay valid only while their creator still holds the required authority (an enabled admin for instance invites, or an enabled owner of that group for group invites). Revoking an invite, disabling/deleting its creator, or transferring group ownership invalidates the link for future uses without affecting people who already joined.

---

## Groups

Groups pool libraries among friends. A two-person group works well for sharing with a single friend, and you can belong to as many groups as you like.

### Switching libraries & default group

- Use the **left rail** to switch between **My library** (`Mine`) and any group you belong to.
- The **first group you join** automatically becomes your **default library** (the view you land on when signing in).
- To change your default library (including back to **My library**), open the profile menu → **Settings** → **Preferences** → **Default library**.

### Roles: Owner vs Member

- **Members** can browse the pooled library, see who owns which games, and leave the group at any time.
- **Owners** have all member permissions plus:
  - Rename or delete the group.
  - Add existing users by username or remove members.
  - Create and revoke group invite links.
  - Transfer ownership to another member.

### Leaving a group and transferring ownership

- Regular members can leave from **Groups** → open group → **Leave group**. Your games immediately disappear from that group's pooled view.
- A **group owner** cannot leave while other members remain: click **Make owner** next to another member to transfer ownership first (you stay in the group as a regular member, and existing group invite links are revoked so the new owner creates fresh ones).
- If you are the **only member** in a group you own, leaving deletes the group. Deleting a group removes the group and its invite links only — nobody's personal library or store accounts are affected.

---

## Linking store accounts

Open **Accounts** from the left rail to link and manage your store accounts.

- You can link **multiple accounts per store** (for example, two Steam accounts).
- Each store account can be linked to **only one user** on an instance.
- In-flight link flows expire after **15 minutes**; if one times out, start it again.
- You always sign in on the store's own website — your store password never touches GeekGameLibrary.

### Steam

1. In the **Steam** section, click **Connect** (or **Link another**), then **Continue to Steam**.
2. Sign in on Steam's official OpenID page. GeekGameLibrary receives only your public SteamID64 and returns you to **Accounts**, where your first sync starts automatically.

#### If your Steam library is private

Steam hides owned games unless your **Game details** privacy setting is public. If GeekGameLibrary reports *"Your game list is private"*, click **Fix it** (or **Privacy & API key** on the account) and pick either option:

- **Option 1 — Make game details public:**
  1. Open Steam → your profile → **Edit Profile** → **Privacy Settings**.
  2. Set **Game details** to **Public** (you may keep *"Always keep my total playtime private"* checked if you prefer).
  3. Wait a minute, then click **Sync again**.
- **Option 2 — Use your own Steam Web API key (keeps profile private):**
  1. Visit [https://steamcommunity.com/dev/apikey](https://steamcommunity.com/dev/apikey) while signed in to **that same Steam account** and generate a 32-character key.
  2. Paste the key into the **Steam Web API key** field and click **Save key**.
  3. GeekGameLibrary validates the key against Steam, stores it encrypted (used only for that account), and starts a sync. You can replace or remove the key at any time.

*(Note: Steam linking requires the server operator to set `GGL_BASE_URL`. If the server has no instance-wide `GGL_STEAM_API_KEY`, per-account API keys still allow syncing.)*

### Epic Games Store

Epic does not provide an OAuth redirect for third-party web apps, so linking uses a guided 3-step copy-and-paste flow:

1. Click **Connect** under **Epic Games Store**, review the intro, and click **Start**.
2. Click **Open Epic Games Store sign-in** (opens in a new tab) and sign in to Epic as usual.
3. After signing in, Epic displays a small JSON page containing `"authorizationCode"`. Copy either the code between the quotes or press `Ctrl+A` / `Cmd+A` and copy the whole page — both are accepted.
4. Paste it into GeekGameLibrary and click **Link account**.

### GOG

1. Click **Connect** under **GOG** and click **Start**.
2. Click **Open GOG sign-in** (opens in a new tab) and sign in on GOG's page.
3. After sign-in, GOG redirects to a nearly blank page whose address begins with `https://embed.gog.com/on_login_success` and includes `code=`. Copy the **entire URL** from that tab's address bar.
4. Paste the full URL into GeekGameLibrary and click **Link account**.

### Amazon Games

1. Click **Connect** under **Amazon Games** and click **Start**.
2. Click **Open Amazon Games sign-in** (opens in a new tab) and sign in on Amazon.
3. Amazon redirects to a page that may look blank or show an error — **this is expected**. Ignore the page contents and copy the **entire URL** from that tab's address bar (it contains `openid.oa2.authorization_code=`).
4. Paste the full URL into GeekGameLibrary and click **Link account**.

### Unlinking an account

Click **Unlink** on any store account and confirm. GeekGameLibrary immediately deletes its stored credentials and ownership records (and attempts best-effort device deregistration for Amazon). Any games owned exclusively through that account disappear from your library and your groups.

---

## Syncing

- **Automatic sync:** Every linked account syncs automatically every **12 hours** by default (configurable by the instance admin between 15 minutes and 30 days).
- **Manual sync:** Click **Sync now** on an account to trigger an immediate refresh. Manual sync has a **5-minute cooldown** per account.
- **Safe syncing:** If a store returns an error or unexpectedly returns zero games for an account that previously had games, GeekGameLibrary **keeps your existing library intact** and flags the account instead of wiping your data. Games that genuinely disappear from a normal non-empty sync are marked missing and purged after a 30-day grace period.

### Account statuses and what to do

| Status | Meaning | What to do |
|---|---|---|
| **Working** | Last sync succeeded. | Nothing needed. |
| **Needs attention** *(private profile)* | Steam reports your game details are private; previous games (if any) are kept. | Click **Fix it** to make Game details public on Steam or add your own Steam Web API key. |
| **Needs attention** *(empty fetch)* | The store returned no games; your previous list was kept so nothing was lost. | Wait and try **Sync now** later, or verify the account still has games on that store. |
| **Reconnect needed** | The store rejected the saved token (or credentials could not be read). | Click **Reconnect** and run through the link flow again. |
| **Sync failed** | A temporary network or upstream store error occurred, or the store is unavailable on the server. | Usually resolves on its own on the next retry; try **Sync now** later or check with your instance admin. |

---

## Browsing the library

### Recently added strip

At the top of a library, the **Recently added** strip shows the games that appeared most recently in your own library or in the active group, from any store. Games added after an account's first sync come before the ones imported when it was linked. The date is when a sync first saw the game, not the store's purchase date.

### Filters, search, sorting, and views

- **Ownership menu** (in group views):
  - **All** — Every visible game in the group.
  - **I own it** — Games you own in at least one linked store.
  - **I don't own it** — Games other group members own that you do not.
  - **Everyone owns it** — Games owned by every member of the group (handy for picking co-op games).
- **Stores menu:** Multi-select filter for games owned on any selected store (**Steam**, **Epic**, **GOG**, **Amazon**).
- **Members menu:** In a group view, multi-select filter by specific group members.
- **Search:** Type in the top search bar to filter by title or genre. Accents and letter case are ignored. Large libraries load more games as you scroll.
- **Sort:** **A–Z** (ignores leading "The"/"A"/"An"), **Recently played**, or **Playtime**.
- **View:** Switch between **Cover grid** and **List** view.

### Keyboard shortcuts

| Key | Action |
|---|---|
| `/` | Focus the search bar from anywhere outside a text input |
| `Arrow keys` | Move focus across game tiles in the grid |
| `Home` / `End` | Jump to the first or last game in the grid |
| `Enter` | Open the focused game's detail panel |
| `Esc` | Clear the search box (when focused) or close the open game detail panel |

### Opening and launching games

Click a game (or press `Enter`) to open its detail panel:

- **Games you own** show a **Play** / **Open with \<store\>** button using the store's desktop launcher URI (`steam://`, `com.epicgames.launcher://`, `goggalaxy://`, etc.). **These links require the corresponding desktop store client to be installed** on your computer; your browser will ask permission before opening the launcher.
- **Games you don't own** show who in the group owns them and provide links to the game's store page.

When IGDB has data for a game, the panel also shows its **Time to beat**: main story, main + extras and completionist, with the number of players behind the figures (marked **limited data** below five). If Steam or Epic reports your playtime, a bar compares it with the main + extras time, or the main story time when that is all there is. **Search on HowLongToBeat** only opens that site in a new tab; nothing is fetched from it.

---

## Free games

**Free** in the left rail (the gift icon) lists the current free-to-keep giveaways. Its badge counts the ones you don't own yet, and the library shows a dismissible card for them that returns when a new giveaway appears. Epic Games Store and Amazon Luna are enabled by default. The operator can also enable IsThereAnyDeal with an API key.

- The page updates by itself when a store changes its free games. If Epic is late with its next game, the page says so until the game is there.
- Filter by **Not owned**, **Owned** or **All**, by store, or search by title. Giveaways with something left for you to claim come first, soonest to expire first; ones you already fully own follow, in the same order.
- **Owners** picks whose ownership the cards show: your own library or one of your groups.
- **Claim on …** opens the offer in a new tab. Claim it before the time shown runs out.
- Claiming happens on the store's own site, so sync that account afterwards (the reminder offers **Sync now**). The card then changes to **You own it**.

Amazon Luna offers require an active Prime membership (the card says **Prime required**), and a card also names the store when the game is redeemed somewhere other than where you claim it, which is the account to sync and the store the filter lists it under. Giveaways from [IsThereAnyDeal](https://isthereanydeal.com) are attributed on the Free page.

---

## Hiding a game from groups

If you own a game that you do not want to show up in your groups:

1. Open the game's detail panel.
2. Turn on **Hide this game from my groups**.

Your ownership of that game is immediately hidden from all group libraries (if no other member owns it, the game disappears from the group). The game remains visible in your own **My library**, where you can unhide it at any time. You can only hide games you own.

---

## Privacy

GeekGameLibrary is designed so friends only see what is needed for pooled libraries:

- **What group members can see:**
  - Your display name and chosen avatar color.
  - Which games you own (unless hidden by you) and which store(s) you own them on.
  - Your Steam playtime and recent play timestamps (when Steam reports them), and your Epic playtime totals.
- **What group members can never see:**
  - Your store credentials, OAuth tokens, or Steam Web API keys.
  - Your store account names (shown only to you inside a game's detail panel).
  - Games you have marked as hidden from groups.
  - Your library in groups they do not belong to.

---

## Profile and account security

Open the profile menu (top-right avatar) → **Settings** to manage:

- **Profile:** Change your display name and avatar color.
- **Preferences:** Choose your default library, theme (**Light**, **Dark**, **System**), interface language (**English**, **Türkçe**), and whether to **Hide obscure games by default** (hides rarely rated, barely known titles such as bundle filler or trading-card games that nobody in the view has played recently or for 10+ hours across all libraries).
- **Passkeys:** Add a passkey for this device, or remove one.
- **Password:** Change your password. Doing so signs out all your other devices.
- **Authenticator app:** Turn two-step verification on or off by scanning a QR code.
- **Recovery codes:** Create one-time codes for when you cannot reach your authenticator app. Save them before you confirm.
- **Active sessions:** See every device signed in to your account and sign out any you do not recognize.

Security changes ask you to confirm your sign-in again if it was a while ago. On a server with a central account portal, these settings live there: use **Account & passkey settings** in the profile menu.

Forgot your password or lost your second step? Ask the person who runs the server; they can reset both.

---

## Admin tasks

Instance admins have an **Admin** entry in the top-right profile menu with four tabs:

### Users

View every account on the instance, including who invited them, join date, and group count:

- **Administrators** are marked, but not appointed here: the sign-in service or the server configuration decides (see the [Deployment Guide](deployment.md#administrators)).
- **Disable / Enable:** Disabling locks the user out of this site at once and revokes their active invites while preserving their data. You cannot disable yourself or the last enabled admin.
- **Delete:** Permanently deletes the user's data here: their stored store credentials (with best-effort store unlinking), and its ownership data. Groups owned by the deleted user transfer to the longest-standing remaining member, or are deleted if no one else is in them. Their sign-in account is not deleted, so they could sign in again and start empty; use **Disable** to keep someone out.

### Invites

- Create **instance invites** (max uses `1–50`, valid `1` hour to `30` days; full link shown once).
- Filter across **All**, **Instance**, and **Group** invites.
- Revoke any active invite (instance or group).

### Settings

Inspect effective runtime settings and where each value comes from (`env`, `file`, `db`, or `default`):

- **Sync interval (`sync.interval`):** Editable live (duration between `15m` and `720h`, e.g. `12h` or `90m`) when not locked by `GGL_SYNC_INTERVAL` or the YAML config file. Changes apply to the next scheduled sync without restarting the server.
- **IGDB client ID (`igdb.client_id`), IGDB client secret (`igdb.client_secret`), Steam Web API key (`steam.api_key`):** Environment-only and locked. Secret values are never displayed — only whether they are **Set** or **Not set**.

### Sync overview

Shows every linked store account across all users, sorted with problem accounts first (`needs_reauth`, `error`, `warning`, then `ok`), including last sync time, game count, and user-safe error summaries.

### Cross-store game matching (merge / split)

GeekGameLibrary matches products across stores automatically. With IGDB configured it first uses IGDB's store ids, then falls back to normalized titles (handling casing, punctuation, accents, Roman numerals, and common packaging editions like GOTY/Deluxe while keeping distinct remasters/sequels separate).

When a match is wrong, open **Admin → Matching**:

- **Search** for a game by title to see the store products attached to it.
- **Merge:** select two or more games that are really the same game, pick the one to keep, and confirm. Their store products move into it, and anyone who hid one of the merged games keeps it hidden.
- **Split:** detach a single store product into a game of its own, for example when two different editions were joined.

Merged and split products are locked, so later syncs and IGDB lookups never undo a manual decision.
