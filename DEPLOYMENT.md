# Deploying ShortLinks

End-to-end instructions for deploying ShortLinks on an AWS EC2 instance running
**Amazon Linux 2023 (AL2023)**, and for redeploying after a code change.
ShortLinks is a single Go binary (with the Svelte SPA embedded via `//go:embed`)
sitting behind Apache (`httpd`), backed by PostgreSQL, and managed by systemd.
The service listens on `127.0.0.1:8080`; Apache terminates TLS for
`go.sstools.co` and reverse-proxies to it.

If you are running your own instance under a different domain, substitute your
domain wherever `go.sstools.co` appears in these instructions (vhost, certificate
paths) and set `BASE_URL`, `WEBAUTHN_RP_ID`, and `WEBAUTHN_RP_ORIGIN` in the
config accordingly — no code change is required. `BASE_URL` alone determines the
short links the app shows, copies, exports, and encodes into QR codes; nothing
in the Go binary or the SPA bundle carries a compiled-in domain.

---

## 1. Prerequisites

Provision and prepare the host before deploying:

- **EC2 instance** running Amazon Linux 2023.
- **Apache (`httpd`)** installed with SSL support. On AL2023 the proxy modules
  are included in the base `httpd` package — no `a2enmod` step is needed:

  ```bash
  sudo dnf install -y httpd mod_ssl
  sudo systemctl enable --now httpd
  ```

- **PostgreSQL** installed and initialised. AL2023 requires an explicit
  `--initdb` before the first start:

  ```bash
  sudo dnf install -y postgresql15-server postgresql15
  sudo postgresql-setup --initdb
  sudo systemctl enable --now postgresql
  ```

- **Node.js 20+** — used only at build time to compile the Svelte SPA; not
  needed at runtime. Install via NodeSource:

  ```bash
  curl -fsSL https://rpm.nodesource.com/setup_20.x | sudo bash -
  sudo dnf install -y nodejs
  node --version   # should print v20.x or newer
  ```

- **Go 1.26+** — used to compile the Go binary. AL2023's `dnf` ships an older
  Go version; install from the official tarball instead. The snippet below
  auto-detects the CPU architecture (`amd64` for Intel/AMD, `arm64` for
  Graviton) and downloads the matching tarball. Check <https://go.dev/dl/> for
  the current stable version and update `GO_VERSION` accordingly:

  ```bash
  GO_VERSION=1.26.3
  GOARCH=$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')
  curl -OL https://go.dev/dl/go${GO_VERSION}.linux-${GOARCH}.tar.gz
  sudo rm -rf /usr/local/go
  sudo tar -C /usr/local -xzf go${GO_VERSION}.linux-${GOARCH}.tar.gz
  echo 'export PATH=$PATH:/usr/local/go/bin' | sudo tee /etc/profile.d/go.sh
  echo 'export PATH=$PATH:$(go env GOPATH)/bin' | sudo tee -a /etc/profile.d/go.sh
  source /etc/profile.d/go.sh
  go version   # go1.26.3 linux/arm64  (or amd64 on Intel/AMD instances)
  ```

  Log out and back in after this step so the PATH change is picked up by all
  future shells (including any deploy scripts that open a new session).

- **`golang-migrate` CLI** installed (used to apply schema migrations):

  ```bash
  go install -tags 'postgres' github.com/golang-migrate/migrate/v4/cmd/migrate@latest
  migrate --version   # confirms the binary is on PATH
  ```

- **DNS**: the wildcard `*.sstools.co` (and therefore `go.sstools.co`) already
  resolves to this EC2 instance's public IP. Confirm with
  `dig +short go.sstools.co` before requesting a TLS certificate.

- **`openssl` and `certbot`** available:

  ```bash
  sudo dnf install -y openssl certbot python3-certbot-apache
  ```

Clone the repository onto the instance (e.g. into `/opt/shortlinks`) and run all
build commands from the repo root unless noted otherwise:

```bash
sudo git clone https://github.com/brennanMKE/ShortLinks.git /opt/shortlinks
cd /opt/shortlinks
```

---

## 2. Database setup

The one-time bootstrap creates the application **login role** and **database**.
It does not create any tables — the schema is owned by `golang-migrate` and is
applied in the Migrations step below.

