# ShortLinks

A self-hosted URL shortener built with Go and PostgreSQL, deployed on AWS EC2 behind Apache 2. Features branded short URLs under `go.sstools.co`, passkey-only authentication (WebAuthn / iCloud Keychain), UTM parameter passthrough, click analytics, URL safety filtering, and an audit log. The management interface is a Svelte 5 SPA embedded in the Go binary.

This file is the local guide for managing issues in this project. The companion Mac app (Issues.app) watches the `issues/` folder and renders the current state. Markdown files and `project.json` are the source of truth.

## Folder layout

```
issues/
├── project.json       # canonical project name + repo URL
├── Issues.md          # this file
├── 0001.md
├── 0001/              # optional sibling folder for screenshots, logs, etc.
└── …
```

## Status values

| File value | Display name | Meaning |
|---|---|---|
| `open` | Open | Filed but not yet started |
| `in-progress` | In Progress | Actively being worked on |
| `resolved` | Resolved | Work done; awaiting confirmation |
| `closed` | Closed | Confirmed complete |
| `wontfix` | Won't Fix | Acknowledged, not addressing |

## Critical rule: never close without explicit confirmation

Never mark an issue `resolved`, `closed`, or `wontfix` based on inference. Only on explicit user instruction.

## Module conventions

| Module | Covers |
|--------|--------|
| `infra` | EC2, Apache, systemd, deployment |
| `config` | `.env`, config loader |
| `db` | PostgreSQL schema, migrations |
| `cache` | Ristretto redirect and filter-rule cache |
| `auth` | WebAuthn, sessions, passkeys |
| `links` | Link domain logic, key generation, deduplication |
| `clicks` | Click recording |
| `filters` | URL filter rules, denial reason codes |
| `audit` | Audit log write path |
| `events` | SSE broker |
| `handlers` | HTTP handlers, routing |
| `middleware` | Logging, rate limiting, session guard |
| `web` | Svelte SPA, Vite, all views |
| `portiko (upstream)` | Changes needed in `Kolonnade/Portiko`; the work happens in that repo |

## Build / verify command

```bash
# Go service
go build ./...
go test ./...

# Svelte SPA
cd web && npm run build

# Full production build
cd web && npm run build && cd .. && go build ./cmd/shortlinks
```

## Git tracking

`issues/` is tracked in this repo. Each lifecycle event produces a commit per the skill's conventions.

## Phases

Work the open issues in this order. Finish a phase before starting the next unless an issue says otherwise. Every issue, finished ones included, carries a `**Phase**` row in its metadata table (e.g. `| **Phase** | 3 — SPA routing |`) matching this table. `list-recent-issues` only groups by phase when at least 40% of all issues have the row, so never leave it off. File new issues with a `**Phase**` row for the phase they fit, or add a phase.

