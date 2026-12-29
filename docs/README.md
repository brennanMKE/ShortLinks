# Short Links — Documentation

Developer and operator documentation for the Short Links URL shortener. Start
with the architecture overview, then dive into the subsystem you need.

## Overview & setup

- [Architecture overview](architecture.md) — components, request lifecycles, tech stack
- [Configuration & environment variables](configuration.md) — every config value the service reads
- [Deployment & operations](../DEPLOYMENT.md) — EC2 / Apache / systemd setup and redeploys
- [Email / AWS SES](email_setup.md) — SES configuration for magic-link delivery

## Data & backend

- [Database schema & migrations](database.md) — tables, `golang-migrate`, the `seed` command
- [Database backups](backups.md) — nightly `pg_dump`, common backup root, offsite pull to a Mac mini, restore drills
- [Links, redirects & caching](links.md) — key generation, the `/u/{key}` redirect path, the Ristretto cache
- [Click analytics & metrics](analytics.md) — click recording and the dashboard stats queries
- [UTM / marketing parameters](utm.md) — the UTM builder, redirect passthrough, and analytics
- [Campaigns](campaigns.md) — campaign data model, membership, batch create, QR codes, CSV export, and what the data can and cannot honestly compare
- [URL filtering & safety](url-filters.md) — destination screening, rules, and denial reasons
- [Workspaces](workspaces.md) — optional: links owned by workspaces with several members, and the provisioning API
- [Audit log](audit.md) — recorded actions, write path, and the admin surface
- [Real-time updates (SSE)](events.md) — the events broker and the SPA's live updates

## Authentication

- [Authentication & sessions](auth.md) — sessions, the guard middleware, the registration gate, admin authorization
- [Passkeys / WebAuthn](passkeys.md) — the registration, login, and recovery ceremonies
- [Using API tokens](using-api-tokens.md) — how-to for scripts and agents: create a token, call the API, examples, errors, rotation
- [API tokens: design](api-tokens.md) — schema, middleware, rate limits, security and audit design
- [OpenAPI spec](../internal/openapi/openapi.yaml) — the hand-written OpenAPI 3.1 description of every `/api` route; also served at `GET /api/openapi.yaml` (no auth)
- [MCP server](mcp.md) — the embedded `/mcp` endpoint for AI agents: tokens, connecting Claude Code, Claude Desktop and the Inspector, example prompts, limits, troubleshooting, the tool list, audit, adding tools

## Frontend

- [Frontend / SPA](frontend.md) — the Svelte 5 app, the design system, and the build/embed pipeline