**Set the password first.** `scripts/db/create.sql` ships with the placeholder
password `CHANGE_ME_IN_PRODUCTION`. Edit the file and replace it with a real,
strong secret, and keep that secret out of source control:

```bash
# scripts/db/create.sql, in the CREATE ROLE line:
CREATE ROLE shortlinks LOGIN PASSWORD '<your-strong-password>';
```

Then create the role and database as the `postgres` superuser:

```bash
sudo -u postgres psql -f scripts/db/create.sql
```

> On AL2023, the `postgres` system user is created by the `postgresql15-server`
> package. If `sudo -u postgres psql` fails with "must be run as root", ensure
> the PostgreSQL service is running (`sudo systemctl status postgresql`) and that
> `postgresql-setup --initdb` completed successfully.

The role creation is idempotent. `CREATE DATABASE` cannot be guarded with
`IF NOT EXISTS` in PostgreSQL, so re-running against an existing database raises
a harmless "database already exists" error you can ignore.

> To reset a development database to a clean slate (this **permanently destroys
> all data** — never run in production):
>
> ```bash
> sudo -u postgres psql -f scripts/db/drop.sql
> ```

---

## 3. Configuration

All runtime configuration is loaded from environment variables. In production
these live in `/etc/shortlinks/config.env`, which the systemd unit loads.

Copy the example file from the repo and edit it in place:

```bash
sudo mkdir -p /etc/shortlinks
sudo cp .env.example /etc/shortlinks/config.env
sudo chmod 600 /etc/shortlinks/config.env
sudo nano /etc/shortlinks/config.env
```

Fill in every value. The variables present in `.env.example` are:

| Variable | Notes |
|----------|-------|
| `PORT` | Local port the Go service listens on. Keep `8080` to match the Apache vhost. |
| `BASE_URL` | Public base URL, e.g. `https://go.sstools.co`. This is the base of every short link the app displays, copies, exports to CSV, and encodes into a QR code, as well as the base of the verification/recovery links in outgoing email — set it to the domain users will actually visit. A trailing slash is trimmed. |
| `DATABASE_URL` | `postgres://shortlinks:<your-password>@localhost:5432/shortlinks?sslmode=disable` — the password **must** match the one you set in `scripts/db/create.sql`. |
| `WEBAUTHN_RP_ID` | The bare domain the browser is on, e.g. `go.sstools.co`. Must match exactly. |
| `WEBAUTHN_RP_ORIGIN` | Full origin, e.g. `https://go.sstools.co`. |
| `SESSION_SECRET` | Random 32-byte hex string used to HMAC-sign session cookies. Generate one (see below); never commit it. |
| `SES_SMTP_HOST` | AWS SES SMTP endpoint, e.g. `email-smtp.us-east-1.amazonaws.com`. |
| `SES_SMTP_PORT` | SMTP port, typically `587`. |
| `SES_SMTP_USERNAME` | IAM-derived SES SMTP username. |
| `SES_SMTP_PASSWORD` | IAM-derived SES SMTP password (not an AWS root key). |
| `EMAIL_FROM` | From address for verification/recovery email, e.g. `ShortLinks <noreply@sstools.co>`. |
| `CACHE_MAX_COST` | Max cached redirect entries (default `10000`). |
| `CACHE_TTL_SECONDS` | Redirect cache entry TTL in seconds (default `300`). |
| `ADMIN_EMAIL` | Email of the admin account. The `seed` command creates this user row with `is_admin = true`; the admin then enrolls a passkey via the **Recover account** flow (see "First admin login" below). Also used to promote any future registrant with this email to admin. |

Generate the session secret with:

```bash
openssl rand -hex 32
```

Paste the output as the `SESSION_SECRET` value. Rotating this secret later
invalidates all active sessions.

### Embedded Portiko provider (optional, off by default)

Release #0130 adds an identity provider served under `/id`. **Leave it off
until you mean to use it**: with `PORTIKO_ENABLED` unset the binary behaves as
before and nothing is created in the database. With it on, ShortLinks signs
people in through it (#0132; migration 000028 adds the `rp_sessions` table, which
stays empty while it is off). Everyone is signed out once at the switch-over, and
the SPA must be the #0133 build before the switch is turned on, because the
old passkey routes stop answering. To turn it on for an instance, add to `/etc/shortlinks/config.env`:

