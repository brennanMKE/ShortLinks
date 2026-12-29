-- Workspaces (#0201). A workspace owns links, campaigns and API keys the way a
-- user does, so it IS a users row, of kind 'workspace': every owner-scoped
-- query and per-owner unique index then separates workspaces unchanged. The row
-- can never sign in: its placeholder email has no '@', and it has no subject.
-- Only additions: existing rows keep their values and stay kind 'person'.
SET lock_timeout = '5s';

ALTER TABLE users
    ADD COLUMN kind TEXT NOT NULL DEFAULT 'person',
    ADD CONSTRAINT users_kind_valid CHECK (
        (kind = 'person' AND email NOT LIKE 'workspace:%')
        OR (kind = 'workspace' AND email = 'workspace:' || id::text
            AND subject IS NULL AND NOT is_admin));

CREATE TABLE workspaces (
    owner_id      BIGINT PRIMARY KEY REFERENCES users(id),
    external_id   TEXT NOT NULL UNIQUE
        CONSTRAINT workspaces_external_id_format CHECK (external_id ~ '^[A-Za-z0-9_-]{1,64}$'),
    name          TEXT NOT NULL,
    state         TEXT NOT NULL DEFAULT 'active' CHECK (state IN ('active', 'suspended', 'removed')),
    -- FALSE stops every short link of the workspace from redirecting.
    links_live    BOOLEAN NOT NULL DEFAULT TRUE,
    -- The revision of the last members or state change, and what it was, so a
    -- late or repeated call can be told apart from a new one.
    revision      BIGINT NOT NULL DEFAULT 0,
    revision_op   TEXT NOT NULL DEFAULT '',
    revision_hash BYTEA NOT NULL DEFAULT '',
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Members by their lasting id at the identity provider: a member may not have
-- signed in here yet, so there may be no users row to reference.
CREATE TABLE workspace_members (
    owner_id   BIGINT NOT NULL REFERENCES workspaces(owner_id) ON DELETE CASCADE,
    subject    TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (owner_id, subject)
);
CREATE INDEX idx_workspace_members_subject ON workspace_members (subject);

RESET lock_timeout;
