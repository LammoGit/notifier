# notifier

A small Go daemon that watches web pages for changes and notifies you through desktop (system) notifications, email, and/or Telegram. Each URL has its own route (channels, recipients, and an optional JavaScript filter). All state lives in a local SQLite database (`notifier.db`) and configuration is editable from a built-in local web UI.

## How it works

1. Every `check_interval_seconds` the checker fetches each unpaused URL in `notifier.db`, using a browser-like TLS/HTTP client (Chrome profile, 30s request timeout, automatic cookie jar).
2. It extracts visible text from a fixed set of elements (`a`, `p`, `h1`–`h6`, `span`, `li`, `ul`), prefixes each line with the matching selector, sorts the lines, and hashes them with the page's algorithm (`sha1`, `sha256`, or `md5`).
3. On the first successful check (or after an algorithm change) the current content is stored as a baseline without notifying. If only the raw HTML changes while the hash stays the same, the stored body is refreshed silently.
4. When the hash changes, the route's filter script (if any) runs with the previous and current body. If allowed, the change is committed and notifications are queued for the route's channels. Each queued message is attempted immediately and retried on subsequent checks for that URL until it succeeds.
5. Requests are grouped per host with a delay between requests to the same host and a global concurrency limit. Failed fetches are retried (`fetch_attempts`, with backoff) before recording the error.

Routes are resolved by exact URL match, falling back to the `"*"` default route. If neither exists, only a system notification is sent. A missing `"system"` value also defaults to enabled.

## Build and run

Go 1.27.3 is required. The SQLite driver uses CGO, so a C compiler is needed.

```bash
go build -o notifier ./cmd/notifier
./notifier
```

By default the binary opens/creates `notifier.db` in the current directory and serves the web UI at `http://127.0.0.1:8080`. All configuration, filter scripts, pages, and pending notifications live inside `notifier.db`.

### CLI flags

| Flag | Default | Description |
|------|---------|-------------|
| `-web` | `127.0.0.1:8080` | Web UI listen address; pass `-web ""` to disable |
| `-email-host` | | SMTP host (overrides env/DB) |
| `-email-port` | | SMTP port (overrides env/DB) |
| `-email-username` | | SMTP username (overrides env/DB) |
| `-email-password` | | SMTP password (overrides env/DB) |
| `-email-from` | | Sender address (overrides env/DB) |
| `-telegram-token` | | Telegram bot token (overrides env/DB) |

### Environment variables

Applied after loading the stored config and before CLI flags:

- `NOTIFIER_EMAIL_HOST`
- `NOTIFIER_EMAIL_PORT` (integer; invalid values abort startup)
- `NOTIFIER_EMAIL_USERNAME`
- `NOTIFIER_EMAIL_PASSWORD`
- `NOTIFIER_EMAIL_FROM`
- `NOTIFIER_TELEGRAM_TOKEN`

Precedence for email/Telegram credentials is: CLI flag > environment variable > stored config in `notifier.db`. Settings and routes have no environment/flag overrides; those are handled by the web UI.

## Configuration

Configuration is stored in the `config` table of `notifier.db` as JSON with `email`, `telegram`, `routes`, and `settings` fields:

- `email`: SMTP settings. Port defaults to 587 when 0; port 465 uses implicit TLS, other ports use STARTTLS when advertised. If `from` is empty, `username` is used.
- `telegram`: bot token only. Chat targets are set per route; use numeric chat IDs or `@channel` names. Targets containing `:` are skipped with an error as likely bot tokens.
- `routes`: keyed by exact URL, plus `"*"` for the default route. Fields: `system` (bool), `email` (list of addresses), `telegram` (list of chat IDs/channels), `script` (filter name, optional).
- `settings`: defaults are 60s interval, 5s delay between requests to the same host, 4 concurrent checks, and 3 fetch attempts. Values `<= 0` are replaced by these defaults.

Configuration changes made through the web UI are saved to SQLite in a transaction and applied to the running process without a restart. There is no configuration file; `notifier.db` is the only source of stored configuration.

### Web UI

The UI embeds all templates and static assets into the binary. There is **no authentication**; it binds to `127.0.0.1:8080` by default for that reason. Do not expose it to untrusted networks without putting it behind an authenticating proxy.

Routes:

| Path | Purpose |
|------|---------|
| `/` | Redirects to `/pages` |
| `/pages` | Tracked URLs: per-URL hash algorithm, route (system/email/telegram/filter), pause/resume, manual update, URL edit, delete, bulk actions, live status polling |
| `/route` | Default route (`"*"`) |
| `/filters` | List stored filter scripts, create/edit/rename/delete |
| `/email` | SMTP settings; saved password is never shown, and can be kept, replaced, or cleared |
| `/telegram` | Telegram bot token; saved token is never shown, and can be kept, replaced, or cleared |
| `/settings` | Check interval, host request delay, max concurrent checks, fetch attempts |

