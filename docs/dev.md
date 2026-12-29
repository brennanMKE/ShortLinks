# Local Development

Run the full ShortLinks app on your Mac for fast UI iteration — **no PostgreSQL,
no systemd, no migrations required.**

## Quick start (hot-reload)

```bash
./scripts/dev.sh
```

Then open **http://localhost:5173** in your browser.

You land on the dashboard already signed in as the mock admin (`admin@localhost`).
No passkey ceremony, no setup.

## What happens

- The Go API server starts on `:8080` using `STORAGE=json` — an in-memory dev
  store (#0057) pre-seeded with a mock admin user.
- The dev auto-login middleware (#0058) injects a session cookie on every
  unauthenticated request, so the dashboard is immediately accessible.
- The Vite dev server starts on `:5173` and proxies `/api`, `/auth`, `/account`,
  `/admin`, and `/u` to the Go server on `:8080`.
- Svelte HMR keeps the browser in sync with source changes in `web/src/`.
- Ctrl-C stops both processes cleanly.

## Portiko sign-in stand-in (`--portiko`)

By default dev mode signs every request in as the mock admin (`DevAutoLogin`)
and Portiko is skipped. Real Portiko needs Postgres and cannot run with
`STORAGE=json` (`PORTIKO_ENABLED` is refused there), so for exercising the
redirect-based sign-in flow (#0133) use the stand-in:

```bash
./scripts/dev.sh --portiko           # or DEV_PORTIKO=true with STORAGE=json
./scripts/dev.sh --built --portiko
```

- No auto-login: requests are signed out (401 on `/api/me`).
- `GET /auth/portiko/login?return_to=/#/campaigns/x` signs in as the mock admin
  and redirects to the local `return_to` (same-origin paths only, fragment kept).
- `POST /auth/logout` signs out as usual.
- `DEV_PORTIKO=true` without `STORAGE=json` stops startup, so it cannot reach
  production. It is a stand-in only; the real provider is exercised in the
  Postgres integration tests (#0132).

## Trying workspaces locally

`WORKSPACES_ENABLED=true ./scripts/dev.sh` puts the dev user in three made-up
workspaces, one of them suspended (#0201). There is no provisioning API there: that
needs Postgres and Portiko sign-in, as below. The workspace tests fail without
`TEST_DATABASE_URL` instead of skipping; `go test -short ./...` leaves them out.

## Trying external mode locally

External mode (`PORTIKO_ISSUER`, #0194) needs Postgres and a running Portiko
provider; the Postgres integration tests (`TEST_DATABASE_URL=... go test -p 1
./internal/idp ./cmd/shortlinks -run External`; without `TEST_DATABASE_URL` they
skip) drive a full passkey sign-in against an in-process provider, so use these steps
when you want to see it in a browser. The provider is a separate process on its
own origin (`localhost:8200`), ShortLinks runs on `127.0.0.1:8080`, so the two
have separate cookies, as they would in production.

```bash
# 1. Build the provider's command from the Portiko module ShortLinks already depends on.
go build -o /tmp/portiko github.com/Kolonnade/Portiko/cmd/portiko

# 2. A database for the provider (keep it apart from ShortLinks').
createdb portiko_dev
export DATABASE_URL='postgres://localhost:5432/portiko_dev?sslmode=disable'
export ISSUER=http://localhost:8200 WEBAUTHN_RP_ID=localhost WEBAUTHN_RP_ORIGINS=http://localhost:8200
export DEV_INSECURE=true REGISTRATION=open PORT=8200 CRYPTO_KEY=$(openssl rand -hex 32)
/tmp/portiko migrate

# 3. Register ShortLinks as a client.
/tmp/portiko register-client -first-party -scopes openid,profile,email,offline_access \
  go-dev http://127.0.0.1:8080 http://127.0.0.1:8080/auth/portiko/callback dev-secret-0123456789abcdef
/tmp/portiko set-logout-uri go-dev http://127.0.0.1:8080/auth/portiko/backchannel
/tmp/portiko set-events-uri go-dev http://127.0.0.1:8080/auth/portiko/events
# `portiko register-client` can't set post-logout redirect URIs yet (Kolonnade/Portiko#2: https://github.com/Kolonnade/Portiko/issues/2),
# so set it directly.
psql "$DATABASE_URL" -c "UPDATE oauth_clients SET post_logout_redirect_uris = ARRAY['http://127.0.0.1:8080/'] WHERE client_id = 'go-dev'"

# 4. Start the provider (leave it running; sign-in codes are printed in its log).
/tmp/portiko serve
```

In another terminal, with the repository's Postgres (migrated: `migrate -path
migrations -database "$SHORTLINKS_DATABASE_URL" up`) as ShortLinks' database:

```bash
PORT=8080 BASE_URL=http://127.0.0.1:8080 DATABASE_URL="$SHORTLINKS_DATABASE_URL" \
SESSION_SECRET=$(openssl rand -hex 32) ADMIN_EMAIL=you@example.com \
PORTIKO_ISSUER=http://localhost:8200 PORTIKO_CLIENT_ID=go-dev \
PORTIKO_CLIENT_SECRET=dev-secret-0123456789abcdef PORTIKO_CRYPTO_KEY=$(openssl rand -hex 32) \
go run ./cmd/shortlinks serve
```

Checked: the log says `portiko: signing in through the external provider`,
`curl -si http://127.0.0.1:8080/auth/portiko/login` answers `302` to
`http://localhost:8200/oauth/authorize?...`, following it reaches the
provider's `/signin` page, `/id/` answers 404 and `/api/public/home` reports
`"portiko":true`. Open `http://127.0.0.1:8080/` in a browser to sign up with
`you@example.com` (the one-time code appears in the provider's log) and create
a passkey; that last browser step is covered by the automated test but was not
driven by hand. Start ShortLinks before the provider to see the 503 and retry
behavior (`/auth/portiko/login` answers 503 until the provider is up).
`http://127.0.0.1` and `localhost` must be used exactly as shown: a passkey is
bound to the provider's host (`localhost`), and the issuer in the token must
match `PORTIKO_ISSUER` byte for byte.

## Built-SPA mode

To test the production embedding (the same `//go:embed` path used in production):

```bash
./scripts/dev.sh --built
```

This runs `npm run build` first, then `go run ./cmd/shortlinks serve`, serving
the embedded SPA at **http://localhost:8080**. Useful for verifying asset
embedding, favicon, and SPA deep-link handling before deploying.

## Environment variables

All variables have sensible defaults — no `.env` file is needed. Override any
of them before calling the script:

| Variable | Default | Description |
|----------|---------|-------------|
| `STORAGE` | `json` | Must stay `json` for dev mode |
| `BASE_URL` | `http://localhost:8080` | Public base URL |
| `WEBAUTHN_RP_ID` | `localhost` | WebAuthn relying-party ID |
| `WEBAUTHN_RP_ORIGIN` | `http://localhost:8080` | WebAuthn origin |
| `SESSION_SECRET` | *(dev value)* | HMAC signing key — insecure, dev only |
| `ADMIN_EMAIL` | `admin@localhost` | Mock admin email |
| `PORT` | `8080` | Go server port |

Example override:

```bash
ADMIN_EMAIL=me@example.com PORT=9090 ./scripts/dev.sh
```

## Production path is unchanged

`scripts/dev.sh` does not touch `scripts/deploy.sh`, the systemd unit, or any
Postgres migration files. The dev store is engaged solely by `STORAGE=json` and
is refused if that variable is not set.

---

## Verifying mobile rendering (iOS Simulator)

The iOS Simulator runs **genuine mobile Safari**, so it can expose rendering
differences that desktop browsers hide — e.g. `datetime-local` picker sizing
(#0053), responsive layout (#0050), and dark-mode colours (#0051).

### Prerequisites

- **Xcode** installed (App Store or `xcode-select --install`)
- At least one **iOS Simulator runtime** installed  
  (Xcode → Settings → Platforms → add an iOS runtime if none is listed)
- The ShortLinks app must be **running locally** before opening the Simulator

### Quick workflow

```bash
# 1. Start the app (built-SPA mode so the simulator hits the embedded assets)
./scripts/dev.sh --built

# 2. In a second terminal, boot the simulator and open the app
./scripts/sim.sh

# 3. The script prints the screenshot path; open it to review
open /tmp/shortlinks-sim.png
```

### `scripts/sim.sh` options

```
./scripts/sim.sh [URL] [DEVICE_NAME] [OUTPUT_PATH]
```

| Argument | Default | Description |
|----------|---------|-------------|
| `URL` | `http://localhost:8080` | URL to open in Safari |
| `DEVICE_NAME` | `iPhone 17` | Simulator device name |
| `OUTPUT_PATH` | `/tmp/shortlinks-sim.png` | Where to save the screenshot |

Examples:

```bash
# Default — iPhone 17 at localhost:8080
./scripts/sim.sh

# Different device
./scripts/sim.sh http://localhost:8080 "iPhone 17 Pro"

# Custom output path
./scripts/sim.sh http://localhost:8080 "iPhone 17" ~/Desktop/dashboard.png
```

If the simulator is already booted, `sim.sh` reuses it (no error).

### What to check

- **Responsive layout** (#0050): nav collapses, table scrolls horizontally, no
  clipped content at 390 px viewport width.
- **Dark mode** (#0051): colours match the design on both Light and Dark system
  settings (toggle in the Simulator's Settings app or via the Feature menu).
- **Expires field** (#0053): the `datetime-local` input in the Create Short Link
  form should match the height and width of the adjacent text inputs.
- **Favicon** (#0061): the favicon should appear in the Safari address bar and
  in the browser's tab strip.

### Limitations

- This is **manual visual inspection**, not automated E2E testing. There are no
  assertions; you review the screenshots yourself.
- First boot of a simulator can take 30–60 seconds.
- `sim.sh` always uses the first matching device name across all installed
  runtimes; if you have both iOS 17 and iOS 18 runtimes you may get either one.
  Pass the UDID directly via `xcrun simctl boot <UDID>` for precise control.
- The simulator must be able to reach `localhost` on the Mac (it always can —
  the simulator shares the Mac's network stack).
