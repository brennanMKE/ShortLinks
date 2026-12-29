package workspaces

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/brennanMKE/ShortLinks/internal/auth"
)

// Prefix is where the provisioning API is mounted.
const Prefix = "/provisioning/v1/"

const (
	maxBody       = 1 << 20
	maxName       = 100
	maxMembers    = 1000
	maxSubject    = 255
	purgeTimeout  = 10 * time.Minute
	keySecretSize = 32
)

var idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// API serves the provisioning API. It does no authentication: mount it behind
// middleware.RequireProvisioningToken.
type API struct {
	store *Store
	// purge deletes a removed workspace's data in the background.
	purge func()
}

// NewAPI constructs an API whose background work ends with ctx.
func NewAPI(ctx context.Context, store *Store) *API {
	return &API{store: store, purge: func() {
		go func() {
			c, cancel := context.WithTimeout(ctx, purgeTimeout)
			defer cancel()
			// Not lost on failure: the hourly sweep runs it again.
			if _, err := store.PurgeRemoved(c); err != nil {
				slog.Error("workspaces: deleting a removed workspace's data; will retry", "err", err)
			}
		}()
	}}
}

// Routes returns the API's routes by mux pattern.
func (a *API) Routes() map[string]http.Handler {
	h := func(f func(w http.ResponseWriter, r *http.Request, id string) error) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := r.PathValue("id")
			if !idPattern.MatchString(id) {
				fail(w, http.StatusBadRequest, "invalid_id", "the id must be 1-64 characters of A-Z a-z 0-9 _ -", nil)
				return
			}
			if err := f(w, r, id); err != nil {
				writeErr(w, r, err)
			}
		})
	}
	return map[string]http.Handler{
		"GET " + Prefix + "workspaces":              http.HandlerFunc(a.list),
		"GET " + Prefix + "workspaces/{id}":         h(a.get),
		"PUT " + Prefix + "workspaces/{id}":         h(a.put),
		"DELETE " + Prefix + "workspaces/{id}":      h(a.remove),
		"PUT " + Prefix + "workspaces/{id}/members": h(a.members),
		"PUT " + Prefix + "workspaces/{id}/state":   h(a.state),
		"PUT " + Prefix + "workspaces/{id}/key":     h(a.key),
		"DELETE " + Prefix + "workspaces/{id}/key":  h(a.endKey),
	}
}

type view struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	State     string    `json:"state"`
	Links     string    `json:"links"`
	Revision  int64     `json:"revision"`
	Members   []string  `json:"members"`
	Key       *keyView  `json:"key"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type keyView struct {
	Prefix     string     `json:"prefix"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
}

func toView(w Workspace) view {
	v := view{ID: w.ID, Name: w.Name, State: w.State, Links: "keep", Revision: w.Revision,
		Members: w.Members, CreatedAt: w.CreatedAt, UpdatedAt: w.UpdatedAt}
	if !w.LinksLive {
		v.Links = "stop"
	}
	if w.Key != nil {
		v.Key = &keyView{Prefix: w.Key.Prefix, CreatedAt: w.Key.CreatedAt, LastUsedAt: w.Key.LastUsedAt}
	}
	return v
}

func (a *API) list(w http.ResponseWriter, r *http.Request) {
	ws, err := a.store.List(r.Context())
	if err != nil {
		writeErr(w, r, err)
		return
	}
	out := make([]view, 0, len(ws))
	for _, x := range ws {
		out = append(out, toView(x))
	}
	writeJSON(w, http.StatusOK, map[string]any{"workspaces": out})
}

func (a *API) get(w http.ResponseWriter, r *http.Request, id string) error {
	return a.show(w, r, id, http.StatusOK)
}

// show answers a change with the workspace as it is now.
func (a *API) show(w http.ResponseWriter, r *http.Request, id string, status int) error {
	ws, err := a.store.Get(r.Context(), id)
	if err != nil {
		return err
	}
	writeJSON(w, status, toView(ws))
	return nil
}

