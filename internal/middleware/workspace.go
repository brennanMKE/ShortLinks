package middleware

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"time"

	"golang.org/x/time/rate"

	"github.com/brennanMKE/ShortLinks/internal/audit"
	"github.com/brennanMKE/ShortLinks/internal/auth"
)

// How a browser request names the open workspace (#0201). The query parameter is
// for what cannot send a header: downloads, images and the event stream.
const (
	WorkspaceHeader = "X-Workspace"
	WorkspaceParam  = "workspace"
)

// mePath answers without an open workspace: it is how the page learns which
// workspaces there are, or that there are none.
const mePath = "/api/me"

// WorkspaceLister loads a person's workspaces. *auth.Store satisfies it.
type WorkspaceLister interface {
	WorkspacesForUser(ctx context.Context, userID int64) ([]auth.Workspace, error)
}

type workspacesKey struct{}

// WorkspacesFromContext returns the signed-in person's workspaces, and whether
// workspaces are on for this request at all.
func WorkspacesFromContext(ctx context.Context) ([]auth.Workspace, bool) {
	ws, ok := ctx.Value(workspacesKey{}).([]auth.Workspace)
	return ws, ok
}

// ScopeToWorkspace puts the open workspace on the authenticated user, so
// OwnerID names it. It runs inside the session or token guard, only on instances
// with workspaces on, and is the one place that decides which workspace a
// request reaches:
//
//   - an API key reaches its own workspace, and naming another is refused;
//   - a person reaches the workspace the request names if they are a member. A
//     request that names none gets the person's only workspace; with several it
//     is refused, never guessed.
//
// A suspended workspace refuses its key, and everything but reads from members.
func ScopeToWorkspace(lister WorkspaceLister) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			u, ok := UserFromContext(r.Context())
			if !ok {
				writeUnauthenticated(w)
				return
			}
			want, r, ok := takeWorkspaceName(r)
			if !ok {
				writeJSONError(w, http.StatusBadRequest, "invalid_workspace")
				return
			}

			scoped := *u
			ctx := r.Context()
			if u.ViaAPIToken() {
				switch {
				case u.Workspace == nil:
					writeJSONError(w, http.StatusForbidden, "no_workspace")
					return
				case want != "" && want != u.Workspace.ID:
					writeJSONError(w, http.StatusForbidden, "workspace_mismatch")
					return
				case u.Workspace.Suspended():
					writeJSONError(w, http.StatusForbidden, "workspace_suspended")
					return
				}
			} else {
				list, err := lister.WorkspacesForUser(ctx, u.ID)
				if err != nil {
					writeJSONError(w, http.StatusInternalServerError, "internal_error")
					return
				}
				if list == nil {
					list = []auth.Workspace{}
				}
				ctx = context.WithValue(ctx, workspacesKey{}, list)
				for i := range list {
					if list[i].ID == want || (want == "" && len(list) == 1) {
						scoped.Workspace = &list[i]
					}
				}
				if r.URL.Path != mePath {
					switch {
					case len(list) == 0:
						writeJSONError(w, http.StatusForbidden, "no_workspace")
						return
					case scoped.Workspace == nil && want == "":
						writeJSONError(w, http.StatusConflict, "workspace_required")
						return
					case scoped.Workspace == nil:
						writeJSONError(w, http.StatusNotFound, "workspace_not_found")
						return
					case scoped.Workspace.Suspended() && !isSafeMethod(r.Method):
						writeJSONError(w, http.StatusForbidden, "workspace_suspended")
						return
					}
				}
			}
			ctx = audit.WithActor(withUser(ctx, &scoped), u.ID)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// takeWorkspaceName reads the workspace a request names and returns a request
// without the query parameter, so handlers that check their parameters never see
// it. It is false when the name is given twice with different values.
func takeWorkspaceName(r *http.Request) (string, *http.Request, bool) {
	names := append([]string(nil), r.Header.Values(WorkspaceHeader)...)
	if q := r.URL.Query(); q.Has(WorkspaceParam) {
		names = append(names, q[WorkspaceParam]...)
		q.Del(WorkspaceParam)
		r2 := r.WithContext(r.Context())
		u := *r.URL
		u.RawQuery = q.Encode()
		r2.URL = &u
		r = r2
	}
	for _, n := range names {
		if n == "" || n != names[0] {
			return "", r, false
		}
	}
	if len(names) == 0 {
		return "", r, true
	}
	return names[0], r, true
}

// RequireProvisioningToken guards the workspace provisioning API. It accepts one
// credential only, a bearer token whose SHA-256 is one of hashes; sessions,
// cookies and API tokens mean nothing here. Failed attempts are limited per IP.
func RequireProvisioningToken(hashes [][32]byte) func(http.Handler) http.Handler {
	failures := NewRateLimiter(rate.Every(time.Minute/20), 20)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			lim := failures.limiterFor(clientIP(r))
			if lim.Tokens() < 1 {
				writeRateLimited(w, failures)
				return
			}
			got := sha256.Sum256([]byte(bearerToken(r)))
			match := 0
			for _, h := range hashes {
				match |= subtle.ConstantTimeCompare(got[:], h[:])
			}
			if match != 1 {
				lim.Allow()
				writeUnauthenticated(w)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
