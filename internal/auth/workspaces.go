package auth

import (
	"context"
	"fmt"
)

// WorkspaceSuspended is the state in which members may look but not change
// anything and the API key is refused. Removed workspaces are never returned.
const WorkspaceSuspended = "suspended"

// Workspace is an owner of links that several people share (#0201). OwnerID is
// its users row; ID is the lasting id its provisioner chose.
type Workspace struct {
	OwnerID int64
	ID      string
	Name    string
	State   string
}

// Suspended reports whether the workspace is suspended.
func (w *Workspace) Suspended() bool { return w.State == WorkspaceSuspended }

// EnableWorkspaces makes API tokens belong to workspaces only: a person's own
// token is refused, and a workspace's is accepted. Off, it is the reverse, so a
// workspace's key does nothing on an instance that has the setting off.
func (s *Store) EnableWorkspaces() { s.workspaces = true }

// WorkspacesForUser returns the workspaces userID is a member of, by name. It is
// read on every request, so a removed member loses access at once.
func (s *Store) WorkspacesForUser(ctx context.Context, userID int64) ([]Workspace, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT w.owner_id, w.external_id, w.name, w.state
		   FROM users p
		   JOIN workspace_members m ON m.subject = p.subject
		   JOIN workspaces w ON w.owner_id = m.owner_id
		  WHERE p.id = $1 AND p.kind = 'person' AND p.active AND w.state <> 'removed'
		  ORDER BY lower(w.name), w.external_id`, userID)
	if err != nil {
		return nil, fmt.Errorf("auth: listing workspaces: %w", err)
	}
	defer rows.Close()
	var out []Workspace
	for rows.Next() {
		var w Workspace
		if err := rows.Scan(&w.OwnerID, &w.ID, &w.Name, &w.State); err != nil {
			return nil, fmt.Errorf("auth: scanning workspace: %w", err)
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// WorkspaceAccess reports whether an open live-event stream may go on: the
// workspace is active and the caller is still a member of it, or, for an API
// token (tokenID != 0), the token is still live.
func (s *Store) WorkspaceAccess(ctx context.Context, ownerID, userID, tokenID int64) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx,
		`SELECT EXISTS (
		   SELECT 1 FROM workspaces w
		    WHERE w.owner_id = $1 AND w.state = 'active'
		      AND CASE WHEN $3::bigint <> 0
		          THEN EXISTS (SELECT 1 FROM api_tokens t WHERE t.id = $3 AND t.user_id = $1
		                 AND t.revoked_at IS NULL AND (t.expires_at IS NULL OR t.expires_at > now()))
		          ELSE EXISTS (SELECT 1 FROM workspace_members m JOIN users p ON p.subject = m.subject
		                 WHERE m.owner_id = $1 AND p.id = $2 AND p.active)
		          END)`, ownerID, userID, tokenID).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("auth: checking workspace access: %w", err)
	}
	return ok, nil
}
