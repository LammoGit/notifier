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

By default the binary reads `config.json` from the current directory, opens/creates `notifier.db` there, and serves the web UI at `http://127.0.0.1:8080`. Filters are read from and written to `scripts/` relative to the working directory.

### CLI flags

| Flag | Default | Description |
|------|---------|-------------|
| `-config` | `config.json` | Path to the JSON config file |
| `-web` | `127.0.0.1:8080` | Web UI listen address; pass `-web ""` to disable |
| `-email-host` | | SMTP host (overrides config/env) |
| `-email-port` | | SMTP port (overrides config/env) |
| `-email-username` | | SMTP username (overrides config/env) |
| `-email-password` | | SMTP password (overrides config/env) |
| `-email-from` | | Sender address (overrides config/env) |
| `-telegram-token` | | Telegram bot token (overrides config/env) |

If the `-config` path was explicitly given and cannot be read, startup fails. If it was left at the default and the file does not exist, the process starts with empty config (environment variables and flags can still supply email/Telegram settings).

### Environment variables

Applied after loading `config.json` and before CLI flags:

- `NOTIFIER_EMAIL_HOST`
- `NOTIFIER_EMAIL_PORT` (integer; invalid values abort startup)
- `NOTIFIER_EMAIL_USERNAME`
- `NOTIFIER_EMAIL_PASSWORD`
- `NOTIFIER_EMAIL_FROM`
- `NOTIFIER_TELEGRAM_TOKEN`

Precedence for email/Telegram credentials is: CLI flag > environment variable > `config.json`. Settings and routes have no environment/flag overrides; those are handled by the config file and web UI.

## Configuration

Start from `config.example.json` (or let the web UI create/update `config.json` on first save):

```json
{
  "email": {
    "host": "smtp.example.com",
    "port": 587,
    "username": "notifier@example.com",
    "password": "app-password",
    "from": "notifier@example.com"
  },
  "telegram": {
    "token": "123456789:your-bot-token"
  },
  "routes": {
    "https://go.dev/blog/": {
      "system": true,
      "email": ["you@example.com"],
      "telegram": ["123456789"],
      "script": "example.js"
    },
    "https://github.blog/": {
      "system": false,
      "telegram": ["@my_channel"]
    },
    "*": {
      "system": true
    }
  },
  "settings": {
    "check_interval_seconds": 60,
    "host_request_delay_seconds": 5,
    "max_concurrent_checks": 4,
    "fetch_attempts": 3
  }
}
```

- `email`: SMTP settings. Port defaults to 587 when 0; port 465 uses implicit TLS, other ports use STARTTLS when advertised. If `from` is empty, `username` is used.
- `telegram`: bot token only. Chat targets are set per route; use numeric chat IDs or `@channel` names. Values containing `:` are rejected as likely bot tokens.
- `routes`: keyed by exact URL, plus `"*"` for the default route. Fields: `system` (bool), `email` (list of addresses), `telegram` (list of chat IDs/channels), `script` (filter filename in `scripts/`, optional).
- `settings`: defaults are 60s interval, 5s delay between requests to the same host, 4 concurrent checks, and 3 fetch attempts. Values `<= 0` in the file are replaced by these defaults.

Configuration changes made through the web UI are written atomically to `config.json` (temp file + rename) and applied to the running process without a restart.

### Web UI

The UI embeds all templates and static assets into the binary. There is **no authentication**; it binds to `127.0.0.1:8080` by default for that reason. Do not expose it to untrusted networks without putting it behind an authenticating proxy.

Routes:

| Path | Purpose |
|------|---------|
| `/` | Redirects to `/pages` |
| `/pages` | Tracked URLs: per-URL hash algorithm, route (system/email/telegram/filter), pause/resume, manual update, URL edit, delete, bulk actions, live status polling |
| `/route` | Default route (`"*"`) |
| `/filters` | List filter scripts in `scripts/`, create/edit/rename/delete |
| `/email` | SMTP settings; saved password is never shown, and can be kept, replaced, or cleared |
| `/telegram` | Telegram bot token; saved token is never shown, and can be kept, replaced, or cleared |
| `/settings` | Check interval, host request delay, max concurrent checks, fetch attempts |

