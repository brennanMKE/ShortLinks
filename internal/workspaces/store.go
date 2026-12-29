// Package workspaces manages workspaces (#0201) for another program: the store
// that makes, shares, suspends and removes them, and the provisioning API over
// it. What a workspace's members and key may reach is decided elsewhere, by
// middleware.ScopeToWorkspace.
package workspaces

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/brennanMKE/ShortLinks/internal/audit"
	"github.com/brennanMKE/ShortLinks/internal/auth"
)

// States of a workspace.
const (
	StateActive    = "active"
	StateSuspended = auth.WorkspaceSuspended
	stateRemoved   = "removed"
)

// keyName is the api_tokens name of a workspace's key.
const keyName = "workspace key"

// purgeBatch is how many links one transaction of a removal deletes.
const purgeBatch = 500

var (
	ErrNotFound     = errors.New("workspaces: not found")
	ErrRemoved      = errors.New("workspaces: removed")
	ErrNotSuspended = errors.New("workspaces: not suspended")
	// ErrKeyUsed means the secret was used before, here or elsewhere: a key that
	// was replaced or ended can never come back.
	ErrKeyUsed = errors.New("workspaces: key already used")
)

// RevisionError refuses a call whose revision is not acceptable. Stale is false
// when the revision is the current one but the content differs.
type RevisionError struct {
	Current int64
	Stale   bool
}

func (e *RevisionError) Error() string {
	return fmt.Sprintf("workspaces: revision refused, current is %d", e.Current)
}

// Workspace is what the provisioning API shows.
type Workspace struct {
	OwnerID              int64
	ID, Name, State      string
	LinksLive            bool
	Revision             int64
	Members              []string
	Key                  *Key
	CreatedAt, UpdatedAt time.Time
}

// Key describes the live API key, never its secret.
type Key struct {
	Prefix     string
	CreatedAt  time.Time
	LastUsedAt *time.Time
}

// Store writes workspaces. The hooks, when set, run after a change commits.
type Store struct {
	pool    *pgxpool.Pool
	auditor *audit.Logger
	// OnAccessChanged: who may read the owner's data changed.
	OnAccessChanged func(owner int64)
	// OnLinksChanged: these short links must leave the redirect cache.
	OnLinksChanged func(keys []string)
}

// NewStore constructs a Store.
func NewStore(pool *pgxpool.Pool, auditor *audit.Logger) *Store {
	return &Store{pool: pool, auditor: auditor,
		OnAccessChanged: func(int64) {}, OnLinksChanged: func([]string) {}}
}

// row is the locked workspaces row a change works on.
type row struct {
	owner     int64
	name      string
	state     string
	linksLive bool
	revision  int64
	op        string
	hash      []byte
}

// change runs fn on the locked row of id in one transaction. A removed
// workspace is ErrRemoved.
func (s *Store) change(ctx context.Context, id string, fn func(tx pgx.Tx, w row) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		w, err := lock(ctx, tx, id)
		if err != nil {
			return err
		}
		if w.state == stateRemoved {
			return ErrRemoved
		}
		return fn(tx, w)
	})
}

func lock(ctx context.Context, tx pgx.Tx, id string) (row, error) {
	var w row
	err := tx.QueryRow(ctx,
		`SELECT owner_id, name, state, links_live, revision, revision_op, revision_hash
		   FROM workspaces WHERE external_id = $1 FOR UPDATE`, id,
	).Scan(&w.owner, &w.name, &w.state, &w.linksLive, &w.revision, &w.op, &w.hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return w, ErrNotFound
	}
	return w, err
}

func (s *Store) record(ctx context.Context, tx pgx.Tx, owner int64, action, id string, meta map[string]any) error {
	if meta == nil {
		meta = map[string]any{}
	}
	meta["workspace"] = id
	meta["via"] = "provisioning"
	return s.auditor.WriteTx(ctx, tx, audit.Entry{
		UserID: &owner, Action: action, TargetType: audit.TargetWorkspace, TargetID: &owner, Metadata: meta,
	})
}

