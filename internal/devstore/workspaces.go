package devstore

import (
	"context"

	"github.com/brennanMKE/ShortLinks/internal/auth"
)

// Workspaces is the dev-mode stand-in for workspace membership (#0201): the
// signed-in dev user is in two, the first holding the seeded links and the
// second empty, and in a third that is suspended.
type Workspaces struct{}

// WorkspacesForUser implements middleware.WorkspaceLister.
func (Workspaces) WorkspacesForUser(context.Context, int64) ([]auth.Workspace, error) {
	return []auth.Workspace{
		{OwnerID: seedAdminID, ID: "team-a", Name: "Team A", State: "active"},
		{OwnerID: 1002, ID: "team-b", Name: "Team B", State: "active"},
		{OwnerID: 1003, ID: "team-c", Name: "Team C", State: auth.WorkspaceSuspended},
	}, nil
}