The header shows the number of pending notifications. Per-URL statuses show `new`, `updated <relative time>`, `updating...`, `paused`, or `error: ...`. Paused URLs are skipped by scheduled checks but a manual "Update" still runs them; resuming a URL also queues an immediate update. Deleting a URL removes its pending notifications and its route entry; changing a URL's algorithm clears its stored hash and baseline.

## Notification queue and retry

Notifications are persisted in SQLite rather than sent fire-and-forget:

- When a change is accepted, the new hash/body and all pending notification rows for that change are written in one transaction to `notifier.db` (`pages` and `pending` tables).
- Each row carries URL, channel (`system`, `email`, `telegram`), target (address/chat), message, and optional icon bytes (favicon fetched as PNG for system notifications).
- Delivery is attempted right after the change. Failures remain in `pending` and are retried after each later check of that URL. Deleting a page deletes its pending rows. The SQLite schema is created on startup; legacy `pages.csv` and `pending.json` files, if present, are imported and removed.

## Filters

Filters are plain JavaScript files in `scripts/` (`.js` only, max 256 KB, syntax-checked on save) executed with the embedded goja engine. They are managed from the Filters page, where the editor supports Tab/Shift+Tab to indent/outdent selected lines. Renaming a filter updates all routes that reference it; deleting one clears those route references.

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

There is no stable "stable change" delay: a notification fires on the first check that produces a different hash. Filters are the intended way to ignore noisy changes (see `scripts/example.js`, which compares elements with a target CSS class, and the starter template shown for new filters).

## Docker

The `Dockerfile` builds a Debian slim image with a non-root user, `/data` as the working directory and volume, and `scripts/` pre-copied to `/data/scripts/`. It expects `config.json` at `/data/config.json` (mount it) and runs with `-web 0.0.0.0:8080` by default.

The included `compose.yaml` builds and runs the notifier with a named volume for `/data` (so `config.json`, `notifier.db`, and `/data/scripts` persist) and publishes the web UI on localhost:

```bash
docker compose up -d --build
```

Then open `http://127.0.0.1:8080` to configure it. Or run the image manually:

```bash
docker build -t notifier .
docker run --rm \
  -p 127.0.0.1:8080:8080 \
  -v "$PWD/data:/data" \
  -v "$PWD/config.json:/data/config.json:ro" \
  notifier
```

Note that the web UI is exposed on `0.0.0.0` inside the container, so only publish the port to localhost (as above) or protect it. `config.json` must be writable if you want to save changes from the web UI (mount it read-write, or omit the mount and create one through the UI).

The image contains only `ca-certificates` and the binary. System notifications use `beeep`, which on Linux talks to a desktop notification daemon over D-Bus. A container without access to the host session D-Bus (e.g. `-v /run/user/$UID/bus:/run/user/10001/bus` and matching `DBUS_SESSION_BUS_ADDRESS`) will fail to deliver system notifications; they will stay queued and retried. Email and Telegram work without D-Bus.

## Project layout

```
cmd/notifier/          main entry point
internal/notifier/
  app.go               startup, signal handling, web server, checker lifecycle
  checker.go           scheduling, content extraction, hashing, change handling
  config.go            config loading, env/flag overrides, routing, atomic saves
  fetch.go             HTTP fetch/retry, favicon, hashing helpers
  notify.go            routing to channels, queueing, sending, retries
  render.go            embedded template rendering and static files
  scripts.go           filter file management and goja execution
  store.go             SQLite schema, pages/pending queries, legacy import
  types.go             config/route/page/pending types and defaults
  web.go               HTTP handlers for the web UI and status API
web/
  html/                embedded page templates
  css/, js/            embedded static assets (form handling, status polling, Tab handling)
  starter/filter.js    starter filter template
  embed.go             go:embed declarations
scripts/               filter scripts (example.js and bundled examples)
config.example.json    example configuration
Dockerfile             multi-stage image build
notifier.db            SQLite state file created at runtime (gitignored)
```

No automated test suite is included in the repository.