// Put makes the workspace or renames it, and reports whether it was made.
func (s *Store) Put(ctx context.Context, id, name string) (created bool, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Two first calls at once: the second waits here, then finds the row.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('shortlinks:workspace:' || $1))`, id); err != nil {
			return err
		}
		w, err := lock(ctx, tx, id)
		switch {
		case errors.Is(err, ErrNotFound):
			created = true
			var owner int64
			if err := tx.QueryRow(ctx,
				`WITH n AS (SELECT nextval(pg_get_serial_sequence('users', 'id')) AS id)
				 INSERT INTO users (id, email, kind) SELECT id, 'workspace:' || id::text, 'workspace' FROM n
				 RETURNING id`).Scan(&owner); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx,
				`INSERT INTO workspaces (owner_id, external_id, name) VALUES ($1, $2, $3)`, owner, id, name); err != nil {
				return err
			}
			return s.record(ctx, tx, owner, audit.ActionWorkspaceCreated, id, map[string]any{"name": name})
		case err != nil:
			return err
		case w.state == stateRemoved:
			return ErrRemoved
		case w.name == name:
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE workspaces SET name = $2, updated_at = now() WHERE owner_id = $1`, w.owner, name); err != nil {
			return err
		}
		return s.record(ctx, tx, w.owner, audit.ActionWorkspaceRenamed, id, map[string]any{"old_name": w.name, "name": name})
	})
	return created && err == nil, err
}

// revise accepts a members or state change: a higher revision applies, the same
// one is accepted again only with the same content, and anything else is a
// RevisionError. It reports whether there is something to apply.
func (w row) revise(ctx context.Context, tx pgx.Tx, revision int64, op, content string) (apply bool, err error) {
	sum := sha256.Sum256([]byte(content))
	switch {
	case revision < w.revision:
		return false, &RevisionError{Current: w.revision, Stale: true}
	case revision == w.revision:
		if op != w.op || !bytes.Equal(sum[:], w.hash) {
			return false, &RevisionError{Current: w.revision}
		}
		return false, nil
	}
	_, err = tx.Exec(ctx,
		`UPDATE workspaces SET revision = $2, revision_op = $3, revision_hash = $4, updated_at = now() WHERE owner_id = $1`,
		w.owner, revision, op, sum[:])
	return true, err
}

// SetMembers replaces the complete member list.
func (s *Store) SetMembers(ctx context.Context, id string, revision int64, subjects []string) error {
	subjects = slices.Clone(subjects)
	slices.Sort(subjects)
	subjects = slices.Compact(subjects)
	var owner int64
	err := s.change(ctx, id, func(tx pgx.Tx, w row) error {
		owner = w.owner
		apply, err := w.revise(ctx, tx, revision, "members", strings.Join(subjects, "\x00"))
		if err != nil || !apply {
			return err
		}
		removed, err := tx.Exec(ctx,
			`DELETE FROM workspace_members WHERE owner_id = $1 AND NOT (subject = ANY($2))`, w.owner, subjects)
		if err != nil {
			return err
		}
		added, err := tx.Exec(ctx,
			`INSERT INTO workspace_members (owner_id, subject) SELECT $1, unnest($2::text[]) ON CONFLICT DO NOTHING`,
			w.owner, subjects)
		if err != nil {
			return err
		}
		return s.record(ctx, tx, w.owner, audit.ActionWorkspaceMembersChanged, id, map[string]any{
			"members": len(subjects), "added": added.RowsAffected(), "removed": removed.RowsAffected(), "revision": revision})
	})
	if err == nil {
		s.OnAccessChanged(owner)
	}
	return err
}

