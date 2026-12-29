package main

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type wsView struct {
	ID, Name, State, Links string
	Revision               int64
	Members                []string
	Key                    *struct{ Prefix string }
}

func (e *wsEnv) view(id string) wsView {
	e.t.Helper()
	var v wsView
	if err := json.Unmarshal([]byte(e.want(200, "GET "+id)(e.prov("GET", "/"+id, ""))), &v); err != nil {
		e.t.Fatal(err)
	}
	return v
}

func (e *wsEnv) count(q string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(e.ctx, q, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// redirect follows no redirect and returns the status and target of a short link.
func (e *wsEnv) redirect(key string) (int, string) {
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Get(e.origin + "/u/" + key)
	if err != nil {
		e.t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode, resp.Header.Get("Location")
}

// refused checks a call's status and error code.
func (e *wsEnv) refused(what string, status int, code string, got int, body string) {
	e.t.Helper()
	if got != status || !strings.Contains(body, `"error":"`+code+`"`) {
		e.t.Errorf("%s = %d %s; want %d %s", what, got, body, status, code)
	}
}

func TestWorkspaceProvisioning(t *testing.T) {
	e, _ := startWorkspaces(t, "ann@example.com") // a provider, so sign-in works
	e.bound(e.origin)
	call := func(what string, status int, code, method, path, body string) {
		t.Helper()
		got, b := e.prov(method, path, body)
		if status < 300 {
			if got != status {
				t.Errorf("%s: %s %s = %d %s; want %d", what, method, path, got, b, status)
			}
			return
		}
		e.refused(what+": "+method+" "+path, status, code, got, b)
	}

	// Every call twice; the second changes nothing.
	call("make", 201, "", "PUT", "/w1", `{"name":"One"}`)
	call("make again", 200, "", "PUT", "/w1", `{"name":"One"}`)
	call("rename", 200, "", "PUT", "/w1", `{"name":"Uno"}`)
	secret := newKey()
	audits := func() int { return e.count(`SELECT count(*) FROM audit_log`) }
	for _, c := range [][2]string{
		{"/w1/members", `{"revision":1,"subjects":["s1","s2"]}`},
		{"/w1/key", `{"secret":"` + secret + `"}`},
		{"/w1/state", `{"revision":2,"state":"suspended","links":"keep"}`},
		{"/w1/state", `{"revision":3,"state":"active"}`},
	} {
		call("first", 200, "", "PUT", c[0], c[1])
		n := audits()
		call("repeat", 200, "", "PUT", c[0], c[1])
		if audits() != n {
			t.Errorf("repeating PUT %s wrote to the audit log: it changed something", c[0])
		}
	}
	if v := e.view("w1"); v.Name != "Uno" || v.State != "active" || v.Links != "keep" || v.Revision != 3 ||
		fmt.Sprint(v.Members) != "[s1 s2]" || v.Key == nil || v.Key.Prefix != secret[:12] {
		t.Errorf("w1 = %+v", v)
	}
	if _, body := e.prov("GET", "/w1", ""); strings.Contains(body, secret) {
		t.Error("the API shows the key's secret")
	}

	// Revisions: one number for members and state.
	call("late members", 409, "stale_revision", "PUT", "/w1/members", `{"revision":1,"subjects":["s1","s2"]}`)
	if _, body := e.prov("PUT", "/w1/members", `{"revision":2,"subjects":["gone"]}`); !strings.Contains(body, `"revision":3`) {
		t.Errorf("a stale call must name the current revision: %s", body)
	}
	call("same number, other call", 409, "revision_conflict", "PUT", "/w1/members", `{"revision":3,"subjects":["s1"]}`)
	call("next members", 200, "", "PUT", "/w1/members", `{"revision":4,"subjects":["s2","s1","s1"]}`)
	call("same list, other order", 200, "", "PUT", "/w1/members", `{"revision":4,"subjects":["s1","s2"]}`)
	call("same number, other list", 409, "revision_conflict", "PUT", "/w1/members", `{"revision":4,"subjects":["s1"]}`)
	call("late resume", 409, "stale_revision", "PUT", "/w1/state", `{"revision":3,"state":"active"}`)
	call("nobody", 200, "", "PUT", "/w1/members", `{"revision":5,"subjects":[]}`)
	if v := e.view("w1"); len(v.Members) != 0 || v.Members == nil {
		t.Errorf("members after an empty list = %#v; want []", v.Members)
	}

	// Refused input.
	for _, c := range [][4]string{
		{"PUT", "/bad.id", `{"name":"x"}`, "invalid_id"},
		{"PUT", "/w2", `{"name":" "}`, "invalid_request"},
		{"PUT", "/w1/members", `{"revision":6}`, "invalid_request"},
		{"PUT", "/w1/members", `{"revision":6,"subject":["s1"]}`, "invalid_request"},
		{"PUT", "/w1/members", `{"revision":6,"subjects":["a b"]}`, "invalid_request"},
		{"PUT", "/w1/members", `{"subjects":["s1"]}`, "invalid_revision"},
		{"PUT", "/w1/state", `{"revision":6,"state":"suspended"}`, "invalid_request"},
		{"PUT", "/w1/state", `{"revision":6,"state":"active","links":"stop"}`, "invalid_request"},
		{"PUT", "/w1/key", `{"secret":"slk_short"}`, "invalid_request"},
		{"PUT", "/w1/key", `{"secret":"` + strings.TrimPrefix(newKey(), "slk_") + `"}`, "invalid_request"},
		{"DELETE", "/w1/key", "", "invalid_request"},
		{"DELETE", "/w1", "", "invalid_revision"},
	} {
		call("bad input", 400, c[3], c[0], c[1], c[2])
	}
	call("unknown", 404, "not_found", "PUT", "/nope/members", `{"revision":1,"subjects":[]}`)
	call("unknown", 404, "not_found", "DELETE", "/nope?revision=1", "")

	// Keys.
	keyed := func(s string) int { code, _ := e.do(caller{bearer: s}, "GET", "/api/links", ""); return code }
	second := newKey()
	call("replace key", 200, "", "PUT", "/w1/key", `{"secret":"`+second+`"}`)
	if a, b := keyed(secret), keyed(second); a != 401 || b != 200 {
		t.Errorf("after replacing a key: old %d new %d; want 401 200", a, b)
	}
	call("late repeat of the old key", 409, "key_already_used", "PUT", "/w1/key", `{"secret":"`+secret+`"}`)
	call("late end of the old key", 204, "", "DELETE", "/w1/key?prefix="+secret[:12], "")
	if got := keyed(second); got != 200 {
		t.Errorf("a late end of the old key ended the new one: %d", got)
	}
	call("make w2", 201, "", "PUT", "/w2", `{"name":"Two"}`)
	call("another workspace's key", 409, "key_already_used", "PUT", "/w2/key", `{"secret":"`+second+`"}`)
	call("end key", 204, "", "DELETE", "/w1/key?prefix="+second[:12], "")
	call("end key again", 204, "", "DELETE", "/w1/key?prefix="+second[:12], "")
	if got := keyed(second); got != 401 {
		t.Errorf("an ended key = %d; want 401", got)
	}

	// All at once: one workspace is made, and one key and one list win.
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e.prov("PUT", "/par", `{"name":"Par"}`)
			e.prov("PUT", "/par/key", `{"secret":"`+newKey()+`"}`)
			e.prov("PUT", "/par/members", fmt.Sprintf(`{"revision":%d,"subjects":["s%d"]}`, i+1, i+1))
		}()
	}
	wg.Wait()
	if v := e.view("par"); v.Revision != 12 || fmt.Sprint(v.Members) != "[s12]" {
		t.Errorf("after parallel calls: %+v; want revision 12 with s12", v)
	}
	if n := e.count(`SELECT count(*) FROM api_tokens t JOIN workspaces w ON w.owner_id = t.user_id WHERE w.external_id = 'par' AND t.revoked_at IS NULL`); n != 1 {
		t.Errorf("%d live keys after parallel calls; want 1", n)
	}
	if n := e.count(`SELECT count(*) FROM users WHERE kind = 'workspace'`); n != 3 {
		t.Errorf("%d workspace rows; want 3", n)
	}

	// Credentials do not cross. The provisioning token opens nothing else, and
	// nothing else opens the provisioning API.
	call("key for w2", 200, "", "PUT", "/w2/key", `{"secret":"`+secret[:len(secret)-2]+`AA"}`)
	for _, r := range e.routes {
		method, path, _ := strings.Cut(r, " ")
		path = strings.NewReplacer("{key}", "k", "{slug}", "s", "{id}", "1", "{name}", "overview", "{file}", "qr.svg").Replace(path)
		if strings.HasPrefix(path, "/provisioning/") {
			for name, c := range map[string]caller{"nobody": {}, "a workspace key": {bearer: secret[:len(secret)-2] + "AA"}} {
				if code, body := e.do(c, method, path, "{}"); code != 401 {
					t.Errorf("%s: %s = %d %s; want 401", name, r, code, body)
				}
			}
			continue
		}
		if !strings.HasPrefix(path, "/api/") && !strings.HasPrefix(path, "/admin/") && !strings.HasPrefix(path, "/account/") && path != "/mcp" {
			continue
		}
		if path == "/api/public/home" || path == "/api/version" || path == "/api/openapi.yaml" {
			continue
		}
		if code, body := e.do(caller{bearer: provToken}, method, path, "{}"); code != 401 && code != 403 {
			t.Errorf("provisioning token: %s = %d %.200s; want 401 or 403", r, code, body)
		}
	}
	if code, _ := e.do(caller{bearer: "old-token"}, "GET", "/provisioning/v1/workspaces", ""); code != 200 {
		t.Errorf("the second configured token = %d; want 200", code)
	}
}

// TestWorkspaceSuspendAndRemove follows a workspace to its end.
func TestWorkspaceSuspendAndRemove(t *testing.T) {
	e, people := startWorkspaces(t, "ann@example.com")
	ann := people[0]
	secret, keep := newKey(), newKey()
	for id, k := range map[string]string{"w": secret, "other": keep} {
		e.want(201, "make")(e.prov("PUT", "/"+id, `{"name":"`+id+`"}`))
		e.want(200, "key")(e.prov("PUT", "/"+id+"/key", `{"secret":"`+k+`"}`))
	}
	e.want(200, "members")(e.prov("PUT", "/w/members", `{"revision":1,"subjects":["`+ann.subject+`"]}`))
	e.want(200, "sign-in")(e.signIn(ann))
	key, member := caller{bearer: secret}, caller{client: ann.client}
	e.want(201, "campaign")(e.do(key, "POST", "/api/campaigns", `{"name":"C","default_fallback_url":"https://example.com/fallback-secret"}`))
	e.want(201, "link")(e.do(key, "POST", "/api/links", `{"destination_url":"https://example.com/secret-place","key":"w-1","campaign_slug":"c","fallback_url":"https://example.com/fb"}`, "Idempotency-Key", "k"))
	e.want(201, "link")(e.do(caller{bearer: keep}, "POST", "/api/links", `{"destination_url":"https://example.com/other","key":"other-1"}`))
	hit := func(what, key string, want int) {
		t.Helper()
		if code, loc := e.redirect(key); code != want {
			t.Errorf("%s: /u/%s = %d %s; want %d", what, key, code, loc, want)
		}
	}
	hit("active", "w-1", 302)

	// Suspended, links kept: look and export only, and the key does nothing.
	e.want(200, "suspend")(e.prov("PUT", "/w/state", `{"revision":2,"state":"suspended","links":"keep"}`))
	hit("suspended, links kept", "w-1", 302)
	for _, p := range []string{"/api/links", "/api/links/w-1", "/api/campaigns/c/export.csv", "/api/campaigns/c/qr.zip", "/api/reports/overview"} {
		if code, body := e.do(member, "GET", p, ""); code != 200 {
			t.Errorf("a member of a suspended workspace: GET %s = %d %s; want 200", p, code, body)
		}
		code, body := e.do(key, "GET", p, "")
		e.refused("key of a suspended workspace: GET "+p, 403, "workspace_suspended", code, body)
	}
	for _, c := range [][3]string{{"POST", "/api/links", `{"destination_url":"https://example.com/n"}`}, {"PATCH", "/api/links/w-1", `{"title":"x"}`},
		{"DELETE", "/api/links/w-1", ""}, {"DELETE", "/api/campaigns/c", ""}} {
		code, body := e.do(member, c[0], c[1], c[2])
		e.refused("a member of a suspended workspace: "+c[0]+" "+c[1], 403, "workspace_suspended", code, body)
	}

	// Links stopped: at once, although cached, and without the fallback.
	e.want(200, "stop links")(e.prov("PUT", "/w/state", `{"revision":3,"state":"suspended","links":"stop"}`))
	hit("links stopped", "w-1", 404)
	hit("another workspace", "other-1", 302)
	e.want(200, "resume")(e.prov("PUT", "/w/state", `{"revision":4,"state":"active"}`))
	hit("resumed", "w-1", 302)
	e.want(200, "key works again")(e.do(key, "GET", "/api/links", ""))

	// Removal. A late DELETE from an earlier suspension is refused.
	refuse := func(what, path string, status int, code string) {
		t.Helper()
		got, body := e.prov("DELETE", path, "")
		e.refused(what, status, code, got, body)
	}
	refuse("remove while active", "/w?revision=4", 409, "not_suspended")
	e.want(200, "suspend again")(e.prov("PUT", "/w/state", `{"revision":5,"state":"suspended","links":"keep"}`))
	refuse("a late remove", "/w?revision=3", 409, "stale_revision")
	refuse("a future remove", "/w?revision=6", 409, "stale_revision")
	if code, _ := e.redirect("w-1"); code != 302 {
		t.Errorf("a refused remove stopped the links")
	}
	otherRows := func() string {
		var s string
		if err := e.pool.QueryRow(e.ctx, `SELECT json_agg(l)::text FROM links l JOIN workspaces w ON w.owner_id = l.user_id WHERE w.external_id = 'other'`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := otherRows()
	e.want(204, "remove")(e.prov("DELETE", "/w?revision=5", ""))
	hit("removed", "w-1", 404)
	e.want(204, "remove again")(e.prov("DELETE", "/w?revision=5", ""))
	e.want(204, "remove again, old revision")(e.prov("DELETE", "/w?revision=1", ""))
	if code, body := e.do(member, "GET", "/api/links", ""); code != 403 {
		t.Errorf("a member of a removed workspace = %d %s; want 403", code, body)
	}
	if code, _ := e.do(key, "GET", "/api/links", ""); code != 401 {
		t.Errorf("the key of a removed workspace = %d; want 401", code)
	}
	for _, c := range [][2]string{{"", `{"name":"again"}`}, {"/members", `{"revision":9,"subjects":[]}`}, {"/state", `{"revision":9,"state":"active"}`}, {"/key", `{"secret":"` + newKey() + `"}`}} {
		got, body := e.prov("PUT", "/w"+c[0], c[1])
		e.refused("PUT "+c[0]+" on a removed workspace", 410, "removed", got, body)
	}

	// The data goes in the background.
	owned := `SELECT (SELECT count(*) FROM links WHERE user_id = o) + (SELECT count(*) FROM campaigns WHERE user_id = o)
		+ (SELECT count(*) FROM idempotency_keys WHERE user_id = o)
		+ (SELECT count(*) FROM audit_log WHERE user_id = o AND metadata::text LIKE '%example.com%')
		FROM (SELECT owner_id AS o FROM workspaces WHERE external_id = 'w') x`
	for deadline := time.Now().Add(10 * time.Second); e.count(owned) != 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d rows of a removed workspace are left", e.count(owned))
		}
	}
	if n := e.count(`SELECT count(*) FROM clicks c LEFT JOIN links l ON l.id = c.link_id WHERE l.id IS NULL`); n != 0 {
		t.Errorf("%d clicks without a link are left", n)
	}
	if e.count(`SELECT count(*) FROM audit_log WHERE action = 'link.created' AND metadata ? 'destination_redacted'`) != 1 {
		t.Error("the audit rows of a removed workspace must stay, without destinations")
	}
	if otherRows() != before {
		t.Error("removing one workspace changed another")
	}
	code, body := e.do(caller{bearer: keep}, "POST", "/api/links", `{"destination_url":"https://example.com/reuse","key":"w-1"}`)
	if code != 409 {
		t.Errorf("reusing a removed workspace's short key = %d %s; want 409", code, body)
	}
}

// TestWorkspaceSettings covers what changes on the site itself.
func TestWorkspaceSettings(t *testing.T) {
	e, people := startWorkspaces(t, "root@example.com", "ann@example.com")
	root, ann := people[0], people[1]
	e.want(201, "make")(e.prov("PUT", "/w", `{"name":"Named"}`))
	e.want(200, "members")(e.prov("PUT", "/w/members", `{"revision":1,"subjects":["`+root.subject+`","`+ann.subject+`"]}`))
	if body := e.want(200, "sign-in")(e.signIn(ann)); !strings.Contains(body, `"is_admin":false`) {
		t.Errorf("the first person in became an admin: %s", body)
	}
	if body := e.want(200, "sign-in")(e.signIn(root)); !strings.Contains(body, `"is_admin":true`) {
		t.Errorf("ADMIN_EMAIL is not an admin: %s", body)
	}
	admin := caller{client: root.client}
	// Not a member any more: the admin keeps the admin pages and sees no links.
	e.want(200, "members")(e.prov("PUT", "/w/members", `{"revision":2,"subjects":["`+ann.subject+`"]}`))
	e.want(201, "create")(e.do(caller{client: ann.client}, "POST", "/api/links", `{"destination_url":"https://example.com/x","title":"A public title"}`))
	e.want(403, "an admin who is no member")(e.do(admin, "GET", "/api/links?workspace=w", ""))
	if body := e.want(200, "users")(e.do(admin, "GET", "/admin/users", "")); strings.Contains(body, "workspace:") || !strings.Contains(body, "ann@example.com") {
		t.Errorf("/admin/users = %s; want people only", body)
	}
	owner := e.count(`SELECT owner_id::int FROM workspaces`)
	for _, c := range [][2]string{{"GET", ""}, {"POST", "/deactivate"}, {"POST", "/reactivate"}} {
		body := `{"note":"x"}`
		if c[1] == "/deactivate" {
			body = `{"reason":"other","note":"x"}`
		}
		if code, _ := e.do(admin, c[0], fmt.Sprintf("/admin/users/%d%s", owner, c[1]), body); code != 404 {
			t.Errorf("%s /admin/users/{workspace row}%s = %d; want 404", c[0], c[1], code)
		}
	}
	body := e.want(200, "audit")(e.do(admin, "GET", "/admin/audit?workspace=w&action=link.created", ""))
	if !strings.Contains(body, `"total":1`) || !strings.Contains(body, `"actor_email":"ann@example.com"`) || !strings.Contains(body, `"user_email":"Named"`) {
		t.Errorf("/admin/audit?workspace=w = %s", body)
	}
	if body := e.want(200, "audit")(e.do(admin, "GET", "/admin/audit?workspace=nope", "")); !strings.Contains(body, `"total":0`) {
		t.Errorf("/admin/audit of an unknown workspace = %s", body)
	}
	e.want(400, "home_mode activity")(e.do(admin, "PATCH", "/admin/settings", `{"key":"home_mode","value":"activity"}`))
	// Stored before workspaces were turned on.
	if _, err := e.pool.Exec(e.ctx, `UPDATE settings SET value = 'activity' WHERE key = 'home_mode'`); err != nil {
		t.Fatal(err)
	}
	if body := e.want(200, "home")(e.do(caller{}, "GET", "/api/public/home", "")); !strings.Contains(body, `"mode":"default"`) || strings.Contains(body, "activity") {
		t.Errorf("/api/public/home with workspaces on = %s", body)
	}

	// The same database with the setting off again: the key does nothing, there is
	// no provisioning API, and stopped links stay stopped.
	secret := newKey()
	e.want(200, "key")(e.prov("PUT", "/w/key", `{"secret":"`+secret+`"}`))
	off := *e.cfg
	off.WorkspacesEnabled, off.WorkspacesProvisioningHashes = false, nil
	h, routes, closeFn, err := newPostgresHandler(e.ctx, &off, e.pool)
	if err != nil {
		t.Fatal(err)
	}
	defer closeFn()
	for _, r := range routes {
		if strings.Contains(r, "provisioning") {
			t.Errorf("route %s with workspaces off", r)
		}
	}
	srv := testServer(t, h)
	e.bound(srv)
	for token, path := range map[string]string{secret: "/api/links", provToken: "/api/links"} {
		req, _ := http.NewRequest("GET", srv+path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 401 {
			t.Errorf("GET %s with workspaces off = %d; want 401", path, resp.StatusCode)
		}
	}
}

// TestWorkspaceStart checks turning the setting on over a site people use.
func TestWorkspaceStart(t *testing.T) {
	e, _ := startWorkspaces(t)
	if _, err := e.pool.Exec(e.ctx, `INSERT INTO users (email) VALUES ('p@example.com')`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(e.ctx, `INSERT INTO links (user_id, key, destination_url) SELECT id, 'mine', 'https://example.com' FROM users`); err != nil {
		t.Fatal(err)
	}
	start := func() error {
		ctx, cancel := context.WithCancel(e.ctx)
		defer cancel()
		_, _, closeFn, err := newPostgresHandler(ctx, e.cfg, e.pool)
		if err == nil {
			closeFn()
		}
		return err
	}
	if err := start(); err == nil || !strings.Contains(err.Error(), "1 links and campaigns belong to people") {
		t.Errorf("starting over a person's link: %v; want a refusal with the count", err)
	}
	e.want(201, "make")(e.prov("PUT", "/w", `{"name":"W"}`))
	if err := start(); err != nil {
		t.Errorf("starting once a workspace exists: %v; want a warning only", err)
	}
}

// TestOwnerScopedCalls reads the source of everything that serves owner data and
// allows AuthUser.ID in one place only: naming who acted. Anything else must use
// OwnerID, or it would reach a person's own rows instead of the workspace's.
func TestOwnerScopedCalls(t *testing.T) {
	var files []string
	for _, g := range []string{"links.go", "campaigns*.go", "reports.go", "events.go"} {
		m, _ := filepath.Glob("../../internal/handlers/" + g)
		files = append(files, m...)
	}
	for _, g := range []string{"../../internal/idempotency/*.go", "../../internal/mcpserver/*.go"} {
		m, _ := filepath.Glob(g)
		files = append(files, m...)
	}
	checked := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		checked++
		fset := token.NewFileSet()
		tree, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		allowed := map[ast.Expr]bool{}
		ast.Inspect(tree, func(n ast.Node) bool {
			if as, ok := n.(*ast.AssignStmt); ok && len(as.Lhs) == 1 {
				if id, ok := as.Lhs[0].(*ast.Ident); ok && id.Name == "actor" {
					allowed[as.Rhs[0]] = true
				}
			}
			if fn, ok := n.(*ast.FuncDecl); ok && fn.Name.Name == "actingUser" {
				return false
			}
			if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "ID" && !allowed[sel] {
				if x, ok := sel.X.(*ast.Ident); ok && (x.Name == "u" || x.Name == "user") {
					t.Errorf("%s: %s.ID scopes by the person; use OwnerID()", fset.Position(sel.Pos()), x.Name)
				}
			}
			return true
		})
	}
	if checked < 8 {
		t.Errorf("only %d files checked; have they moved?", checked)
	}
}