| Phase | Issues | Rationale |
|---|---|---|
| **0 — Shipped** | Every issue settled before phases were introduced (#0001–#0118) | Already done. Keeps the whole tracker phased so the listing groups by phase. |
| **1 — Green test baseline** | [#0116](0116.md), [#0110](0110.md) | `go test ./...` must pass on a clean checkout, and the test DB must match a clean migration replay, before any later issue can be verified. |
| **2 — Backend correctness** | [#0109](0109.md), [#0119](0119.md), [#0121](0121.md) | Editing a link skips the URL filter (a security gap), every click chart hides today, and clicks store raw visitor IPs. All are server-side and independent of the SPA work. #0121 is worked first, out of order: it blocks the Dust Almanac poster launch. |
| **3 — SPA routing** | [#0120](0120.md), [#0122](0122.md), [#0125](0125.md) | Replaces store-based navigation in every view with hash routes and `<a>` Links. Goes before the table and E2E work so neither is built around navigation that is about to be replaced. #0122 (clicks by placement on CampaignDetail) was moved here by Brennan on 2026-11-09 for the Dust Almanac posters; it builds on #0120's routed CampaignDetail. #0125 (signed-out home page redirects to a primary URL when enrollment is closed) changes #0120's signed-out guard. |
| **4 — Links table layout** | [#0113](0113.md), [#0114](0114.md), [#0115](0115.md) | Same tables, same zero-horizontal-scroll invariant ([#0103](0103.md)). Goes after #0120, whose row navigation becomes anchors. |
| **5 — E2E harness** | [#0080](0080.md) | Blocks every E2E coverage issue. Hash URLs from #0120 let page objects deep-link. |
| **6 — E2E auth and account** | [#0081](0081.md), [#0086](0086.md) | Every later E2E test depends on a working signed-in session, so sign-in and passkey flows are proven first. |
| **7 — E2E links core** | [#0082](0082.md), [#0083](0083.md), [#0084](0084.md) | Create, list, edit, delete, and the `/u/{key}` redirect. Analytics, SSE, filters, and audit all need links to exist. |
| **8 — E2E analytics and live updates** | [#0085](0085.md), [#0091](0091.md) | Both need links with clicks, and both check that the screen reflects changed data. |
| **9 — E2E admin users and settings** | [#0087](0087.md), [#0088](0088.md) | Registration gate and user management share the admin role and account screens. |
| **10 — E2E filters, audit, and umbrella** | [#0090](0090.md), [#0089](0089.md), then [#0079](0079.md) | Work in the listed order, not by number: filter rules tie back to #0109; the audit log checks entries produced by earlier phases; umbrella #0079 closes when its sub-issues do. |
| **11 — Campaign analytics** | [#0124](0124.md), [#0123](0123.md) | Follow-ons carved out of #0122. Work #0124 first: the range picker defines the window the placement CSV should honor. |
| **12 — Portiko groundwork** | [#0127](0127.md), [#0128](0128.md), [#0129](0129.md), [#0137](0137.md) | Umbrella [#0126](0126.md): each instance becomes its own Portiko identity provider. Ship #0127 to production first and on its own, because user handles are only collected as people sign in. #0128, #0129 and #0137 are changes in `Kolonnade/Portiko` that the embedding needs. |
| **13 — Embedded provider** | [#0130](0130.md), [#0131](0131.md) | Run Portiko inside the binary under `/id`, behind a switch that is off by default, then import accounts and passkeys into it. |
| **14 — Sign in through Portiko** | [#0132](0132.md), [#0133](0133.md), [#0134](0134.md) | Server `rp` wiring first, then the SPA, then dev mode. |
| **15 — Portiko cutover and cleanup** | [#0135](0135.md), [#0136](0136.md), then [#0126](0126.md) | Switch the three instances over, then delete the old passkey code and tables. The umbrella closes last. The E2E issues that cover today's sign-in screens (#0081, #0086, #0087, #0088) need re-scoping once this lands. |
| **16 — Agent API and MCP** | Umbrella [#0138](0138.md); [#0139](0139.md), [#0140](0140.md), [#0141](0141.md), [#0142](0142.md), [#0143](0143.md), [#0144](0144.md), [#0145](0145.md), [#0146](0146.md), [#0147](0147.md), [#0148](0148.md), [#0149](0149.md), [#0150](0150.md), [#0151](0151.md) | **Worked now, ahead of phases 1–15 (Brennan, 2026-11-18).** Reports in Go (`internal/reports`), the REST gaps agents need, then the MCP server at `/mcp`. Order: #0139 → #0140 → #0141–#0143 → #0144–#0147 → #0149 → #0150 → #0148 → #0151. The UI phases below read their data from these reports. |
| **17 — UI redesign foundations** | Umbrella [#0152](0152.md) ([docs/ui-redesign.md](../docs/ui-redesign.md)); [#0153](0153.md), [#0154](0154.md), [#0155](0155.md), [#0156](0156.md), [#0157](0157.md), [#0158](0158.md), [#0159](0159.md), [#0160](0160.md), [#0161](0161.md) | Shared shell, routes, table components and the fixes for Brennan's two screenshots. Supersedes phase 4's approach (#0113–#0115). #0157 needs #0140. |
| **18 — Overview and campaign analytics UI** | [#0162](0162.md), [#0163](0163.md), [#0164](0164.md), [#0165](0165.md), [#0166](0166.md) | The 30-day Overview home page, UTM filters, campaign tabs and matrix (absorbs #0124), undo, campaign list activity. |
| **19 — UI depth and polish** | [#0167](0167.md), [#0168](0168.md), [#0169](0169.md), [#0170](0170.md), [#0171](0171.md), [#0172](0172.md), [#0173](0173.md), [#0187](0187.md), [#0188](0188.md), [#0189](0189.md), [#0190](0190.md), [#0191](0191.md) | Search and bulk actions, batch grid, link siblings, account, admin filters, sign-in (after #0133), phone layouts. |
| **20 — Public home page** | [#0174](0174.md), [#0175](0175.md), [#0176](0176.md), [#0177](0177.md) | Content for signed-out visitors, chosen in Admin → Settings: an about blurb, a hero image stored in Postgres, and an optional site-wide 7-day activity summary with the top 3 links. Requested by Brennan on 2026-11-18. Where it sits in the order is still to be decided; the proposal is after phase 16 and before phase 17. |
| **21 — Invitation links (CoupleDozen)** | [#0178](0178.md), [#0179](0179.md), [#0181](0181.md), [#0182](0182.md), [#0180](0180.md), [#0183](0183.md) | Asks from CommunityPlatform for CoupleDozen invitation links on go.coupledozen.com, filed 2026-11-18. The links carry secret tokens. Work #0178 (rate-limit `/u/{key}`) first, because it is a security gap on every instance. Then #0179 (docs and longer keys), #0181 (`short_url`), #0182 (`external_id`), #0180 (fallback URL) and #0183 (purge). The order relative to phase 16 is Brennan's call. |
| **22 — Web performance and stale tabs** | [#0184](0184.md), [#0185](0185.md), [#0186](0186.md), [#0192](0192.md), [#0200](0200.md) | Ports opencircuitsf.com v0.17.0 fixes (Website #0715–#0718), requested 2026-11-18: gzip and cache headers, a build check that reloads stale tabs, and route-level code splitting. Do them in that order. The compression middleware must not touch SSE or MCP streams (#0149). |
| **23 — External Portiko provider** | [#0194](0194.md), [#0195](0195.md), [#0196](0196.md) | An instance signs in through a standalone Portiko provider on another host (first user: go.beerbeerbeer.me via accounts.beerbeerbeer.me) instead of the embedded `/id` one. Embedded stays the default. Worked now (Brennan, 2026-11-29). #0195 and #0196 were found while deploying go.beerbeerbeer.me. |
| **24 — Workspaces** | [#0201](0201.md) | Optional workspaces with several members, managed by another system. Off by default, so existing instances are not affected. |
| **Ops — Owner** | [#0045](0045.md) | SES sandbox and domain verification is done in the AWS console, not in code. It blocks nothing above. |

## Resolution workflow (review-gated subagents)

Issues are worked **one at a time, in phase order (see [Phases](#phases)), ascending by number within a phase**, each on its own branch `issue/NNNN` cut from `main`, and nothing reaches `main` until an independent review approves. Three roles:

- **Implementer subagent — model `claude-sonnet-4-6`.** Implements and verifies on the issue branch, committing checkpoints prefixed `#NNNN`. Flips the issue to `in-progress`. Never touches `main`, never edits resolution sections.
- **Reviewer subagent — model `claude-opus-4-8`.** Reviews `git diff main...issue/NNNN` against the issue's acceptance criteria. Returns **Approve** or **Request changes** with a specific list. Never edits code, commits, or changes status.
- **Orchestrator (main session).** Cuts the branch, dispatches both subagents, routes review findings back to the same implementer, records work-log rows, and — only after approval — marks the issue `resolved` and squash-merges to `main` (`git merge --squash`), keeping the branch.

A project override may change the model assignments, but the default is **Sonnet implements, Opus reviews**. Status flow is `open` → `in-progress` → `resolved`; only the user sets `closed`.

**Build-artifact note:** `web/dist/*` is gitignored except the placeholder `web/dist/index.html`; hashed `dist/assets/*` are never committed (production build regenerates them via `cd web && npm run build && go build`). Implementers must NOT commit a real `dist/index.html` build — leave the placeholder.

## Work log & cost tracking

Every implementer and reviewer dispatch appends one row to the issue's `## Work log` section (last section of the file), with exact token counts and cost. Prices live in `issues/model-pricing.json` (refreshed at most once/day from the Anthropic pricing docs). Token counts come from the subagent's transcript, deduped by `requestId`. Cost = (input×input + output×output + cache_read×cache_read + cache_write×cache_write_5m) / 1e6, rounded to the cent. Bailed attempts still get a row — they cost real tokens.

```
## Work log

| Date | Model | Input | Output | Cache read | Cache write | Cost |
|---|---|---|---|---|---|---|
| 2026-06-17 | claude-sonnet-4-6 | 3,992 | 8,349 | 1,316,061 | 52,407 | $0.73 |

**Total: $0.73**
```