func (a *API) put(w http.ResponseWriter, r *http.Request, id string) error {
	var in struct {
		Name string `json:"name"`
	}
	if err := decode(w, r, &in); err != nil {
		return err
	}
	name := strings.TrimSpace(in.Name)
	if name == "" || utf8.RuneCountInString(name) > maxName || strings.ContainsFunc(name, func(c rune) bool {
		return unicode.IsControl(c) || (unicode.Is(unicode.Cf, c) && c != '\u200d')
	}) {
		return invalid("name must be 1-100 characters with no control characters")
	}
	created, err := a.store.Put(r.Context(), id, name)
	if err != nil {
		return err
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	return a.show(w, r, id, status)
}

func (a *API) members(w http.ResponseWriter, r *http.Request, id string) error {
	var in struct {
		Revision int64     `json:"revision"`
		Subjects *[]string `json:"subjects"`
	}
	if err := decode(w, r, &in); err != nil {
		return err
	}
	if in.Revision < 1 {
		return errRevision
	}
	// A missing list must not read as an empty one, which removes everybody.
	if in.Subjects == nil {
		return invalid("subjects is required: the complete list of members, [] for none")
	}
	if len(*in.Subjects) > maxMembers {
		return invalid("subjects can hold at most 1000 members")
	}
	for _, s := range *in.Subjects {
		if s == "" || len(s) > maxSubject || strings.ContainsFunc(s, func(c rune) bool { return c <= ' ' || c > '~' }) {
			return invalid("every subject must be 1-255 printable ASCII characters without spaces")
		}
	}
	if err := a.store.SetMembers(r.Context(), id, in.Revision, *in.Subjects); err != nil {
		return err
	}
	return a.show(w, r, id, http.StatusOK)
}

func (a *API) state(w http.ResponseWriter, r *http.Request, id string) error {
	var in struct {
		Revision int64  `json:"revision"`
		State    string `json:"state"`
		Links    string `json:"links"`
	}
	if err := decode(w, r, &in); err != nil {
		return err
	}
	if in.Revision < 1 {
		return errRevision
	}
	switch {
	case in.State == StateActive && (in.Links == "" || in.Links == "keep"):
	case in.State == StateSuspended && (in.Links == "keep" || in.Links == "stop"):
	default:
		return invalid(`state must be "active", or "suspended" with links "keep" or "stop"`)
	}
	if err := a.store.SetState(r.Context(), id, in.Revision, in.State, in.Links != "stop"); err != nil {
		return err
	}
	return a.show(w, r, id, http.StatusOK)
}

func (a *API) key(w http.ResponseWriter, r *http.Request, id string) error {
	var in struct {
		Secret string `json:"secret"`
	}
	if err := decode(w, r, &in); err != nil {
		return err
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(strings.TrimPrefix(in.Secret, auth.APITokenPrefix))
	if !auth.IsAPIToken(in.Secret) || err != nil || len(raw) != keySecretSize {
		return invalid("secret must be slk_ followed by 32 random bytes in base64url without padding")
	}
	if err := a.store.SetKey(r.Context(), id, in.Secret); err != nil {
		return err
	}
	return a.show(w, r, id, http.StatusOK)
}

func (a *API) endKey(w http.ResponseWriter, r *http.Request, id string) error {
	prefix := r.URL.Query().Get("prefix")
	if prefix == "" {
		return invalid("prefix is required: the prefix of the key to end")
	}
	if err := a.store.EndKey(r.Context(), id, prefix); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *API) remove(w http.ResponseWriter, r *http.Request, id string) error {
	revision, err := strconv.ParseInt(r.URL.Query().Get("revision"), 10, 64)
	if err != nil || revision < 0 {
		return errRevision
	}
	if err := a.store.Remove(r.Context(), id, revision); err != nil {
		return err
	}
	a.purge()
	w.WriteHeader(http.StatusNoContent)
	return nil
}

type badRequest struct{ code, msg string }

func (e badRequest) Error() string { return e.msg }

func invalid(msg string) error { return badRequest{"invalid_request", msg} }

var errRevision = badRequest{"invalid_revision", "revision must be a whole number, 1 or higher for a change"}

// decode reads one JSON object and refuses unknown fields, so a misspelled one
// is an error and not a silent default.
func decode(w http.ResponseWriter, r *http.Request, v any) error {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return invalid("invalid JSON body: " + err.Error())
	}
	if d.More() {
		return invalid("invalid JSON body: more than one value")
	}
	return nil
}

func writeErr(w http.ResponseWriter, r *http.Request, err error) {
	var bad badRequest
	var rev *RevisionError
	switch {
	case errors.As(err, &bad):
		fail(w, http.StatusBadRequest, bad.code, bad.msg, nil)
	case errors.As(err, &rev):
		code, msg := "revision_conflict", "this revision was already used for a different change"
		if rev.Stale {
			code, msg = "stale_revision", "this is not the current revision"
		}
		fail(w, http.StatusConflict, code, msg, map[string]any{"revision": rev.Current})
	case errors.Is(err, ErrNotFound):
		fail(w, http.StatusNotFound, "not_found", "no such workspace", nil)
	case errors.Is(err, ErrRemoved):
		fail(w, http.StatusGone, "removed", "this workspace was removed; its id cannot be used again", nil)
	case errors.Is(err, ErrNotSuspended):
		fail(w, http.StatusConflict, "not_suspended", "suspend the workspace before removing it", nil)
	case errors.Is(err, ErrKeyUsed):
		fail(w, http.StatusConflict, "key_already_used", "this secret was used before; generate a new one", nil)
	default:
		slog.ErrorContext(r.Context(), "workspaces: provisioning call failed", "err", err)
		fail(w, http.StatusInternalServerError, "internal_error", "internal server error", nil)
	}
}

func fail(w http.ResponseWriter, status int, code, msg string, extra map[string]any) {
	body := map[string]any{"error": code, "message": msg}
	for k, v := range extra {
		body[k] = v
	}
	writeJSON(w, status, body)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