// SetState suspends or resumes the workspace. linksLive says whether its short
// links keep redirecting; an active workspace's always do.
func (s *Store) SetState(ctx context.Context, id string, revision int64, state string, linksLive bool) error {
	linksLive = linksLive || state == StateActive
	var owner int64
	var keys []string
	err := s.change(ctx, id, func(tx pgx.Tx, w row) error {
		owner = w.owner
		apply, err := w.revise(ctx, tx, revision, "state", fmt.Sprintf("%s\x00%t", state, linksLive))
		if err != nil || !apply {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE workspaces SET state = $2, links_live = $3 WHERE owner_id = $1`, w.owner, state, linksLive); err != nil {
			return err
		}
		// users.active is what a release without workspaces checks: after a
		// rollback the key of a suspended workspace stays refused.
		if _, err := tx.Exec(ctx, `UPDATE users SET active = $2 WHERE id = $1`, w.owner, state == StateActive); err != nil {
			return err
		}
		if linksLive != w.linksLive {
			if keys, err = linkKeys(ctx, tx, w.owner); err != nil {
				return err
			}
		}
		action := audit.ActionWorkspaceResumed
		if state == StateSuspended {
			action = audit.ActionWorkspaceSuspended
		}
		return s.record(ctx, tx, w.owner, action, id, map[string]any{"links_live": linksLive, "revision": revision})
	})
	if err == nil {
		s.OnLinksChanged(keys)
		s.OnAccessChanged(owner)
	}
	return err
}

func linkKeys(ctx context.Context, tx pgx.Tx, owner int64) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT key FROM links WHERE user_id = $1`, owner)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// SetKey makes secret the workspace's only API key. The caller generated it, so
// repeating the call after a lost answer changes nothing.
func (s *Store) SetKey(ctx context.Context, id, secret string) error {
	hash := auth.HashAPIToken(secret)
	var owner int64
	err := s.change(ctx, id, func(tx pgx.Tx, w row) error {
		owner = w.owner
		var user int64
		var live bool
		err := tx.QueryRow(ctx, `SELECT user_id, revoked_at IS NULL FROM api_tokens WHERE token_hash = $1`, hash).Scan(&user, &live)
		switch {
		case err == nil && user == w.owner && live:
			return nil
		case err == nil:
			return ErrKeyUsed
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}
		if err := endKeys(ctx, tx, w.owner); err != nil {
			return err
		}
		prefix := auth.APITokenDisplay(secret)
		if _, err := tx.Exec(ctx,
			`INSERT INTO api_tokens (user_id, name, token_prefix, token_hash) VALUES ($1, $2, $3, $4)`,
			w.owner, keyName, prefix, hash); err != nil {
			var pg *pgconn.PgError
			if errors.As(err, &pg) && pg.Code == "23505" {
				return ErrKeyUsed // set on another workspace at the same moment
			}
			return err
		}
		return s.record(ctx, tx, w.owner, audit.ActionWorkspaceKeySet, id, map[string]any{"prefix": prefix})
	})
	if err == nil {
		s.OnAccessChanged(owner)
	}
	return err
}

func endKeys(ctx context.Context, tx pgx.Tx, owner int64) error {
	_, err := tx.Exec(ctx, `UPDATE api_tokens SET revoked_at = now() WHERE user_id = $1 AND revoked_at IS NULL`, owner)
	return err
}

// EndKey ends the live key if its prefix is the given one, and otherwise does
// nothing: a late call cannot end a newer key.
func (s *Store) EndKey(ctx context.Context, id, prefix string) error {
	var owner int64
	err := s.change(ctx, id, func(tx pgx.Tx, w row) error {
		owner = w.owner
		tag, err := tx.Exec(ctx,
			`UPDATE api_tokens SET revoked_at = now() WHERE user_id = $1 AND token_prefix = $2 AND revoked_at IS NULL`, w.owner, prefix)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return s.record(ctx, tx, w.owner, audit.ActionWorkspaceKeyEnded, id, map[string]any{"prefix": prefix})
	})
	if err == nil {
		s.OnAccessChanged(owner)
	}
	return err
}

// Remove ends all access and stops the links at once. The data is deleted by
// PurgeRemoved. Removing a removed workspace succeeds, whatever the revision.
func (s *Store) Remove(ctx context.Context, id string, revision int64) error {
	var owner int64
	var keys []string
	err := s.change(ctx, id, func(tx pgx.Tx, w row) error {
		owner = w.owner
		if revision != w.revision {
			return &RevisionError{Current: w.revision, Stale: true}
		}
		if w.state != StateSuspended {
			return ErrNotSuspended
		}
		var err error
		if keys, err = linkKeys(ctx, tx, w.owner); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`UPDATE workspaces SET state = 'removed', links_live = FALSE, updated_at = now() WHERE owner_id = $1`, w.owner); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM workspace_members WHERE owner_id = $1`, w.owner); err != nil {
			return err
		}
		if err := endKeys(ctx, tx, w.owner); err != nil {
			return err
		}
		return s.record(ctx, tx, w.owner, audit.ActionWorkspaceRemoved, id, map[string]any{"name": w.name, "links": len(keys)})
	})
	if errors.Is(err, ErrRemoved) {
		return nil
	}
	if err == nil {
		s.OnLinksChanged(keys)
		s.OnAccessChanged(owner)
	}
	return err
}

// PurgeRemoved deletes the links, clicks, campaigns and stored responses of
// removed workspaces, and returns how many links it deleted. Short keys are kept
// as purged, so none is issued again, and audit rows stay without their
// destinations, as for any purged link (#0183). It can be stopped and run again
// at any point.
func (s *Store) PurgeRemoved(ctx context.Context) (int64, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT owner_id FROM workspaces w WHERE state = 'removed' AND (
		     EXISTS (SELECT 1 FROM links WHERE user_id = w.owner_id)
		  OR EXISTS (SELECT 1 FROM campaigns WHERE user_id = w.owner_id)
		  OR EXISTS (SELECT 1 FROM idempotency_keys WHERE user_id = w.owner_id))`)
	if err != nil {
		return 0, fmt.Errorf("workspaces: finding removed workspaces: %w", err)
	}
	owners, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return 0, err
	}
	var total int64
	for _, owner := range owners {
		for {
			n, err := s.purgeLinks(ctx, owner)
			total += n
			if err != nil {
				return total, fmt.Errorf("workspaces: deleting links: %w", err)
			}
			if n == 0 {
				break
			}
		}
		for _, q := range []string{
			`DELETE FROM campaigns WHERE user_id = $1`,
			`DELETE FROM idempotency_keys WHERE user_id = $1`,
			redact + ` WHERE user_id = $1 AND metadata ?| ` + redacted,
		} {
			if _, err := s.pool.Exec(ctx, q, owner); err != nil {
				return total, fmt.Errorf("workspaces: deleting data: %w", err)
			}
		}
	}
	return total, nil
}

const (
	redacted = `array['destination_url', 'fallback_url', 'default_fallback_url']`
	redact   = `UPDATE audit_log SET metadata = (metadata - 'destination_url' - 'fallback_url' - 'default_fallback_url')
		|| '{"destination_redacted":true}'::jsonb`
)

// purgeLinks deletes one batch. The row lock keeps a click that is being
// recorded from adding a row under a link that is going away.
func (s *Store) purgeLinks(ctx context.Context, owner int64) (int64, error) {
	var n int64
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id FROM links WHERE user_id = $1 ORDER BY id LIMIT $2 FOR UPDATE`, owner, purgeBatch)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil || len(ids) == 0 {
			return err
		}
		for _, q := range []string{
			`INSERT INTO purged_keys (key) SELECT key FROM links WHERE id = ANY($1) ON CONFLICT (key) DO NOTHING`,
			`DELETE FROM clicks WHERE link_id = ANY($1)`,
			redact + ` WHERE target_type = 'link' AND target_id = ANY($1) AND metadata ?| ` + redacted,
			`DELETE FROM links WHERE id = ANY($1)`,
		} {
			if _, err := tx.Exec(ctx, q, ids); err != nil {
				return err
			}
		}
		n = int64(len(ids))
		return nil
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

const selectWorkspace = `SELECT w.owner_id, w.external_id, w.name, w.state, w.links_live, w.revision, w.created_at, w.updated_at,
	       COALESCE((SELECT array_agg(m.subject ORDER BY m.subject) FROM workspace_members m WHERE m.owner_id = w.owner_id), '{}'),
	       t.token_prefix, t.created_at, t.last_used_at
	  FROM workspaces w
	  LEFT JOIN api_tokens t ON t.user_id = w.owner_id AND t.revoked_at IS NULL AND t.name = '` + keyName + `'`

func scan(r pgx.CollectableRow) (Workspace, error) {
	var (
		w       Workspace
		prefix  *string
		created *time.Time
		used    *time.Time
	)
	err := r.Scan(&w.OwnerID, &w.ID, &w.Name, &w.State, &w.LinksLive, &w.Revision, &w.CreatedAt, &w.UpdatedAt,
		&w.Members, &prefix, &created, &used)
	if prefix != nil && created != nil {
		w.Key = &Key{Prefix: *prefix, CreatedAt: *created, LastUsedAt: used}
	}
	return w, err
}

// Get returns one workspace; a removed one is ErrRemoved.
func (s *Store) Get(ctx context.Context, id string) (Workspace, error) {
	rows, err := s.pool.Query(ctx, selectWorkspace+` WHERE w.external_id = $1`, id)
	if err != nil {
		return Workspace{}, err
	}
	w, err := pgx.CollectExactlyOneRow(rows, scan)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Workspace{}, ErrNotFound
	case err != nil:
		return Workspace{}, err
	case w.State == stateRemoved:
		return Workspace{}, ErrRemoved
	}
	return w, nil
}

// List returns every workspace that has not been removed.
func (s *Store) List(ctx context.Context) ([]Workspace, error) {
	rows, err := s.pool.Query(ctx, selectWorkspace+` WHERE w.state <> 'removed' ORDER BY w.external_id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scan)
}

// CheckStart decides whether workspaces can be on over this database. Links that
// people own cannot be reached with workspaces on. Before the first workspace
// exists that means the setting was turned on over a site in use, which is
// refused rather than hiding its links; later (after running an older release
// for a while) it is only reported.
func (s *Store) CheckStart(ctx context.Context) (personal int64, err error) {
	var any bool
	err = s.pool.QueryRow(ctx,
		`SELECT (SELECT count(*) FROM links l JOIN users u ON u.id = l.user_id WHERE u.kind = 'person')
		      + (SELECT count(*) FROM campaigns c JOIN users u ON u.id = c.user_id WHERE u.kind = 'person'),
		        EXISTS (SELECT 1 FROM workspaces)`).Scan(&personal, &any)
	if err != nil {
		return 0, fmt.Errorf("workspaces: checking existing links: %w", err)
	}
	if personal > 0 && !any {
		return personal, fmt.Errorf("WORKSPACES_ENABLED=true: %d links and campaigns belong to people, and would become unreachable; use a site that has none", personal)
	}
	return personal, nil
}
