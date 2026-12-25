# Immich Swipe

Swipe-review your Immich library: right = keep, left = trash. Like a dating app, but for photos (and videos).

![Vue 3](https://img.shields.io/badge/Vue-3.x-4FC08D?logo=vue.js)
![TypeScript](https://img.shields.io/badge/TypeScript-5.x-3178C6?logo=typescript)
![Tailwind CSS](https://img.shields.io/badge/Tailwind-4.x-06B6D4?logo=tailwindcss)

<p align="center">
  <img src="docs/screenshots/home.png" width="960" alt="Immich Swipe home screen (sanitized demo)" />
</p>

<p align="center">
  <img src="docs/screenshots/mobile.png" width="260" alt="Immich Swipe mobile view (sanitized demo)" />
</p>

<p align="center">
  <img src="docs/screenshots/album-picker.png" width="960" alt="Album picker + hotkey mapping (sanitized demo)" />
</p>

> Screenshots are sanitized (no real photos or API keys).

## Features

- Swipe (touch/mouse) or use keyboard/buttons
- Random or chronological review (oldest/newest first)
- Skip videos toggle
- Favorite toggle (press `F`)
- Add-to-album (+ configurable `0–9` hotkeys)
- Undo (Ctrl/⌘+Z or ↑)
- Reviewed cache + stats persisted per server/user
- Preloads the next asset
- Optional self-hosted analytics (Umami) + OpenTelemetry browser traces/stats, configured in-app under **Settings**

## Controls

| Action | Gesture / Key | Button |
|---|---|---|
| Keep | Swipe right / `→` | ✓ |
| Delete (moves to trash) | Swipe left / `←` | ✕ |
| Undo | `Ctrl/⌘+Z` or `↑` | ↶ |
| Favorite | `F` | ♡ |
| Add to album | `0–9` (configured) | Album icon |

## Quickstart

### Local development

```bash
npm install
npm run dev
```

Open `http://localhost:5173`.

### Docker (recommended)

```bash
cp env.example .env
# edit .env (set your Immich server URL and API key)
docker compose up --build
```

Open `http://localhost:2293`.

All configuration is read at **runtime** by the Go backend — no rebuild needed for `.env` changes. Just restart the container.

### GitHub Pages / SPA-only mode

The app can also run as a pure SPA (no Go backend) behind an Nginx reverse proxy. This repo includes a GitHub Actions workflow (`deploy-gh-pages.yml`) that deploys to GitHub Pages on every push to `main`.

In SPA-only mode, API keys are stored in `localStorage` and the browser calls Immich directly.

## Configuration

### Option A: `.env` with Go backend (Docker)

The Go backend reads runtime environment variables (no rebuild needed):

```bash
IMMICH_SERVER_URL=https://immich.example.com
IMMICH_API_KEY_1_NAME=Alice
IMMICH_API_KEY_1_KEY=your-api-key-here
```

Behavior:
- No active session: the **login screen** (`/login`) is always shown — there is no auto-login.
- Login screen has two tabs: **Sign in** with a **Swipe account** (user name + password), or **Create account** (user name + password; the Immich API key is optional and can be added later in Settings). When Immich has OAuth enabled, a **Login with SSO** button is shown.
- SSO sessions use access-token mode: no local account password or API key can be set for them (`unsupported_mode` in Settings).

Env API keys are still used to auto-migrate configured users into local accounts at startup, but they are no longer a separate login path.

### SSO login (Immich OAuth, optional)

If your Immich server uses OAuth/OIDC sign-in, the login page offers an SSO button (label taken from Immich's OAuth config). The backend drives Immich's OAuth flow and converts the result into a swipe session — no extra configuration on the swipe side, except:

- Add the callback URL to your identity provider's allowed redirect URIs: `https://<your-swipe-host>/api/auth/oauth/callback`.
- Behind a reverse proxy, the callback URL is derived from the request (honoring `X-Forwarded-Proto`/`X-Forwarded-Host`). If that guesses wrong, set `SWIPE_PUBLIC_URL=https://<your-swipe-host>` explicitly.

### Local Swipe accounts

Every person signs in with a **Swipe account**. Anyone signed in can set or change a password in **Settings → Account password**. The password is stored PBKDF2-hashed in the sessions database (`IMMICH_SESSIONS_DB`) and is never sent to Immich.

- Env-configured users are **migrated into local accounts automatically** at startup, bound to their env API key.
- **Create account** on the login page sets a user name + password. The Immich API key is optional at creation; add or change it in **Settings → Immich API key**. It is validated against Immich and stored on the server for your account — the browser never sees it.
- Until the account has an Immich API key, proxied requests return `api_key_required` (HTTP 428) and the app sends you to Settings.
- A migrated user name can only be claimed with the exact API key it is bound to.
- SSO (OAuth) sessions do not use a local API key; the Immich access token is used server-side.

Optional runtime variables:
- `TRMNL_STATS_FILE` — path to persist keep/delete counters (see below)
- `MCP_TOKEN` — bearer token for the personal MCP server at `POST /api/mcp` (see [Option E](#option-e-personal-mcp-server-read-only-by-default)); unset disables the endpoint
- `MCP_WRITES` — opt-in write gate for MCP (`1`, `true`, `yes` or `enabled`, case-insensitive); unset/false keeps MCP read-only
- `MCP_ACCOUNT_SERVER_URL` + `MCP_ACCOUNT_USER_NAME` — bind MCP writes to one stored Swipe account (must exist and have an Immich API key); both required before write tools are exposed
- `IMMICH_SESSIONS_DB` — path to a SQLite file that persists login sessions across restarts (see [Session persistence](#session-persistence))
- `SWIPE_PUBLIC_URL` — external base URL of this instance (e.g. `https://swipe.example.com`); only needed for SSO login behind a reverse proxy when the request-derived callback URL is wrong
- `LEGAL_*` — operator identity/contact shown on the public legal pages (see [Privacy, legal and Google Play](#privacy-legal-and-google-play))
- `DEMO_USER_*` — optional public demo login for store review (off by default; see [Demo account for store review](#demo-account-for-store-review))

### Option D: Trmnl e-ink display (keep/delete stats)

A Trmnl e-ink plugin in [`trmnl/`](trmnl/) turns any [Trmnl](https://usetrmnl.com) device into a wall display of your swipe statistics. The Go backend counts actions as they flow through its reverse proxy and exposes them on a public polling endpoint.

**Install**

1. Copy the contents of [`trmnl/`](trmnl/) (a `settings.yml` plus four Liquid layouts) into your own Trmnl plugin.
2. Point the plugin's `polling_url` at your instance: `https://<host>/api/trmnl/stats`
3. Set `refresh_interval` to how often the display should refresh (default `60` minutes).

The endpoint is unauthenticated on purpose (Trmnl devices have no Immich session) and only exposes aggregate counters — no credentials or asset data.

**What gets counted**

| Action | Counted as |
|---|---|
| Delete (moves to trash) | `deleted` +1 per asset |
| Undo delete (restore) | `deleted` −1 per asset |
| Add to album | `kept` +1 per asset |
| Favorite | `kept` +1 |
| Plain swipe-keep | **not counted** (browser-only, no Immich request) |

Counters are tracked per server/user and aggregated in the endpoint's `users` list.

**Persistence**

Counters live in memory by default and reset when the server restarts. Set `TRMNL_STATS_FILE` to persist them to a JSON file after every counted action:

```bash
TRMNL_STATS_FILE=/data/trmnl-stats.json
```

With Docker Compose, bind-mount a directory and point the variable into it:

```yaml
services:
  immich-swipe:
    volumes:
      - ./data:/data
    environment:
      - TRMNL_STATS_FILE=/data/trmnl-stats.json
```

> **Single-instance assumption:** counters are local to one server instance. Do not run multiple replicas behind a load balancer or the totals will diverge.

### Option E: Personal MCP server (read-only by default)

Immich Swipe exposes a personal [Model Context Protocol](https://modelcontextprotocol.io/) server over Streamable HTTP at `POST /api/mcp` (JSON-RPC 2.0, `2024-11-05` through `2025-11-25` protocol revisions). It authenticates with its own bearer token (`MCP_TOKEN`) — no Swipe session or cookie is accepted. By default it is read-only and never proxies to Immich or changes any state; optional narrow write tools are off unless explicitly enabled and scoped to one stored account (see below).

Enable it by setting a secret token:

```bash
MCP_TOKEN=generate-a-long-random-token
```

Unset `MCP_TOKEN` disables the endpoint (all requests get HTTP `401`). Requests without a valid `Authorization: Bearer <MCP_TOKEN>` are also rejected with `401` before the request body is read.

Available read-only tools:

| Tool | Description |
|---|---|
| `get_swipe_stats` | Aggregate keep/delete/total counters plus per-account breakdown |
| `list_accounts` | Account identities (server URL, user name, `hasPassword`/`hasApiKey`, created date) — never password hashes, API keys or email addresses |
| `count_push_devices` | Registered Android push device counts (total/enabled/disabled/by platform) — never tokens or device names |
| `get_health` | Server status, version, database configured and push availability |
| `get_config` | Non-secret configuration: default server URL, version, persistence flags, push/demo flags |

#### Optional account-scoped write tools

Writes are opt-in and require **all** of:

```bash
MCP_WRITES=enabled                 # 1 | true | yes | enabled (case-insensitive)
MCP_ACCOUNT_SERVER_URL=https://immich.example.com
MCP_ACCOUNT_USER_NAME=Alice        # must match an existing stored Swipe account with an Immich API key
```

When the gate is off, or the selector is missing/invalid/points at an account without an Immich API key, write tools are omitted from `tools/list` and calls fail with a clear error (gate off returns an unknown-tool error). The static `MCP_TOKEN` therefore never gains write powers unless the operator explicitly opts in and binds a single account. Account selectors and credentials are never accepted as tool arguments and never returned in output.

| Tool | Effect |
|---|---|
| `keep_asset` | Record a keep in the swipe counters for the bound account (mirrors the app's local keep action; no Immich mutation) |
| `trash_asset` | Move the asset to Immich trash (`DELETE /api/assets`, `force:false`) and increment the bound account's deleted counter |
| `restore_asset` | Restore the asset from trash (`POST /api/trash/restore/assets`) and decrement the bound account's deleted counter |
| `favorite_asset` | Mark the asset as favorite (`PUT /api/assets/{id}`, `isFavorite:true`) and increment the bound account's kept counter |

All write tools take only `assetId` (letters, digits, underscore or hyphen; max 128 chars) and call Immich with the bound account's stored API key (never logged or returned). Excluded on purpose: arbitrary Immich proxy writes, account deletion, credential/API-key/email/password/session changes, admin settings/secrets, push test endpoints, cast-link minting and any raw/unrestricted Immich API access.

Example OpenCode remote MCP configuration:

```json
{
  "mcp": {
    "servers": {
      "immich-swipe": {
        "type": "remote",
        "url": "https://swipe.example.com/api/mcp",
        "headers": {
          "Authorization": "Bearer {file:/root/.config/opencode/secrets/immich_swipe_mcp_token}"
        },
        "oauth": false,
        "disabled": false,
        "codemode": false
      }
    }
  }
}
```

Store the token in the referenced secret file and keep it readable only by its owner (`chmod 600`). Because `/api/mcp` uses its own bearer auth, it is exempt from the browser CSRF check and remains reachable from non-browser MCP clients. All other `/api/` routes behave exactly as before.

### Option B: Swipe account or SSO login

On `/login` you can choose:

1. **Sign in** — **Swipe account** (user name + password + server URL) authenticated against the local accounts table. The account's Immich API key is used server-side; if the account has no key yet you are sent to Settings to add one.
2. **Create account** (user name + password + optional API key + server URL) — creates a local Swipe account. A user name that already has a password cannot be re-created (`account_exists`); a migrated env user can only be claimed with the exact API key it is bound to.
3. **Login with SSO** — shown when Immich has OAuth enabled; creates an access-token session with no local password or API key.

Only opaque Swipe session tokens are kept in the browser — Immich passwords, access tokens and API keys never leave the backend.

### Multi-person sessions

Multiple people can be **logged in at the same time on one device/browser**. Every signed-in person appears in the header switcher (the user badge): tap to switch between them instantly — no re-entering credentials. Per-person state (stats, reviewed cache, review preferences, observability settings) follows the active person automatically.

- **Add a person**: open the header switcher → **Add person** → sign in via `/login` while the existing sessions stay logged in.
- **Sign out**: open the header switcher → **Sign out** next to a person — only that person is removed; if others remain, the app switches to the next one.
- **Expired sessions**: a dead session (401) is removed automatically and the app falls back to the next logged-in person; when none remain you are sent to the login screen.
- Sessions survive page reloads; the last active person is restored on the next visit.
- Legacy single-session data (`immich-swipe-session` in `sessionStorage`) is migrated automatically on first load.

Security note: keeping sessions in `localStorage` (instead of tab-scoped `sessionStorage`) is what allows instant switching after reloads; it means a successful XSS could read session tokens. Swipe session tokens are opaque, not Immich secrets, and expire server-side after 24h.

### Session persistence

Swipe sessions live **in the server's memory by default** and are lost when the server restarts — everyone then has to log in again. To keep all logged-in people signed in across server restarts, point `IMMICH_SESSIONS_DB` at a SQLite file:

```bash
IMMICH_SESSIONS_DB=/data/immich-swipe.db
```

With Docker Compose, bind-mount a directory and point the variable into it:

```yaml
services:
  immich-swipe:
    volumes:
      - ./data:/data
    environment:
      - IMMICH_SESSIONS_DB=/data/immich-swipe.db
```

The backend writes every session (token + Immich API key or access token) through to the database and restores non-expired sessions on startup; the 24h sliding expiry and logouts are persisted too.

> **Security note:** the database file contains Immich credentials in plain text (API keys / access tokens) and PBKDF2-hashed local account passwords. Treat it like a secrets file — keep it inside the container volume with restricted permissions and never commit it. The browser still only ever holds opaque Swipe session tokens.


### Option C: SPA-only mode

In SPA-only / GitHub Pages mode (no Go backend), API keys are stored in `localStorage` and the browser calls Immich directly. Credential login requires the Go backend.

## Privacy, legal and Google Play

Immich Swipe ships three **public** pages that load without signing in, so a store reviewer or a prospective user can read them before creating an account:

| Route | Purpose |
|---|---|
| `/privacy` | What is stored, why, who processes it, retention, transfers, rights |
| `/terms` | Account rules, acceptable use, availability, liability |
| `/account/delete` | How to delete, what is removed, and what stays on Immich |

The pages read their operator identity from `GET /api/legal` (env-only, restart to apply):

```bash
LEGAL_CONTROLLER_NAME="Example Photo Cooperative"
LEGAL_CONTACT_EMAIL=privacy@example.com
LEGAL_CONTACT_ADDRESS="1 Example Street, 1000 AA Amsterdam"
LEGAL_HOSTING_REGION="the Netherlands"
```

With no configuration the pages still render, using neutral fallbacks. Set these before an EU launch or a Play submission — see [`docs/legal.md`](docs/legal.md) for the GDPR checklist.

### Account export and deletion

Signed-in users can open **Settings → Account** to:

- **Export my data** — `GET /api/auth/account/export` returns a JSON copy of the app-local account (user name, optional email, account creation time, whether a password/API key is set), keep/delete counters, and non-secret session metadata. It contains **no Immich secrets and no photo data**.
- **Delete my account** — `DELETE /api/auth/account` requires typing the user name to confirm. It removes the local account row (user name, email, password hash, Immich API key), all Swipe sessions and access tokens for that account, and its keep/delete counters. Immich access tokens are revoked best-effort first; API keys cannot be revoked without their Immich-side id, so revoke those in Immich.

Deletion does **not** delete the user's Immich account, albums, or photos. Those stay on the Immich server, which Swipe only proxies. The deletion page tells the user how to remove the account and revoke the API key in Immich itself.

### Demo account for store review

For Google Play / App Store review, an operator can enable a public demo login:

```bash
DEMO_USER_ENABLED=true
DEMO_USER_NAME=demo
DEMO_USER_PASSWORD=demo
DEMO_USER_API_KEY=<api key of a dedicated Immich user>
# DEMO_USER_SERVER_URL=http://immich.home:2283   # default: IMMICH_SERVER_URL
# DEMO_USER_EMAIL=demo@example.com
```

When enabled, `GET /api/auth/config` exposes `demoEnabled`, `demoUserName`, `demoPassword` and `demoServerUrl` so the login page can offer the credentials, and the reviewer can sign in without an account.

> **Security:** enabling the demo publishes its user name **and password** to anyone who can reach the instance. Use a dedicated Immich user with a non-sensitive library and its own API key — never a personal or admin key — and disable the demo after review.

The Android app is a client to a self-hosted or hosted backend: the **operator** of that deployment is responsible for its privacy policy, data-safety answers, and legal compliance. See [`docs/play-store.md`](docs/play-store.md).

## Observability (Settings)

The app ships with **no analytics or tracing enabled by default** — nothing is sent anywhere until you configure it. Open **Settings** (gear icon in the header) to configure two independent integrations, both persisted in `localStorage` per server/user and applied immediately (no reload).

### Umami (self-hosted analytics)

1. Create a website in your Umami instance and copy its **Website ID**.
2. In Settings, enable Umami and enter your Umami server URL (`https://umami.example.com`).
3. Optional **Host URL** (`data-host-url`) if your Umami dashboard runs on a different origin.

The Umami script (`<server>/script.js`) is only injected while enabled. Page views are sent on every route change, plus custom events: `swipe.keep`, `swipe.delete`, `swipe.undo`, `swipe.album_add`, `swipe.person_filter` (each carrying the asset ID/type, album or person name). Events never throw — if the script fails to load the app keeps working normally (status hint shown in Settings).

### OpenTelemetry (traces + stats)

1. Point an OTLP/HTTP collector at the app (see CORS note below).
2. In Settings, enable OpenTelemetry and enter your collector endpoint, e.g. `https://collector.example.com:4318`.
3. Set the trace **sampling** (0–100%). Default 100% samples every trace root; 0% disables traces but metrics are still reported.

Browser-side instrumentation sends:
- **Traces** to `<endpoint>/v1/traces` — every `/api/*` request (including thumbnails and preloads) gets a span; a `swipe.review_action` span is emitted per keep/delete/undo/album action.
- **Metrics** to `<endpoint>/v1/metrics` every 30s — counters `swipe.kept`, `swipe.deleted`, `swipe.undo`, `swipe.album_added` (attrs: `assetType`, `personFiltered`, `albumName`) and `swipe.person_filter` (attr: `personName`).

Service name is `immich-swipe-web`. Trace payloads contain asset IDs and URLs, so only send them to collectors you trust.

**Collector CORS:** browsers enforce CORS on OTLP/HTTP exports. Configure your collector to allow the origin of this app, e.g. for the OTLP HTTP receiver:

```yaml
receivers:
  otlp:
    protocols:
      http:
        cors:
          allowed_origins:
            - "https://your-app.example.com"
```

**Browser-only scope:** the server's own OTel (traces/metrics for the Go backend) is separate and stays configured via `OTEL_*` env vars (see `env.example`). The Settings page only controls browser-side instrumentation.

**Version pinning:** the OTel JS SDK packages are pinned to exact versions in `package.json` (the instrumentation/exporter packages use a different release line than the core SDK). Bump them deliberately as a set.

## Architecture

The app uses a **Go backend** that serves static files and proxies all Immich API requests:

```
Browser → Go backend (port 8080) → Immich server
         ↕
    localStorage (session tokens, multi-person)
```

- Immich API keys and access tokens stay **server-side** — never in the browser
- Proxy auth depends on session mode: `x-api-key` (API-key login) or Immich `Authorization: Bearer` (account login)
- The browser's Swipe session Bearer is never forwarded to Immich
- No CORS configuration needed
- Session tokens with 24h sliding expiry

The frontend (Vue 3 SPA) authenticates via the backend and all API calls go through the reverse proxy.

## Stored data (localStorage / sessionStorage)

- `immich-swipe-sessions` (localStorage — registry of logged-in persons; legacy `immich-swipe-session` in sessionStorage is migrated on first load)
- `immich-swipe-active-session` (localStorage — which person is active, `serverUrl|userName`)
- `immich-swipe-theme`
- `immich-swipe-skip-videos`
- `immich-swipe-stats:<server>:<user>` (keep/delete counters)
- `immich-swipe-reviewed:<server>:<user>` (already reviewed IDs + decision)
- `immich-swipe-preferences:<server>:<user>` (order mode + album hotkeys)
- `immich-swipe-observability:<server>:<user>` (Umami + OpenTelemetry settings)

## Immich API key permissions

Minimum:
- `asset.read`
- `asset.delete`

If you want albums and favorites, grant the corresponding read/update permissions as well.

## Development scripts

- `npm run dev` (Vite, `5173`, `--host`)
- `npm run build`
- `npm run preview`
- `npm run type-check`
- `npm test`