```bash
PORTIKO_ENABLED=true
PORTIKO_CRYPTO_KEY=<openssl rand -hex 32>      # keep it; losing it loses the provider's signing keys
PORTIKO_CLIENT_SECRET=<openssl rand -hex 32>
PORTIKO_TRUSTED_PROXIES=127.0.0.1,::1          # Apache runs on the same host
```

Then restart. The `shortlinks` role owns its database, so it can create the
`portiko` schema itself; to create it by hand instead, run
`CREATE SCHEMA portiko AUTHORIZATION shortlinks;` first. Check it with
`curl -s https://<host>/id/.well-known/openid-configuration` (the issuer is
`https://<host>/id`) and `curl -s https://<host>/id/health`. If the provider cannot start (a wrong key, an unreachable schema, a
30-second startup timeout) the service logs the error and keeps running
without it: `/id/...` answers 503 and everything else is unaffected.

**`DATABASE_URL` encoding.** This change also upgrades `pgx` (5.9 to 5.11),
which parses connection URLs more strictly. A password or user name containing
`@`, `:`, `/`, `?` or `#` must be percent-encoded in `DATABASE_URL` (for
example `@` as `%40`). Check each instance's URL before deploying; a URL that
only worked by accident will now fail at startup. Each instance has
its own key, secret and schema; accounts are not shared. The full variable list
is in [docs/configuration.md](docs/configuration.md#embedded-portiko-provider-id).

To copy the instance's existing users and passkeys into the provider, run
`shortlinks portiko-import --dry-run` and then `shortlinks portiko-import` with
the same environment as the service (see
[docs/configuration.md](docs/configuration.md#importing-existing-accounts-and-passkeys-portiko-import)).
It is idempotent and a no-op while `PORTIKO_ENABLED` is off.

### External Portiko provider (optional, off by default)

An instance can instead sign in through a standalone Portiko provider on another
host (#0194), for example `go.beerbeerbeer.me` through
`https://accounts.beerbeerbeer.me`. Leave `PORTIKO_ISSUER` unset on every other
instance: unset, nothing changes. Do not combine it with `PORTIKO_ENABLED=true`
(startup stops). Before starting the instance, the provider's operator registers
the client (client id, secret, redirect, post-logout, back-channel logout and
events URIs; the list is in
[docs/configuration.md](docs/configuration.md#signing-in-through-an-external-portiko-provider)).
Then `/etc/shortlinks/config.env` needs, besides the usual `BASE_URL`,
`DATABASE_URL`, `SESSION_SECRET` and `ADMIN_EMAIL`:

```bash
PORTIKO_ISSUER=https://accounts.beerbeerbeer.me
PORTIKO_CLIENT_ID=<the registered client id>
PORTIKO_CLIENT_SECRET=<the registered secret>
PORTIKO_CRYPTO_KEY=<openssl rand -hex 32>      # this instance's own; keep it, rotating it signs everyone out
```

Not needed: `WEBAUTHN_RP_ID`, `WEBAUTHN_RP_ORIGIN`, `PORTIKO_DATABASE_URL`,
`PORTIKO_TRUSTED_PROXIES` (the last two log a warning if set). The instance
still needs its Postgres database (migration 000028's `rp_sessions` table) and
needs to reach the issuer over https (and be reachable from it: the provider
POSTs back-channel logouts and profile events to `BASE_URL/auth/portiko/...`,
so Apache must pass those through). If the provider is down when the service
starts, the service starts anyway: sign-in answers 503 and the log says
`portiko: the external provider is not reachable` until it can bind (retrying up
to once a minute); check `curl -si https://<host>/auth/portiko/login` (a `302` to
the issuer means it is bound). `/id` answers 404.

**First admin on a fresh instance.** Run `shortlinks seed` first, with the same
environment as the service: it creates the `ADMIN_EMAIL` user row as an active
admin (checked in external mode: it needs no WebAuthn settings and prints a
Portiko-specific hint). Then sign in at the provider with that same, verified
email (create the provider account first if it has none). The first sign-in
links `users.subject` to that row by email match, and skips the
`registrations_enabled` gate because the row already exists. Section 10's
**Recover account** flow does not apply in external mode: `/auth/recover` and
the other passkey routes answer 404, and passkeys live at the provider (lost
ones are recovered there).

---

## 4. Build

Build the Svelte SPA first; its output (`web/dist/`) is embedded into the Go
binary at compile time. Then build the binary:

```bash
cd web && npm ci && npm run build
cd ..
go build -o shortlinks ./cmd/shortlinks
```

This produces a `shortlinks` binary in the repo root with the front-end assets
embedded. Move it to a stable location referenced by the systemd unit:

```bash
sudo install -m 0755 shortlinks /usr/local/bin/shortlinks
```

---

## 5. Migrations

Apply the database schema with `golang-migrate`, pointing it at the migration
files in `migrations/` and the database URL from your config:

```bash
export DATABASE_URL='postgres://shortlinks:<your-password>@localhost:5432/shortlinks?sslmode=disable'
migrate -path migrations -database "$DATABASE_URL" up
```

Migration files are named `NNNN_description.{up,down}.sql` and run in order. Run
this again on every deploy that introduces new migrations (see **Updating**).

---

## 6. Seed

Create the admin user (from `ADMIN_EMAIL`) and a test link. The seed command is
idempotent and safe to re-run:

```bash
/usr/local/bin/shortlinks seed
```

This pre-authorizes the `ADMIN_EMAIL` address as the first admin and inserts a
test link (pointing to `https://www.wikipedia.org`) so you can confirm the
redirect path works before registering.

---

## 7. systemd

The service runs as an unprivileged `shortlinks` system user. Create it once
before installing the service:

```bash
sudo useradd --system --no-create-home shortlinks
```

Then install the unit, reload systemd, and enable the service so it starts on
boot and is restarted automatically on failure:

```bash
sudo cp deploy/systemd/shortlinks.service /etc/systemd/system/shortlinks.service
sudo systemctl daemon-reload
sudo systemctl enable --now shortlinks
sudo systemctl status shortlinks
```

Confirm the service is healthy from the host before fronting it with Apache:

```bash
curl -fsS http://127.0.0.1:8080/health
```

---

## 8. Apache

Install the virtual host config from the repo and reload Apache. On AL2023,
drop the file directly into `/etc/httpd/conf.d/` — any `.conf` file in that
directory is loaded automatically; there is no `a2ensite` command. The vhost
terminates TLS and proxies all traffic to `127.0.0.1:8080`, with `/api/events`
proxied using `flushpackets=on` so Server-Sent Events flush immediately.

```bash
sudo cp deploy/apache/go.sstools.co.conf /etc/httpd/conf.d/
sudo systemctl reload httpd
```

**MCP (`/mcp`).** The template also has a block for `/mcp`, the endpoint AI
agents use ([docs/mcp.md](docs/mcp.md)). The catch-all `ProxyPass /` would
already carry it: the `Authorization` header, the `Origin` header the
server's cross-origin check reads (which is why `ProxyPreserveHost On` must
stay) and the POST body all pass through. The server is stateless and
replies with plain JSON, so nothing is strictly required. The block adds
`flushpackets=on`, `SetEnv no-gzip 1` and `timeout=120` so that a streamed
response would not be buffered, gzipped or cut off at the default 60 seconds.
It must stay above the wildcard line. Apache does not rate limit; the app
does (600 requests/minute per token).

The same template applies to every instance on the host (go.opencircuitsf.com,
go.dustalmanac.com, go.coupledozen.com, go.shouteureka.com): change
`ServerName`, the certificate paths and the backend port. Existing vhosts
keep working without the block, so adding it is optional per instance. To
roll it out, merge the `/mcp` block into each vhost, then:

```bash
sudo apachectl configtest && sudo systemctl reload httpd
SHORTLINKS_TOKEN=slk_… scripts/mcp-smoke.sh https://go.sstools.co
```

---

## 9. TLS

The virtual host references certificate paths under
`/etc/letsencrypt/live/go.sstools.co/`. Obtain a Let's Encrypt certificate with
Certbot, which will also wire it into the Apache config:

```bash
sudo certbot --apache -d go.sstools.co
```

Certbot installs a renewal timer automatically. After it completes, reload
Apache once more if Certbot did not already do so:

```bash
sudo systemctl reload httpd
```

Verify HTTPS end to end:

```bash
curl -fsS https://go.sstools.co/health
```

---

## 10. First admin login

> With `PORTIKO_ISSUER` set (external mode) this section does not apply: see "First admin on a fresh instance" under [External Portiko provider](#external-portiko-provider-optional-off-by-default).

The `seed` command (step 6) creates the admin user row (`ADMIN_EMAIL`,
`is_admin = true`, `active = true`) but does **not** enroll a passkey. To
obtain the first passkey you must use the **Recover account** flow — not the
Register flow. This is by design: registration rejects an already-registered
email, so trying to register `ADMIN_EMAIL` after the seed silently does nothing.

### Why the Recover account flow

Recovery adds a passkey to an **existing** account without creating a new user
row, and it does not check the `registrations_enabled` gate. It is the correct
path for any account that already exists but has no passkey yet — including the
seeded admin.

### Steps

1. Open `https://go.sstools.co` in a browser.
2. On the login page, click **"Recover account / lost passkey"** (below the
   main login form).
3. Enter the `ADMIN_EMAIL` address and submit. The page shows a generic
   confirmation — no account-existence information is revealed.
4. Check your inbox for the recovery email. **Email delivery must be working**
   (SES credentials configured in `/etc/shortlinks/config.env`) before this
   step will succeed; see issue #0045 for SES setup.
5. Click the link in the email. The browser opens the recovery ceremony page,
   which calls `navigator.credentials.create()` to enroll a new passkey (Touch
   ID / Face ID / iCloud Keychain). WebAuthn requires HTTPS — the Let's Encrypt
   certificate from step 9 is required.
6. After the passkey ceremony completes you are redirected to the dashboard as
   the admin user. `is_admin` is preserved throughout recovery; the admin's
   user row is unchanged.

### Enabling registration for other users

`registrations_enabled` defaults to `false`. Once you are logged in as admin,
open **Admin → Settings** and toggle it on before inviting additional users to
register. Non-admin users use the **Register** form (not Recover account) and
must receive an email verification link to complete their enrollment. While
registration is off, the Login screen hides the Register option.

### Primary URL (signed-out home page)

Each instance decides where a signed-out visitor to its bare home page goes.
Sign in as admin, open **Admin → Settings → Primary URL**, and enter the
absolute `https://` URL of the site the short links promote, e.g. on
`go.example.com` enter `https://www.example.com/`. The URL must not be on the
instance's own host (`BASE_URL`). Leave it empty to keep showing the sign-in
screen. The redirect only happens while **Registrations enabled** is off, and
after a 3 second pause with a "Go now" link and a small "Sign in" link.
`/#/login`, signed-out deep links, emailed `/auth/*` links, `/u/{key}` short
links, QR codes, `/api/*`, and `/health` are not affected. Changes take effect
on the next page load and are recorded in the audit log as `settings.updated`.
There is no default value for any deployment; each operator sets their own.

---

## Updating (redeploy)

### Recommended: the gated deploy script

From the repo checkout on the host, on the latest commit:

```bash
git pull --rebase origin main
./scripts/deploy.sh
```

`scripts/deploy.sh` runs the entire redeploy with a verification gate at every
step and **refuses to restart the service unless a genuinely fresh binary is
ready**. In order it: rebuilds the SPA (failing if it produced no hashed
assets), builds the Go binary and verifies with `grep -a` that the binary
actually **embeds the bundle it just built** (catching the most common failure —
a binary built against a stale `web/dist`), asks for a `[y/N]` confirmation,
installs to the path in the systemd unit's `ExecStart` and `systemctl restart`s,
then curls the live site and fails unless it is serving that exact bundle. If
any artifact isn't what's expected it stops with an error (and prints a
diagnosis for the embed check) instead of shipping a broken deploy. Override
defaults with `SERVICE=… PUBLIC_URL=… BIN=… ./scripts/deploy.sh`.

**`scripts/deploy.sh` does not run `migrate` at all** — it only builds the
SPA, builds and installs the binary, and restarts the service. If the
commit being deployed added new migration files, running the script alone
is not a complete deploy: run `migrate ... up` (section 5, "Migrations")
**before** running `./scripts/deploy.sh`, so the schema is already in the
state the freshly built binary's queries expect by the time the service
restarts onto it. See the next section for how to tell whether this is
needed.

### Is a migration needed this deploy?

A migration is required only when someone added a
`migrations/NNNN_*.{up,down}.sql` pair — pure handler/frontend/query changes
never need one. Check before deploying:

```bash
git diff --name-only <last-deployed-sha>..HEAD -- migrations/   # any output => yes
# or compare the DB's applied version to the highest migration file:
migrate -path migrations -database "$DATABASE_URL" version
```

**The campaigns feature deploy needs this.** It ships **four** new migrations —
`000010_create_campaigns`, `000011_links_campaign_and_utm`,
`000012_clicks_campaign_and_bot`, and
`000013_enforce_session_passkey_not_null` (see `docs/database.md` for what
each adds) — unlike the `v0.2.0` release, which changed no migration files
and was a binary-plus-SPA-only deploy. Run

```bash
migrate -path migrations -database "$DATABASE_URL" up
```

> **`000013` can abort, and it is the only migration in this repo that can.**
> It repairs five `NOT NULL` constraints missing from `sessions` and
> `passkey_credentials` on any database created before commit `791e7d3`
> (see [issues/0111.md](issues/0111.md)). Rather than guess a value for a
> NULL `user_id` — a foreign key to an unknown user — it **checks first and
> refuses to change anything** if it finds a row that would violate the new
> constraints. Zero rows violated them when production was last inspected,
> but that was a point-in-time check.
>
> If it aborts, the whole file is one transaction, so **the schema is
> untouched** — but `golang-migrate` records version 13 as *dirty*, and a
> plain re-run then fails with `Dirty database version 13`. The recovery,
> tested end to end against the real 9 → 13 path:
>
> ```bash
> # 1. The error names the offending row counts per table. Inspect them:
> psql "$DATABASE_URL" -c "SELECT id, user_id, created_at, expires_at, last_seen_at
>                            FROM sessions
>                           WHERE user_id IS NULL OR created_at IS NULL
>                              OR expires_at IS NULL OR last_seen_at IS NULL;"
> psql "$DATABASE_URL" -c "SELECT id, user_id FROM passkey_credentials WHERE user_id IS NULL;"
>
> # 2. Resolve them by hand (a session row with a NULL user_id is unusable
> #    and deleting it only signs that session out).
>
> # 3. Clear the dirty flag and reset the recorded version, then re-run.
> #    Safe because step 1's transaction rolled back — force alters no tables.
> migrate -path migrations -database "$DATABASE_URL" force 12
> migrate -path migrations -database "$DATABASE_URL" up
> ```
>
> Migrations `000010`–`000012` stay applied through all of this; only `13`
> is retried. **Take a backup first** (`scripts/db/backup.sh`) — these are
> the auth tables.

**before** running `./scripts/deploy.sh` (or before confirming its `[y/N]`
restart prompt, if you've already started it) on any host still at schema
version 9. The blast radius of skipping it is broader than just campaigns:
`internal/clicks/recorder.go`'s `Record` unconditionally selects
`l.campaign_id` and inserts `campaign_id`/`is_bot` on **every** click, not
only clicks on links that belong to a campaign. Redirects themselves would
keep working (the `/u/{key}` lookup that resolves the destination and
issues the 302 selects only the pre-existing `destination_url`/`active`/
`expires_at`/`denied_reason` columns), but click recording is fire-and-forget
and its failures are logged and swallowed rather than surfaced — so on an
un-migrated schema, **every click would silently stop being recorded at
all**, app-wide, until the migration runs.

The loud half of the gap is **not** limited to campaigns either — the
dashboard goes down with it. `internal/links/store.go`'s `linkColumns` is
the shared column list for `ListLinks`, `ListLinksForCampaign` and
`GetLink`, and it unconditionally selects the seven columns migration
`000011` adds (`campaign_id`, the five `utm_*` columns, `placement`); every
`click_count` path additionally references `c.is_bot`, added by `000012`.
So on a schema-v9 host these all return 500 immediately:

- `GET /api/links` (the dashboard list), `GET /api/links/{key}`,
  `POST /api/links`, `PATCH /api/links/{key}` (it re-reads through
  `GetLink`)
- `GET /api/links/{key}/qr.svg` and `qr.png` (both call `GetLink`)
- every `/api/campaigns/...` route, read and write alike

Of the link and campaign APIs, **only the `/u/{key}` redirect survives** —
its resolver selects just `destination_url`/`active`/`expires_at`/
`denied_reason`. **Do not read this as "the app keeps working minus
campaigns": the dashboard is dead.**

Two qualifications, so this isn't over-read in the other direction. Auth and
admin are **unaffected** — `GET /health`, the `/auth/*` ceremonies,
`GET /api/me`, `GET /api/events` (SSE), `/admin/users`, `/admin/audit`, the
`/admin/url-filters` routes and the SPA shell touch no `000011`/`000012`
column, so you can still log in and reach the admin panel. And
`DELETE /api/links/{key}` still returns **200**: its `GetLink` call is
deliberately non-fatal (a miss only weakens the audit entry) and
`DeactivateLink` is a bare `UPDATE links SET active = FALSE`. So
deactivation succeeds on an un-migrated host **while silently losing its
`link.deactivated` audit row** — a quiet integrity gap worth knowing about
before you decide to "just leave it until morning."

**The API tokens deploy (v0.4.0) needs one more:** `000014_create_api_tokens`
(see `docs/database.md`). It only creates a new table and its indexes and
touches no existing table, so it can't abort on existing data, and the
running v0.3.0 binary ignores the table. Run it **before** deploying, while
the old binary is still serving:

```bash
scripts/db/backup.sh
migrate -path migrations -database "$DATABASE_URL" version   # expect 13
migrate -path migrations -database "$DATABASE_URL" up        # 13 → 14
./scripts/deploy.sh
```

If you skip it, the damage is narrow but includes an admin action:

- **`POST /admin/users/{id}/deactivate` returns 500 and does not deactivate
  the user.** Deactivation now revokes the user's API tokens in the same
  transaction, so a missing table rolls back the whole thing. *This is the
  one that matters:* you'd find out while trying to lock someone out.
- The Account page's **API tokens** panel shows a load error, and
  `/account/api-tokens` returns 500.
- A request carrying an `slk_` bearer token gets `500 internal_error` instead
  of `401` (no such tokens can exist yet).

Everything else (sign-in, sessions, links, campaigns, redirects, click
recording) touches nothing in `000014` and keeps working.

Apache needs no change: `mod_proxy` forwards the `Authorization` header to
the service, and the default `combined` log format doesn't record it.

Rolling back (`migrate ... down 1`) drops `api_tokens` and every issued
token with it. Roll back the binary first if you need to; the v0.3.0 binary
runs fine on a v14 schema.

**The visitor-IP hashing deploy needs one more:** `000015_clicks_ip_hash`
(#0121, see `docs/analytics.md`). It drops `clicks.ip_address` and adds
`clicks.ip_hash`. Run it **before** `deploy.sh`:

```bash
scripts/db/backup.sh
migrate -path migrations -database "$DATABASE_URL" version   # expect 14
migrate -path migrations -database "$DATABASE_URL" up        # 14 → 15
./scripts/deploy.sh
```

The old binary inserts into `ip_address`, so until the new binary is running
every click INSERT fails (logged; redirects still work and the click is lost).
Keep the gap between the two steps short. No new variable is needed: the hash
key derives from `SESSION_SECRET`.

On first start the new binary's retention sweep sets `user_agent` (and
`ip_hash`) to NULL on every click older than 90 days. That is intended and
applies to existing hosts' history immediately. Existing rows' IPs are
discarded by the migration and cannot be recovered. Rolling back
(`migrate ... down 1`) restores an empty `ip_address` column only.

Apache's `combined` access log still records visitor IPs; its retention is a
logrotate setting.

### Manual steps (what the script automates)

To deploy a new version by hand after pulling code changes:

```bash
cd /opt/shortlinks
git pull

# 1. Rebuild the SPA and the binary
cd web && npm ci && npm run build
cd ..
go build -o shortlinks ./cmd/shortlinks
sudo install -m 0755 shortlinks /usr/local/bin/shortlinks

# 2. Apply any new migrations
export DATABASE_URL='postgres://shortlinks:<your-password>@localhost:5432/shortlinks?sslmode=disable'
migrate -path migrations -database "$DATABASE_URL" up

# 3. Restart the service
sudo systemctl restart shortlinks
sudo systemctl status shortlinks
curl -fsS https://go.sstools.co/health
```

If a deploy only changes configuration, edit `/etc/shortlinks/config.env` and run
`sudo systemctl restart shortlinks` — no rebuild needed. If the systemd unit file
itself changed, re-copy it and run `sudo systemctl daemon-reload` before
restarting.

---

## Troubleshooting: a deploy ran but the site doesn't show the changes

The SPA is **compiled into the Go binary** (`web/embed.go`, `//go:embed
all:dist`) and served by that binary behind Apache. So "my changes don't appear"
almost always means one link in this chain is stale:

> latest commit → `npm run build` writes `web/dist/` → `go build` embeds it →
> binary installed to the `ExecStart` path → service restarted → Apache proxies
> it → browser.

**Fastest single check — compare the served bundle to the built bundle:**

```bash
# what the LIVE site serves right now:
curl -s https://go.sstools.co/ | grep -oE '/assets/index-[^"]+'
# what the current source builds to (on the host, after `npm run build`):
grep -oE 'index-[A-Za-z0-9_-]+\.(js|css)' web/dist/index.html
```

If those hashes differ, the new build isn't being served. Causes, most common
first:

**1. The SPA wasn't rebuilt before the binary.** `web/dist/` is embedded at
`go build` time, so the binary is only as fresh as `web/dist` was at that
moment. Running `go build` without first running `npm run build` embeds the old
(or placeholder) bundle. Confirm what the binary actually contains:

```bash
grep -ao 'index-[A-Za-z0-9_-]*\.js' /usr/local/bin/shortlinks | sort -u
```

Use `grep -a` (whole-file scan), **not** `strings` — `strings` can falsely
report the bundle missing on some platforms.

**2. The service wasn't restarted onto the new binary.** A new file on disk does
nothing until the process restarts. Use `sudo systemctl restart shortlinks`
(not `start`), then confirm it picked up the new binary:

```bash
systemctl show -p ExecMainStartTimestamp shortlinks   # should read "just now"
```

**3. The binary was built to a different path than systemd runs.**
`go build -o shortlinks` writes to the current directory, but systemd runs
whatever `ExecStart` points at (`/usr/local/bin/shortlinks`). Rebuild one,
restart the other, and nothing changes — always `sudo install` to the
`ExecStart` path.

**4. The build host isn't on the latest commit.** `git -C <repo> rev-parse
--short HEAD` on the box must match what you intend to ship. No `git pull` on the
host ⇒ old code in, old code out.

**5. `go build` compiled a different `web/dist` than you rebuilt.** If the embed
is stale even after a clean rebuild, `go build` is reading a different source
tree. Check for a workspace/vendor redirect or a symlinked dist:

```bash
go env GOWORK            # non-empty => a go.work workspace may select another module copy
ls -ld vendor 2>/dev/null
readlink -f web/dist     # is it where you expect, and a real dir (not a symlink)?
```

`go:embed` reads `web/dist` relative to `web/embed.go` **in the module that
`go build` actually compiles**.

**6. Apache is serving a static copy instead of proxying to the binary.** If the
vhost has a `DocumentRoot`/`Alias` pointing at a static SPA directory instead of
`ProxyPass` to `127.0.0.1:8080`, rebuilding the binary changes nothing — you must
refresh that directory (or fix the vhost to proxy). Check:

```bash
grep -rE 'DocumentRoot|Alias|ProxyPass' /etc/httpd/conf.d/ /etc/apache2/sites-enabled/ 2>/dev/null
```

This project's vhost (`deploy/apache/go.sstools.co.conf`) proxies all traffic to
the Go service, so the binary is the source of truth — but verify the *deployed*
config matches.

**7. Caching (browser / CDN / proxy).** Hashed `assets/*` filenames bust
themselves, but `index.html` can be cached. Test with `curl` (bypasses the
browser) and a hard refresh; if a CDN or caching proxy fronts Apache, purge it or
check its cache headers.

`scripts/deploy.sh` checks #1, #2, #3, and #7 automatically (its build-embed
gate, restart check, and live-bundle gate) and prints a diagnosis for #5 — so
prefer it over the manual steps, which are easy to get subtly wrong.

---

## Verification

This is a documentation deliverable, verified by inspection against the repo's
actual files. Every artifact path cited above was confirmed to exist in the repo
— `scripts/db/create.sql`, `scripts/db/drop.sql`, `.env.example`, and
`deploy/apache/go.sstools.co.conf` — and the configuration variables match
`.env.example` exactly (including the `shortlinks`/`shortlinks` role/database and
the `CHANGE_ME_IN_PRODUCTION` password placeholder). The systemd unit at
`deploy/systemd/shortlinks.service` is intentionally forward-referenced to issue
#0012 and does not yet exist. `go build ./...` was run to confirm the Go build is
unaffected by adding this document.
