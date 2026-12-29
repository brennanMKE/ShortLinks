# Database

ShortLinks uses PostgreSQL. The schema is managed exclusively by
[golang-migrate](https://github.com/golang-migrate/migrate); every table, index,
and constraint lives in a numbered migration file. No DDL is embedded in Go code.

---

## Migration workflow

### File convention

Migration files live in `migrations/` and follow the pattern:

```
NNNN_description.up.sql    # forward (apply)
NNNN_description.down.sql  # reverse (undo)
```

`NNNN` is a zero-padded six-digit sequence number. golang-migrate applies files
in ascending numeric order and tracks the current version in a
`schema_migrations` table it manages automatically.

### Applying migrations

```bash
export DATABASE_URL='postgres://shortlinks:<password>@localhost:5432/shortlinks?sslmode=disable'
migrate -path migrations -database "$DATABASE_URL" up
```

Run this on every deploy that introduced new migration files. To check the
currently applied version without changing anything:

```bash
migrate -path migrations -database "$DATABASE_URL" version
```

### Checking whether a deploy needs a migration

A migration is only required when a new `migrations/NNNN_*.{up,down}.sql` pair
was added. Pure Go or front-end changes never need one:

```bash
git diff --name-only <last-deployed-sha>..HEAD -- migrations/
# any output => run migrate up before restarting the service
```

See `DEPLOYMENT.md` section 5 ("Migrations") and the "Is a migration needed this
deploy?" note in the Updating section for the full deploy checklist.

### Rolling back

```bash
migrate -path migrations -database "$DATABASE_URL" down 1   # undo one version
```

### Adding a migration

1. Choose the next sequence number (`N = highest existing NNNN + 1`).
2. Create `migrations/0000NN_short_description.up.sql` with forward DDL.
3. Create `migrations/0000NN_short_description.down.sql` that exactly reverses it.
4. Apply with `migrate ... up` in development, commit both files together.

### Never edit a migration that has already been applied

golang-migrate tracks version **numbers**, not file **content**. Once a
migration has run anywhere — production, a test database, a teammate's laptop —
editing that file changes nothing on those databases while silently changing
what a fresh replay produces. The two diverge permanently, and
`schema_migrations` reports a version that the tables do not actually reflect.

This is not hypothetical: commit `791e7d3` added `NOT NULL` constraints by
editing the already-applied `000004` and `000005`, and both production and
`shortlinks_test` kept the permissive tables for months
([#0110](../issues/0110.md), [#0111](../issues/0111.md)). Repairing it took a
new migration, `000013`.

Corrections to an applied migration belong in a **new** migration. What "down"
means for such a repair needs thought, too: a corrective migration is a no-op on
any database created after the mistake was fixed in the file, so an
unconditional reversal would *manufacture* the drift on those databases rather
than undo anything. See the comments in
`migrations/000013_enforce_session_passkey_not_null.down.sql`.

---

## Tables

### `users` — `000001_create_users.up.sql`

Account records. Email is used for identity and recovery only — users never log
in with a password. The first user to complete registration on a fresh install is
promoted to admin by the service layer; subsequent users with the `ADMIN_EMAIL`
address are auto-promoted on creation.

| Column | Type | Notes |
|---|---|---|
| `id` | `BIGSERIAL` | Primary key |
| `email` | `TEXT` | Unique, not null. UNIQUE constraint doubles as the lookup index. |
| `is_admin` | `BOOLEAN` | Default `false`. Governs admin-only routes. |
| `active` | `BOOLEAN` | Default `true`. Inactive users cannot authenticate. |
| `created_at` | `TIMESTAMPTZ` | Set to `now()` on insert. |
| `last_login_at` | `TIMESTAMPTZ` | Nullable; updated after each successful login. |

**Relationships:** Referenced by `links`, `clicks` (via `links`), `sessions`,
`passkey_credentials`, `webauthn_challenges`, `audit_log`, and `url_filter_rules`.

---

### `links` — `000002_create_links.up.sql`, extended by `000011_links_campaign_and_utm.up.sql`

Short codes that map a key to a destination URL, each owned by one user.
`active` and `denied_reason` together encode the effective link state as
described in the PRD.

| Column | Type | Notes |
|---|---|---|
| `id` | `BIGSERIAL` | Primary key |
| `user_id` | `BIGINT` | FK → `users(id)`, not null |
| `key` | `VARCHAR(32)` | Unique short code used in redirect URLs (`/u/{key}`). Widened from `VARCHAR(12)` by `000022_widen_links_key` (#0179); existing keys are unchanged, and the down migration fails if a key longer than 12 characters exists. UNIQUE constraint is the redirect-lookup index. |
| `destination_url` | `TEXT` | Full destination URL, not null. Always the composed URL (UTM params baked in, if any) — see `docs/utm.md` |
| `title` | `TEXT` | Optional display title |
| `created_at` | `TIMESTAMPTZ` | Default `now()` |
| `expires_at` | `TIMESTAMPTZ` | Nullable; links past this timestamp are treated as inactive |
| `active` | `BOOLEAN` | Default `true` |
| `denied_reason` | `SMALLINT` | Default `0` (not denied). Non-zero codes correspond to URL filter rule reason codes. |
| `campaign_id` | `BIGINT` | FK → `campaigns(id)`, `ON DELETE SET NULL`, nullable (#0099). A link belongs to at most one campaign. |
| `utm_source` / `utm_medium` / `utm_campaign` / `utm_term` / `utm_content` | `TEXT` | Nullable (#0099). Discrete copies of what the UTM builder baked into `destination_url` — see `docs/utm.md` |
| `placement` | `TEXT` | Nullable (#0099). Free-text operational label (e.g. a physical poster location), deliberately separate from `utm_content` — see `docs/campaigns.md` |
| `fallback_url` | `TEXT` | Nullable (#0180). Redirect target for an expired/deactivated link; see `docs/links.md` |
| `external_id` | `TEXT` | Nullable (#0182, `000025_links_external_id`). Client-supplied id, 1 to 128 printable ASCII characters (`links_external_id_format` CHECK), unique per user. Added without a default, so no rows are rewritten. |

Existing rows from before migration `000011` keep `NULL` in all seven
campaign/UTM/placement columns; they are not backfilled by parsing
`destination_url`.

**Indexes:**

| Index | Purpose |
|---|---|
| `idx_links_user_id` | List all links owned by a user |
| `idx_links_user_destination` | Per-user dedup lookup — partial, `WHERE denied_reason = 0` |
| `idx_links_denied_reason` | Admin query for all denied links — partial, `WHERE denied_reason > 0` |
| `idx_links_campaign_id` | Campaign-scoped link lookups — partial, `WHERE campaign_id IS NOT NULL` (#0099) |
| `idx_links_user_external_id` | Unique `(user_id, external_id)`, partial `WHERE external_id IS NOT NULL` (#0182). Backs the per-user uniqueness and the lookup by external id. Built with a plain `CREATE UNIQUE INDEX` in the same file as the column, because a `CONCURRENTLY` build cannot run in golang-migrate's multi-statement transaction; it holds a write lock only for one scan of `links`. |

---

### `clicks` — `000003_create_clicks.up.sql`, extended by `000012_clicks_campaign_and_bot.up.sql` and `000015_clicks_ip_hash.up.sql`

One row per redirect, capturing request metadata and any inbound UTM parameters
for analytics. `link_id` is nullable; the FK does not cascade-delete so click
history is preserved if a link is deleted.

| Column | Type | Notes |
|---|---|---|
| `id` | `BIGSERIAL` | Primary key |
| `link_id` | `BIGINT` | FK → `links(id)`, nullable |
| `clicked_at` | `TIMESTAMPTZ` | Default `now()` |
| `ip_hash` | `BYTEA` | Nullable. 32-byte keyed daily HMAC-SHA256 of the visitor IP (#0121); the raw IP is never stored. Rows from before `000015` are NULL, and the down migration only restores an empty `ip_address INET` (lossy by design). Set to NULL after 90 days |
| `user_agent` | `TEXT` | Nullable. Set to NULL after 90 days (#0121) |
| `referer` | `TEXT` | Nullable |
| `utm_source` | `TEXT` | Nullable. Inbound short-URL value if present, else the link's own stored value (#0100), else `NULL` — see `docs/analytics.md`'s "UTM fallback precedence" |
| `utm_medium` | `TEXT` | Same precedence as `utm_source` |
| `utm_campaign` | `TEXT` | Same precedence as `utm_source` |
| `utm_term` | `TEXT` | Same precedence as `utm_source` |
| `utm_content` | `TEXT` | Same precedence as `utm_source` |
| `campaign_id` | `BIGINT` | FK → `campaigns(id)`, `ON DELETE SET NULL`, nullable (#0100). **Denormalized** — resolved from the link's `campaign_id` at record time, not joined at query time, so reassigning or unassigning the link never changes a historical click's `campaign_id`. |
| `is_bot` | `BOOLEAN` | Default `FALSE` (#0100 adds the column, #0101 populates it). Classified at record time from `user_agent`; flagged, never dropped. Rows recorded before #0101 shipped keep `FALSE` regardless of whether they were automated. |

Existing rows from before migration `000012` keep `campaign_id = NULL` and
`is_bot = FALSE`; neither is backfilled retroactively.

**Indexes:**

| Index | Purpose |
|---|---|
| `idx_clicks_link_id` | Aggregate click counts per link |
| `idx_clicks_clicked_at` | Time-range analytics queries |
| `idx_clicks_campaign_id` | Aggregate click counts per campaign — partial, `WHERE campaign_id IS NOT NULL` (#0100) |
| `idx_clicks_campaign_time` | Campaign-scoped time-range queries — partial, `WHERE campaign_id IS NOT NULL` (#0100). Backs the campaign timeseries query. Its partial predicate covers `campaign_id IS NOT NULL` only, **not** `is_bot = FALSE`; bot exclusion is applied in the query's WHERE clause instead. That is **deliberate** — extending the predicate would make this index unusable for any query not also filtering `is_bot = FALSE` (e.g. the excluded-bot count). The reasoning, with `EXPLAIN (ANALYZE, BUFFERS)` measurements, is in the package note above `UTMStatsForLink` in `internal/clicks/stats.go` — read it before touching this index. A residual `Filter: (NOT is_bot)` node is that decision working, not a defect. |

---

### `campaigns` — `000010_create_campaigns.up.sql`

A user-owned grouping of links that promote the same thing across channels.
See `docs/campaigns.md` for the full data model rationale (the
membership-is-an-FK decision, batch create, QR codes, CSV export, and what
the resulting data can and cannot honestly compare).

| Column | Type | Notes |
|---|---|---|
| `id` | `BIGSERIAL` | Primary key |
| `user_id` | `BIGINT` | FK → `users(id)`, not null. Campaigns are scoped per user, matching `links`. |
| `name` | `TEXT` | Not null |
| `slug` | `TEXT` | Not null. URL-safe, derived from `name`, immutable after creation |
| `description` | `TEXT` | Nullable |
| `starts_at` | `TIMESTAMPTZ` | Nullable; drives the default analytics window when set |
| `ends_at` | `TIMESTAMPTZ` | Nullable |
| `archived` | `BOOLEAN` | Default `false`. Reversible — unlike delete. |
| `default_utm_source` / `default_utm_medium` / `default_utm_campaign` / `default_utm_term` / `default_utm_content` | `TEXT` | Nullable. Prefill values for the create/batch UTM builder; `default_utm_campaign` defaults to the slug at creation and is never re-derived once cleared. |
| `default_fallback_url` | `TEXT` | Nullable (#0180). Fallback for the campaign's links that have none of their own. |
| `created_at` / `updated_at` | `TIMESTAMPTZ` | Default `now()` |

**Constraints:** `UNIQUE (user_id, slug)` — slugs are unique per user, not
globally. `CHECK (ends_at IS NULL OR starts_at IS NULL OR ends_at >= starts_at)`
— rejects an inverted date range at the schema level, not only in the
handler.

**Indexes:**

| Index | Purpose |
|---|---|
| `idx_campaigns_user_id` | List/scope campaigns by owner |

---

### `pending_registrations` — `000004_create_auth_credentials.up.sql`

Short-lived rows tracking an email address mid-registration. Created before
the WebAuthn challenge because `webauthn_challenges` references this table's
`token` column. Expired rows are swept by a background process.

| Column | Type | Notes |
|---|---|---|
| `id` | `BIGSERIAL` | Primary key |
| `email` | `TEXT` | Not null |
| `token` | `TEXT` | Unique registration token embedded in the verification email link |
| `expires_at` | `TIMESTAMPTZ` | Nullable |

**Indexes:**

| Index | Purpose |
|---|---|
| `idx_pending_registrations_expires_at` | Background sweep of expired rows |

---

### `passkey_credentials` — `000004_create_auth_credentials.up.sql` + `000009_passkey_backup_flags.up.sql` + `000013_enforce_session_passkey_not_null.up.sql` + `000017_passkey_user_handle.up.sql`

One row per registered WebAuthn (passkey) credential. Migration 4 creates the
table; migration 9 adds the `backup_eligible` and `backup_state` flag columns
required to correctly round-trip the WebAuthn Backup Eligible (BE) flag for
synced credentials such as iCloud Keychain passkeys. Migration 13 enforces
`user_id NOT NULL` on databases created before `791e7d3` edited migration 4 in
place; on a clean replay it is a no-op (#0111).

| Column | Type | Notes |
|---|---|---|
| `id` | `BIGSERIAL` | Primary key |
| `user_id` | `BIGINT` | FK → `users(id)`, not null |
| `credential_id` | `BYTEA` | Unique WebAuthn credential identifier. UNIQUE constraint is the assertion-lookup index. |
| `public_key` | `BYTEA` | COSE public key, not null |
| `aaguid` | `UUID` | Authenticator AAGUID, nullable |
| `sign_count` | `BIGINT` | Default `0`. Incremented on each assertion to detect cloned authenticators. |
| `device_name` | `TEXT` | Optional user-visible label |
| `created_at` | `TIMESTAMPTZ` | Nullable |
| `last_used_at` | `TIMESTAMPTZ` | Nullable; updated after each successful assertion |
| `backup_eligible` | `BOOLEAN` | Default `false` (added migration 9). Must match the value presented at registration on every subsequent assertion. |
| `backup_state` | `BOOLEAN` | Default `false` (added migration 9). Current backup state of the credential. |
| `user_handle` | `BYTEA` | Nullable (added migration 17, #0127). The WebAuthn user handle the authenticator holds for this credential. Written at registration/recovery, or captured at the next successful login for older rows. Write-once: never changed once set. |

Migration 9 also backfills `backup_eligible = TRUE` for all existing rows,
because every credential enrolled in this deployment at that point was an Apple
iCloud Keychain synced passkey.

---

### `webauthn_challenges` — `000004_create_auth_credentials.up.sql` + `000017_passkey_user_handle.up.sql`

Ephemeral challenges issued during registration and authentication ceremonies.
Rows are deleted after use or expiry; the table is not intended to accumulate
long-term data.

| Column | Type | Notes |
|---|---|---|
| `id` | `BIGSERIAL` | Primary key |
| `challenge` | `BYTEA` | Unique random challenge bytes |
| `user_id` | `BIGINT` | FK → `users(id)`, nullable (set for authentication, null for new registrations) |
| `pending_registration_token` | `TEXT` | FK → `pending_registrations(token)`, nullable |
| `purpose` | `TEXT` | Nullable; describes the ceremony type |
| `expires_at` | `TIMESTAMPTZ` | Nullable |
| `user_handle` | `BYTEA` | Nullable (added migration 17, #0127). Registration/recovery only: the user handle issued at the verify step, replayed at finish and stored on the credential. |

**Indexes:**

| Index | Purpose |
|---|---|
| `idx_webauthn_challenges_expires_at` | Background sweep of expired rows |

---

### `sessions` — `000005_create_sessions.up.sql` + `000013_enforce_session_passkey_not_null.up.sql`

Active authenticated sessions. The `token` value is issued as an
`HttpOnly; Secure; SameSite=Strict` cookie and looked up on every authenticated
request.

| Column | Type | Notes |
|---|---|---|
| `id` | `BIGSERIAL` | Primary key |
| `user_id` | `BIGINT` | FK → `users(id)`, not null |
| `token` | `TEXT` | Unique session token. UNIQUE constraint is the per-request lookup index. |
| `created_at` | `TIMESTAMPTZ` | Not null, default `now()` |
| `expires_at` | `TIMESTAMPTZ` | Not null; sessions past this timestamp are rejected |
| `last_seen_at` | `TIMESTAMPTZ` | Not null; updated on activity |

Migration 13 enforces the four `NOT NULL`s and the `created_at` default on
databases created before `791e7d3` edited migration 5 in place; on a clean
replay it is a no-op (#0111). It aborts without changing anything if any
existing row would violate them — there is no honest value to backfill a
session's `user_id` or `expires_at` with.

---

### `api_tokens` — `000014_create_api_tokens.up.sql`

Named, long-lived bearer tokens a user mints in the web UI for scripts and
agents ([api-tokens.md](api-tokens.md)). The plaintext token is **never
stored**: only its SHA-256 digest.

| Column | Type | Notes |
|---|---|---|
| `id` | `BIGSERIAL` | Primary key |
| `user_id` | `BIGINT` | FK → `users(id)`, not null; the token acts as this user |
| `name` | `TEXT` | Not null; unique per user among live tokens |
| `token_prefix` | `TEXT` | Not null; first 12 chars (`slk_` + 8) for display only |
| `token_hash` | `BYTEA` | Not null, UNIQUE; `sha256(token)` — the per-request lookup index |
| `read_only` | `BOOLEAN` | Not null, default `FALSE`; read-only tokens may only `GET`/`HEAD` |
| `created_at` | `TIMESTAMPTZ` | Not null, default `now()` |
| `expires_at` | `TIMESTAMPTZ` | Nullable; `NULL` = never expires. Fixed at creation (no sliding window) |
| `last_used_at` | `TIMESTAMPTZ` | Nullable; written at most once a minute per token |
| `last_used_ip` | `INET` | Nullable |
| `revoked_at` | `TIMESTAMPTZ` | Nullable; soft delete, so audit rows that reference the token keep their meaning |

Indexes: `idx_api_tokens_user_name_live` — `UNIQUE (user_id, name) WHERE
revoked_at IS NULL`; `idx_api_tokens_user_id`.

`auth.Store.DeactivateUser` sets `revoked_at` on all of a user's live tokens
in the same transaction that deletes their sessions.

Rolling back (`000014_create_api_tokens.down.sql`) **drops the table**, so
every issued token stops working permanently and can't be recovered (only
digests were stored). Clients would need new tokens after re-applying it.

---

### `idempotency_keys` — `000018_create_idempotency_keys.up.sql`

Stored responses for the `Idempotency-Key` request header on the three create
endpoints (#0147, [using-api-tokens.md](using-api-tokens.md)).

| Column | Type | Notes |
|---|---|---|
| `user_id` | `BIGINT` | FK → `users(id)` `ON DELETE CASCADE`; part of the primary key (keys are per user) |
| `key` | `TEXT` | The client's key, 1-255 printable ASCII; part of the primary key |
| `method`, `path` | `TEXT` | Not null; a repeat with a different method/path is `422 idempotency_key_reused` |
| `request_sha256` | `BYTEA` | Not null; `sha256(method NUL path NUL body)` |
| `claim_id` | `TEXT` | Not null; random token of the request that owns the pending row. Completing or releasing requires it, so a stale owner cannot clobber a reclaim |
| `status` | `INTEGER` | `NULL` = still in flight (pending); otherwise the stored HTTP status (2xx/4xx only) |
| `response_body` | `BYTEA` | Nullable until completed |
| `response_content_type`, `response_location` | `TEXT` | Nullable; replayed when set |
| `created_at` | `TIMESTAMPTZ` | Not null, default `now()`; reset when a stale pending row is reclaimed |

Index: `idx_idempotency_keys_created_at` for the prune. A pending row older than
120 s is treated as a crashed request and may be reclaimed by a repeat with the
same hash; rows older than 24 h are deleted when the same key is next claimed, and
by the hourly retention job (`clicks.Sweeper`). Rolling back drops the table: stored responses
are forgotten, so a retry is processed again rather than replayed.

---

### `settings` — `000006_create_settings.up.sql`

Runtime configuration values that can be changed without a service restart.
Rows are seeded by migrations 6 and 16.

| Column | Type | Notes |
|---|---|---|
| `key` | `TEXT` | Primary key |
| `value` | `TEXT` | Not null |
| `updated_at` | `TIMESTAMPTZ` | Nullable |

**Seeded row (from migration 6):**

| `key` | Default `value` | Meaning |
|---|---|---|
| `registrations_enabled` | `'false'` | Gate controlling whether new user registration is open. Defaults closed; admin toggles it via **Admin → Settings**. |
| `home_redirect_url` | `''` | The signed-out home page's primary URL (`000016_seed_home_redirect_url`, #0125). Empty means unset: visitors get the sign-in screen. There is no default; each operator sets their own (e.g. `https://www.example.com/`) via **Admin → Settings → Primary URL**. The down migration deletes the row. |
| `home_mode` | `'default'` | What the signed-out home page shows: `default`, `about` or `activity` (`000021_seed_home_page_settings`, #0174). The down migration deletes the three `home_*` rows it added. |
| `home_title` | `''` | Public page title, at most 80 characters. Empty falls back to the instance host. |
| `home_about` | `''` | Public about text, plain text, at most 2,000 characters. |

The migration inserts this row with `ON CONFLICT DO NOTHING` so re-running
migrations on an existing database does not overwrite an admin's setting.

---

### `site_assets` — `000023_create_site_assets.up.sql`

Admin-uploaded images for the public home page (#0176). The only row is `name = 'hero'`; the rules for what is accepted are in [configuration.md](configuration.md#home-page-hero-image-0176).

| Column | Type | Notes |
|---|---|---|
| `name` | TEXT PK | `hero` |
| `content_type` | TEXT | `image/jpeg` or `image/png`, set from the re-encoded bytes |
| `bytes` | BYTEA | the re-encoded image, at most 2 MB |
| `width`, `height` | INTEGER | pixels |
| `sha256` | TEXT | lowercase hex of `bytes`; the ETag and the `?v=` cache buster |
| `alt` | TEXT | alt text, at most 200 characters |
| `updated_at` | TIMESTAMPTZ | |

---

### `audit_log` — `000007_create_audit_log.up.sql`

Append-only record of every significant action in the system. Rows are never
updated or deleted.

| Column | Type | Notes |
|---|---|---|
| `id` | `BIGSERIAL` | Primary key |
| `actor_id` | `BIGINT` | FK → `users(id)`, nullable. The user who performed the action. |
| `user_id` | `BIGINT` | FK → `users(id)`, nullable. The user the action was performed *on* (may equal `actor_id`). |
| `action` | `TEXT` | Event type string, not null (e.g. `account.deactivated`, `link.created`) |
| `target_type` | `TEXT` | Nullable; entity type the action targeted (e.g. `link`, `credential`) |
| `target_id` | `BIGINT` | Nullable; entity ID |
| `metadata` | `JSONB` | Nullable; arbitrary structured data for the event |
| `ip_address` | `INET` | Nullable; IP of the request that triggered the action |
| `created_at` | `TIMESTAMPTZ` | Default `now()` |

**Indexes:**

| Index | Purpose |
|---|---|
| `idx_audit_log_user_id_created_at` | Per-user audit history, newest-first |
| `idx_audit_log_created_at` | Full audit log, newest-first |
| `idx_audit_log_action` | Filter by event type |

---

### `workspaces`, `workspace_members` — `000029_create_workspaces.up.sql`

Empty unless [workspaces](workspaces.md) are on (#0201). The migration also adds
`users.kind` (`'person'`, or `'workspace'` for the row that owns a workspace's
links; a CHECK keeps such a row without a subject or admin rights).

| Column | Type | Notes |
|---|---|---|
| `workspaces.owner_id` | `BIGINT` | Primary key, FK → `users(id)`: the `kind='workspace'` row |
| `workspaces.external_id` | `TEXT` | The provisioner's id, unique, never used again |
| `workspaces.state` | `TEXT` | `active`, `suspended` or `removed` |
| `workspaces.links_live` | `BOOLEAN` | False while its short links are stopped |
| `workspaces.revision`, `revision_op`, `revision_hash` | | The last change of members or state, to recognise a repeated or late call |
| `workspace_members.owner_id`, `subject` | `BIGINT`, `TEXT` | Primary key. The subject may not have signed in yet |

The down migration refuses while a workspace exists.

---

### `url_filter_rules` — `000008_create_url_filter_rules.up.sql`

Admin-managed regex patterns evaluated in the Go service (not in PostgreSQL)
against each link's `destination_url` at creation time. Each rule maps a
Go-compatible regex to a denial `reason_code` (see PRD URL Filtering). Active
rules are cached in memory with a 60-second TTL and invalidated immediately on
any admin mutation.

| Column | Type | Notes |
|---|---|---|
| `id` | `BIGSERIAL` | Primary key |
| `pattern` | `TEXT` | Go-compatible regex, not null |
| `reason_code` | `SMALLINT` | Denial reason code written to `links.denied_reason`, not null |
| `description` | `TEXT` | Optional human-readable description |
| `active` | `BOOLEAN` | Default `true`. Inactive rules are ignored by the cache loader. |
| `created_by` | `BIGINT` | FK → `users(id)`, nullable |
| `created_at` | `TIMESTAMPTZ` | Default `now()` |

**Indexes:**

| Index | Purpose |
|---|---|
| `idx_url_filter_rules_active` | Load all active rules (cache refresh) |

---

## Seed command

```bash
shortlinks seed
```

The `seed` subcommand bootstraps a fresh install. It reads `ADMIN_EMAIL` from
the environment (same config loaded for `serve`) and performs two idempotent
operations:

1. **Admin user** — inserts a `users` row for `ADMIN_EMAIL` with
   `is_admin = TRUE` and `active = TRUE` using `ON CONFLICT (email) DO NOTHING`.
   Regardless of whether the row was just inserted or already existed, it then
   runs `UPDATE users SET is_admin = TRUE, active = TRUE WHERE email = $1` to
   converge any pre-existing row to the intended admin state.

2. **Test link** — checks whether the admin already owns a non-denied link to
   `https://www.wikipedia.org` (matching the `idx_links_user_destination` partial
   index predicate `denied_reason = 0`). If one exists it is reused; otherwise a
   unique key is generated (with a DB existence check) and a new `links` row is
   inserted. The printed short URL is `BASE_URL/u/{key}` (#0196).

Both steps are safe to re-run at any time; running `seed` against an already-seeded
database produces no duplicate rows and does not overwrite admin state.

The seed command does **not** enroll a passkey. To obtain the first passkey for
the admin account after seeding, use the **Recover account** flow on the login
page — not the Register flow (see `DEPLOYMENT.md` section 10, "First admin
login").

---

## Entity relationship summary

```
users ──< links ──< clicks
  │  │      │          │
  │  │      └──────────┼──< campaigns.id  (links.campaign_id, ON DELETE SET NULL, #0099)
  │  │                 └──< campaigns.id  (clicks.campaign_id, ON DELETE SET NULL — DENORMALIZED, #0100)
  │  └──< campaigns (campaigns.user_id — campaigns are owned per user, #0098)
  │
  ├──< sessions
  ├──< api_tokens (user_id; soft-revoked, never deleted)
  ├──  workspaces (owner_id; users.kind = 'workspace') ──< workspace_members
  ├──< idempotency_keys (user_id, ON DELETE CASCADE; 24 h, #0147)
  ├──< passkey_credentials
  ├──< pending_registrations ──< webauthn_challenges
  ├──< webauthn_challenges (via user_id)
  ├──< audit_log (actor_id)
  ├──< audit_log (user_id)
  └──< url_filter_rules (created_by)

settings   (no FK; key-value store)
site_assets (no FK; one row per named image)
```
