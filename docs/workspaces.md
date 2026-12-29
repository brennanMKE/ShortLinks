# Workspaces

Optional (#0201), off by default. With workspaces on, links and campaigns belong
to a **workspace** instead of to a person. One account can be in several, and
everybody in a workspace works on the same links, campaigns and reports. Another
system, the *provisioner*, says which workspaces exist and who is in them, over
the [provisioning API](#provisioning-api). ShortLinks has no page for that.

With workspaces off, nothing changes: the same data, API and pages, and no
provisioning routes. Migration 000029 adds two empty tables and one column.

## Turning it on

1. Sign-in must go through Portiko, embedded (`PORTIKO_ENABLED=true`) or external
   (`PORTIKO_ISSUER`): members are named by their subject (`sub`) there.
2. Generate a token for the provisioner and give the server its SHA-256:

   ```bash
   openssl rand -hex 32                       # the token: give it to the provisioner
   printf %s "$TOKEN" | shasum -a 256         # the digest: goes in the configuration
   ```

3. Set `WORKSPACES_ENABLED=true` and `WORKSPACES_PROVISIONING_TOKEN_SHA256=<digest>`.
   To change the token without a gap, list both digests separated by a comma,
   switch the provisioner over, then remove the old one.

Use it on a **new site**. Links that people already own are not moved into a
workspace and cannot be reached through the site. So the server refuses to start
when there are such links and no workspace yet; once a workspace exists it starts
and logs a warning with the count.

Whether `/provisioning/` can be reached from outside is up to the deployment. The
token is always required, and a wrong one is limited to 20 tries a minute per
address, but if the provisioner runs on the same host or network, block the path
at the public web server as well.

## What changes on the site

- **Which workspace.** The web page keeps the open one in its address
  (`/?w=<id>#/links`), so each tab has its own. The header always shows it, and
  switches between several.
- **Sign-in.** A member can sign in for the first time while registration is
  closed. Anybody else is refused as before.
- **Site admins.** Only `ADMIN_EMAIL` becomes one; the first person to sign in does
  not. An admin sees the admin pages, and the links of a workspace only as its
  member. The audit log can be filtered by workspace id.
- **API keys.** A workspace has one key, set by the provisioner. People cannot make
  keys, and keys that people made earlier are refused.
- **Home page.** Activity mode is not available: it shows link titles to everyone.
- **Suspended.** Members can look and export, and change nothing. The key is
  refused. The links keep working, or stop, as the provisioner says.

## API requests

Every `/api` route and MCP tool works on one workspace.

- **With a workspace's key**, that is the key's own workspace. Nothing has to be
  named. Naming another one is `403 workspace_mismatch`. `GET /api/me` answers with
  an empty `email`.
- **With a signed-in session**, name it in the `X-Workspace` header, or in the
  `workspace` query parameter where a header cannot be sent (`/api/events`,
  downloads, images). Somebody in just one workspace may leave it out.

| Answer | When |
|---|---|
| `400 invalid_workspace` | The name is empty, repeated, or the header and the parameter differ |
| `403 no_workspace` | The person is in no workspace |
| `403 workspace_mismatch` | A key named another workspace |
| `403 workspace_suspended` | A change in a suspended workspace, or any call with its key |
| `404 workspace_not_found` | No such workspace, or the person is not in it: the two look the same |
| `409 workspace_required` | The person is in several and named none |

`GET /api/me` always answers, whatever is named. It adds `workspaces` (every one
the person is in) and `workspace` (the open one), each `{id, name, suspended}`.
A removed member, a replaced key and a suspended workspace take effect on the next
request, and close live event streams.

## Provisioning API

Base path `/provisioning/v1`, JSON, `Authorization: Bearer <token>`. A missing or
wrong token is `401`. Unknown fields are refused.

Every call can be repeated: the same call again answers the same and changes
nothing. An `id` is chosen by the provisioner, 1-64 characters of `A-Z a-z 0-9 _ -`,
and is never used again after removal.

| Call | Body | Answer |
|---|---|---|
| `GET /workspaces` | | `200 {"workspaces": [...]}`, without removed ones |
| `GET /workspaces/{id}` | | `200` workspace |
| `PUT /workspaces/{id}` | `{"name": "..."}` | `201` made, `200` renamed or unchanged |
| `PUT /workspaces/{id}/members` | `{"revision": 1, "subjects": ["..."]}` | `200` workspace |
| `PUT /workspaces/{id}/state` | `{"revision": 2, "state": "suspended", "links": "keep"}` | `200` workspace |
| `PUT /workspaces/{id}/key` | `{"secret": "slk_..."}` | `200` workspace |
| `DELETE /workspaces/{id}/key?prefix=...` | | `204` |
| `DELETE /workspaces/{id}?revision=N` | | `204` |

A workspace:

```json
{
  "id": "team-a", "name": "Team A", "state": "active", "links": "keep", "revision": 2,
  "members": ["usr_1"],
  "key": {"prefix": "slk_AbCdEfGh", "created_at": "...", "last_used_at": null},
  "created_at": "...", "updated_at": "..."
}
```

`key` is `null` when there is none. A secret is never shown.

**Name.** 1-100 characters.

**Members.** `subjects` is the complete list, at most 1,000, and replaces the one
before. `[]` removes everybody. A subject need not have signed in yet.

**State.** `"active"`, or `"suspended"` with `links` either `"keep"` (short links go
on redirecting) or `"stop"` (they answer 404, without a fallback).

**Revision.** Members and state share one number, which the provisioner raises with
every change, so that calls arriving late or out of order do no harm:

| The number is | Answer |
|---|---|
| higher than the current one | Applied |
| the same, with the same call and content | `200`, nothing changes |
| the same, with anything else | `409 revision_conflict` |
| lower | `409 stale_revision` |

Both 409 answers carry the current `revision`.

**Key.** The provisioner makes the secret, so a lost answer loses nothing: `slk_`
followed by 32 random bytes in base64url without padding. Setting one replaces the
one before at once. A secret that was replaced, ended, or used by another workspace
is refused with `409 key_already_used`, so a late repeat cannot bring an old key
back. `prefix` is the first 12 characters; ending a key that is not the current one
changes nothing.

**Removing.** The workspace must be suspended, and `revision` must be its current
one. Access and links end at once, and the links, campaigns, clicks and keys are
deleted in the background straight away. Its short keys are never given out again.
Audit rows stay, without destinations. Repeating the call answers `204` whatever
the revision. Every other call for the id is then `410 removed`.

| Error | Status |
|---|---|
| `invalid_id`, `invalid_request`, `invalid_revision` | 400 |
| `not_found` | 404 |
| `stale_revision`, `revision_conflict`, `not_suspended`, `key_already_used` | 409 |
| `removed` | 410 |
| `internal_error` | 500, safe to repeat |

Errors are `{"error": "<code>", "message": "<text>"}`.

## Going back to an older version

The old binary runs on the new schema, but knows nothing of workspaces:

- **Before going back, deactivate the links of every workspace whose links were
  stopped** with `"links": "stop"`. The old binary follows them again.
- Keep the home page out of activity mode, which would show workspace link titles.
- Keys of active workspaces go on working, and keys of suspended ones stay refused.
- `/provisioning` is absent, and people see no workspace links.
- New members cannot sign in while registration is closed.
- Admins see each workspace as a user named `workspace:<number>`.

The down migration refuses to run while any workspace exists.

## How it is built

A workspace is a row in `users` with `kind = 'workspace'`, no subject and a
placeholder email. Links, campaigns, API keys, clicks and idempotency keys already
belong to a `users` row, so every query and unique index keeps workspaces apart
without a second set of rules. `middleware.AuthUser` has both sides: `OwnerID()` is
whose data a request works on, and `ID` is who did it, for the audit log.

| File | What |
|---|---|
| `internal/workspaces/` | The provisioning API and its store |
| `internal/middleware/workspace.go` | Which workspace a request is for; the provisioning token |
| `internal/auth/workspaces.go` | Membership lookups |
| `internal/events/gate.go` | Ends live streams when access does |
| `web/src/lib/workspace.ts` | The open workspace in the web page |

## Tests

`cmd/shortlinks/workspaces_*_test.go` run the real server with a real external
provider. `TestWorkspaceLeaks` fills two workspaces with the same slugs, external
ids, destinations and Idempotency-Keys, then calls every REST route and MCP tool
the server registers. A read must be the same to the byte before and after the
other workspace is filled, and a change must leave the other's rows as they were. A
control run with the other workspace open must be caught by every read. **A new
route or MCP tool fails this test until it has a case.** `TestOwnerScopedCalls`
fails when code that serves data uses a person's id in place of `OwnerID()`.

They need `TEST_DATABASE_URL`, and fail without it rather than skip, so that a leak
test that did not run cannot look like one that passed. `go test -short` leaves
them out.