The header shows the number of pending notifications. Per-URL statuses show `new`, `updated <relative time>`, `updating...`, `paused`, or `error: ...`. Paused URLs are skipped by scheduled checks but a manual "Update" still runs them; resuming a URL also queues an immediate update. Deleting a URL removes its pending notifications and its route entry; changing a URL's algorithm clears its stored hash and baseline.

## Notification queue and retry

Notifications are persisted in SQLite rather than sent fire-and-forget:

- When a change is accepted, the new hash/body and all pending notification rows for that change are written in one transaction to `notifier.db` (`pages` and `pending` tables).
- Each row carries URL, channel (`system`, `email`, `telegram`), target (address/chat), message, and optional icon bytes (favicon fetched as PNG for system notifications).
- Delivery is attempted right after the change. Failures remain in `pending` and are retried after each later check of that URL. Deleting a page deletes its pending rows. The SQLite schema is created on startup.

## Filters

Filters are JavaScript stored in the `scripts` table of `notifier.db` (`name`, `source`, `modified`; `.js` names only, max 256 KB, syntax-checked on save) and executed with the embedded goja engine. They are managed from the Filters page, where the editor supports Tab/Shift+Tab to indent/outdent selected lines. Renaming a filter updates all routes that reference it; deleting one clears those route references. On a fresh database, `example.js` is seeded once from the embedded starter template (`web/starter/filter.js`) when the `scripts` table is empty.

A filter must define `shouldNotify(input)`. It runs only after the page hash changes. `input` contains:

| Field | Description |
|-------|-------------|
| `url` | Tracked page URL |
| `title` | Page `<title>` text (trimmed) |
| `alg` | Hash algorithm (`sha1`, `sha256`, `md5`) |
| `previousHash` / `hash` | Hex-encoded previous and current hashes |
| `previousBody` / `currentBody` | Raw HTML of the previous and current response bodies |

Return values:

- `true` — notify with the default message (`URL <url> has been updated!`)
- `false` — ignore the change (baseline is still updated)
- a non-empty `string` — notify with this custom message
- an array of strings — notify once per non-empty string

Returning an empty string or empty array suppresses the notification. Any other return type (including objects) is rejected: the script is treated as failed and the default notification is sent. Runtime errors, missing `shouldNotify`, and timeouts also fall back to notifying. Execution is interrupted after 2 seconds. The sandbox has no DOM, `fetch`, Node APIs, or other host bindings — only standard JavaScript.

For compatibility, a function declared with two or more parameters is called as `shouldNotify(previousBody, currentBody, input)`; functions with zero or one parameter receive `input` as their first argument.

There is no "stable change" delay: a notification fires on the first check that produces a different hash. Filters are the intended way to ignore noisy changes (see the seeded `example.js`, which compares elements with a target CSS class).

## Docker

The `Dockerfile` builds a Debian slim image with a non-root user, `/data` as the working directory and volume (holding `notifier.db`), and no extra files beyond the binary and CA certificates. It runs with `-web 0.0.0.0:8080` by default.

The included `compose.yaml` builds and runs the notifier with a named volume for `/data` (so `notifier.db` persists) and publishes the web UI on localhost:

```bash
docker compose up -d --build
```

Then open `http://127.0.0.1:8080` to configure it. Or run the image manually:

```bash
docker build -t notifier .
docker run --rm \
  -p 127.0.0.1:8080:8080 \
  -v "$PWD/data:/data" \
  notifier
```

Note that the web UI is exposed on `0.0.0.0` inside the container, so only publish the port to localhost (as above) or protect it.

The image contains only `ca-certificates` and the binary. System notifications use `beeep`, which on Linux talks to a desktop notification daemon over D-Bus. `compose.yaml` forwards the host session bus at `/run/user/${NOTIFIER_UID:-1000}/bus`, sets `DBUS_SESSION_BUS_ADDRESS` accordingly, and builds the container user with the same UID/GID (default `1000:1000`) so D-Bus authentication succeeds. If your host user has a different numeric UID or GID, run compose with `NOTIFIER_UID=$(id -u) NOTIFIER_GID=$(id -g) docker compose up -d --build`. Without the bus mount the system notifications stay queued and retried; email and Telegram work without D-Bus.

## Project layout

```
cmd/notifier/          main entry point
internal/notifier/
  app.go               startup, signal handling, web server, checker lifecycle
  checker.go           scheduling, content extraction, hashing, change handling
  config.go            stored config, env/flag overrides, routing, saves
  fetch.go             HTTP fetch/retry, favicon, hashing helpers
  notify.go            routing to channels, queueing, sending, retries
  render.go            embedded template rendering and static files
  scripts.go           filter storage, example seeding, and goja execution
  store.go             SQLite schema and pages/pending queries
  types.go             config/route/page/pending types and defaults
  web.go               HTTP handlers for the web UI and status API
web/
  html/                embedded page templates
  css/, js/            embedded static assets (form handling, status polling, Tab handling)
  starter/filter.js    starter filter template (seeded as example.js)
  embed.go             go:embed declarations
compose.yaml           Docker Compose setup with a named volume
Dockerfile             multi-stage image build
notifier.db            SQLite state file created at runtime (gitignored)
```

No automated test suite is included in the repository.
