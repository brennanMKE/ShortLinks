package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/brennanMKE/ShortLinks/internal/audit"
	"github.com/brennanMKE/ShortLinks/internal/auth"
	"github.com/brennanMKE/ShortLinks/internal/mcpserver"
)

// marker is in every free-text value of workspace B, and nowhere else.
const marker = "bmark"

const linksB = "/api/links/" + marker + "-1"

// wsReads are the GET requests made for each /api route. Every one is made with
// workspace A open; none may show anything of B.
var wsReads = map[string][]string{
	"GET /api/links": {
		"/api/links", "/api/links?q=shared&status=all&sort=-created&page=1&per_page=50",
		"/api/links?group=content&status=all&sort=clicks&page=1&per_page=50", "/api/links?q=" + marker + "&status=all&sort=clicks",
		"/api/links?campaign=spring&status=all&sort=clicks_window&window=30d", "/api/links?external_id=ext-1&status=all&sort=title"},
	"GET /api/links/{key}":                 {"/api/links/akey-1", linksB},
	"GET /api/links/{key}/qr.svg":          {"/api/links/akey-1/qr.svg", linksB + "/qr.svg"},
	"GET /api/links/{key}/qr.png":          {"/api/links/akey-1/qr.png", linksB + "/qr.png"},
	"GET /api/links/by-external-id/{id}":   {"/api/links/by-external-id/ext-1", "/api/links/by-external-id/ext-" + marker},
	"GET /api/campaigns":                   {"/api/campaigns"},
	"GET /api/campaigns/{slug}":            {"/api/campaigns/spring", "/api/campaigns/only-" + marker},
	"GET /api/campaigns/{slug}/stats":      {"/api/campaigns/spring/stats", "/api/campaigns/only-" + marker + "/stats"},
	"GET /api/campaigns/{slug}/links":      {"/api/campaigns/spring/links", "/api/campaigns/only-" + marker + "/links"},
	"GET /api/campaigns/{slug}/qr.zip":     {"/api/campaigns/spring/qr.zip", "/api/campaigns/spring/qr.zip?keys=" + marker + "-1", "/api/campaigns/only-" + marker + "/qr.zip"},
	"GET /api/campaigns/{slug}/export.csv": {"/api/campaigns/spring/export.csv", "/api/campaigns/only-" + marker + "/export.csv"},
	"GET /api/me":                          {"/api/me"},
	"GET /api/reports/{name}": {
		"/api/reports/overview?range=7d", "/api/reports/top-content?range=7d", "/api/reports/top-links?range=7d",
		"/api/reports/breakdown?range=7d&dimension=source", "/api/reports/breakdown?range=7d&dimension=campaign",
		"/api/reports/timeseries?range=7d&split_by=content", "/api/reports/movers?range=7d&min_clicks=1", "/api/reports/idle-links?min_age_days=0",
		"/api/reports/campaign-comparison?range=7d", "/api/reports/campaign-performance?range=7d&slug=spring",
		"/api/reports/campaign-performance?range=7d&slug=only-" + marker, "/api/reports/link-performance?range=7d&key=akey-1",
		"/api/reports/link-performance?range=7d&key=" + marker + "-1", "/api/reports/overview?range=all&campaign=only-" + marker},
}

// wsWrite is one change. In bodies and paths, $P is replaced by the caller's
// name, so every caller makes its own things.
type wsWrite struct {
	path, body string
	want       int
}

// wsWrites are the changes made for each /api route: some aimed at B's things by
// name, which must not be found, and some with values B also uses, which must
// work on A alone.
var wsWrites = map[string][]wsWrite{
	"POST /api/links": {
		{"/api/links", `{"destination_url":"https://example.com/shared"}`, 201},
		{"/api/links", `{"destination_url":"https://example.com/$P","external_id":"$P"}`, 201},
		{"/api/links", `{"destination_url":"https://example.com/$P","external_id":"ext-` + marker + `-$P","campaign_slug":"only-` + marker + `"}`, 404},
		{"/api/links", `{"destination_url":"https://example.com/$P/2","campaign_id":$BCAMPAIGN}`, 404},
		{"/api/links", `{"destination_url":"https://example.com/$P/3","key":"` + marker + `-1"}`, 409},
	},
	"PATCH /api/links/{key}": {
		{linksB, `{"title":"changed"}`, 404}, {linksB, `{"active":false}`, 404}, {linksB, `{"active":true}`, 404},
		{"/api/links/akey-1", `{"title":"A $P"}`, 200}},
	"DELETE /api/links/{key}": {{linksB, "", 404}, {linksB + "?purge=true", "", 404}},
	"POST /api/campaigns":     {{"/api/campaigns", `{"name":"Spring"}`, 201}},
	"PATCH /api/campaigns/{slug}": {
		{"/api/campaigns/only-" + marker, `{"name":"changed"}`, 404}, {"/api/campaigns/spring", `{"description":"$P"}`, 200}},
	"DELETE /api/campaigns/{slug}": {{"/api/campaigns/only-" + marker, "", 404}, {"/api/campaigns/doomed-$P", "", 200}},
	"POST /api/campaigns/{slug}/links": {
		{"/api/campaigns/only-" + marker + "/links", `{"keys":["akey-1"]}`, 404}, {"/api/campaigns/spring/links", `{"keys":["` + marker + `-1"]}`, 404}},
	"DELETE /api/campaigns/{slug}/links/{key}": {
		{"/api/campaigns/spring/links/" + marker + "-1", "", 404}, {"/api/campaigns/only-" + marker + "/links/" + marker + "-1", "", 404}},
	"POST /api/campaigns/{slug}/links/batch": {
		{"/api/campaigns/only-" + marker + "/links/batch", `{"rows":[{"destination_url":"https://example.com/b","utm_source":"x"}]}`, 404},
		{"/api/campaigns/spring/links/batch", `{"rows":[{"destination_url":"https://example.com/shared","utm_source":"$P"}]}`, 201}},
}

// wsNoCase lists the /api routes the leak test has no case for, and why.
var wsNoCase = map[string]string{
	"GET /api/events":       "a stream: TestWorkspaceEvents",
	"GET /api/reports":      "the list of reports, the same for everybody",
	"GET /api/public/home":  "public; activity mode, the only part made from links, is off (TestWorkspaceSettings)",
	"GET /api/version":      "public build id",
	"GET /api/openapi.yaml": "public API description",
}

type toolCall struct {
	args string
	ok   bool // the call works on A; otherwise it must be an error
}

// wsTools are the calls made for each MCP tool, by the same rules.
var wsTools = map[string][]toolCall{
	"whoami":                      {{`{}`, true}},
	"list_reports":                {{`{}`, true}},
	"list_links":                  {{`{}`, true}, {`{"q":"` + marker + `"}`, true}, {`{"group":"content"}`, true}, {`{"external_id":"ext-1"}`, true}},
	"get_link":                    {{`{"key":"akey-1"}`, true}, {`{"key":"` + marker + `-1"}`, false}},
	"get_link_by_external_id":     {{`{"external_id":"ext-1"}`, true}, {`{"external_id":"ext-` + marker + `"}`, false}},
	"get_link_qr":                 {{`{"key":"akey-1"}`, true}, {`{"key":"` + marker + `-1"}`, false}},
	"list_campaigns":              {{`{}`, true}},
	"get_campaign":                {{`{"slug":"spring"}`, true}, {`{"slug":"only-` + marker + `"}`, false}},
	"list_campaign_links":         {{`{"slug":"spring"}`, true}, {`{"slug":"only-` + marker + `"}`, false}},
	"get_overview":                {{`{"range":"7d"}`, true}, {`{"range":"all"}`, true}},
	"get_top_content":             {{`{"range":"7d"}`, true}},
	"get_top_links":               {{`{"range":"7d"}`, true}},
	"get_breakdown":               {{`{"range":"7d","dimension":"source"}`, true}, {`{"range":"7d","dimension":"campaign"}`, true}},
	"get_timeseries":              {{`{"range":"7d","split_by":"content"}`, true}},
	"get_movers":                  {{`{"range":"7d","min_clicks":1}`, true}},
	"get_idle_links":              {{`{"min_age_days":0}`, true}},
	"compare_campaigns":           {{`{"range":"7d"}`, true}},
	"get_campaign_performance":    {{`{"range":"7d","slug":"spring"}`, true}, {`{"range":"7d","slug":"only-` + marker + `"}`, false}},
	"get_link_performance":        {{`{"range":"7d","key":"akey-1"}`, true}, {`{"range":"7d","key":"` + marker + `-1"}`, false}},
	"create_link":                 {{`{"destination_url":"https://example.com/shared"}`, true}, {`{"destination_url":"https://example.com/mcp","campaign_slug":"only-` + marker + `"}`, false}},
	"update_link":                 {{`{"key":"` + marker + `-1","title":"changed"}`, false}},
	"deactivate_link":             {{`{"key":"` + marker + `-1"}`, false}},
	"reactivate_link":             {{`{"key":"` + marker + `-1"}`, false}},
	"purge_link":                  {{`{"key":"` + marker + `-1","confirm_key":"` + marker + `-1"}`, false}},
	"create_campaign":             {{`{"name":"Spring"}`, true}},
	"update_campaign":             {{`{"slug":"only-` + marker + `","name":"changed"}`, false}},
	"delete_campaign":             {{`{"slug":"only-` + marker + `"}`, false}},
	"assign_links_to_campaign":    {{`{"slug":"spring","keys":["` + marker + `-1"]}`, false}, {`{"slug":"only-` + marker + `","keys":["akey-1"]}`, false}},
	"remove_link_from_campaign":   {{`{"slug":"only-` + marker + `","key":"` + marker + `-1"}`, false}},
	"batch_create_campaign_links": {{`{"slug":"only-` + marker + `","rows":[{"destination_url":"https://example.com/b","utm_source":"x"}]}`, false}},
}

var timestamps = regexp.MustCompile(`\d{4}-\d\d-\d\dT[0-9:.]+(Z|[+-]\d\d:\d\d)`)

// apiToken is what whoami says of the calling key; keys differ.
var apiToken = regexp.MustCompile(` with token \\"[^"]*"( \(read-only\))?|\\*"api_token\\*":\s*\{[^}]*\}`)

// seedWorkspace fills a workspace through its own key. Both get the same slugs,
// external ids, destination and Idempotency-Key; B's text carries the marker.
func (e *wsEnv) seedWorkspace(c caller, key, tag string, clicks int) {
	t := e.t
	t.Helper()
	post := func(path, body string, header ...string) string {
		t.Helper()
		code, got := e.do(c, "POST", path, body, header...)
		if code != 201 {
			t.Fatalf("seed %s: POST %s = %d %s", c.name, path, code, got)
		}
		return got
	}
	post("/api/campaigns", `{"name":"Spring","description":"`+tag+`","default_utm_term":"`+tag+`"}`)
	post("/api/campaigns", `{"name":"Only `+tag+`"}`)
	post("/api/links", `{"destination_url":"https://example.com/`+tag+`","key":"`+key+`","title":"`+tag+` one","campaign_slug":"spring","external_id":"ext-1","utm_source":"src-`+tag+`","utm_content":"c-`+tag+`","placement":"p-`+tag+`"}`)
	post("/api/links", `{"destination_url":"https://example.com/`+tag+`/2","title":"`+tag+` two","external_id":"ext-`+tag+`","campaign_slug":"only-`+tag+`"}`)
	// Never clicked, for the idle report.
	post("/api/links", `{"destination_url":"https://example.com/`+tag+`/idle","title":"`+tag+` idle"}`)
	// Identical in both: the second workspace must get its own link, not a
	// replay of the first one's answer and not its link for the address.
	post("/api/links", `{"destination_url":"https://example.com/shared","title":"shared"}`, "Idempotency-Key", "same-key")
	for _, p := range []string{"-get", "-key", "-both"} {
		post("/api/campaigns", `{"name":"Doomed`+p+`"}`)
	}
	if _, err := e.pool.Exec(e.ctx,
		`INSERT INTO clicks (link_id, campaign_id, clicked_at, utm_source, utm_content)
		 SELECT l.id, l.campaign_id, now() - interval '1 day', 'src-'||$1, 'c-'||$1 FROM links l, generate_series(1, $3::int)
		  WHERE l.user_id = (SELECT owner_id FROM workspaces WHERE external_id = $2) AND l.title NOT LIKE '%idle'`, tag, c.workspace, clicks); err != nil {
		t.Fatal(err)
	}
}

// snapshot is every row workspace id owns, as text.
func (e *wsEnv) snapshot(id string) string {
	var s string
	err := e.pool.QueryRow(e.ctx, `
		WITH o AS (SELECT owner_id AS id FROM workspaces WHERE external_id = $1)
		SELECT concat_ws(E'\n',
		  (SELECT json_agg(x ORDER BY x.id) FROM links x, o WHERE x.user_id = o.id),
		  (SELECT json_agg(x ORDER BY x.id) FROM campaigns x, o WHERE x.user_id = o.id),
		  (SELECT json_agg(x ORDER BY x.id) FROM clicks x JOIN links l ON l.id = x.link_id, o WHERE l.user_id = o.id),
		  (SELECT json_agg(x ORDER BY x.key) FROM idempotency_keys x, o WHERE x.user_id = o.id),
		  (SELECT json_agg(x ORDER BY x.id) FROM audit_log x, o WHERE x.user_id = o.id),
		  (SELECT json_agg(x ORDER BY x.subject) FROM workspace_members x, o WHERE x.owner_id = o.id),
		  (SELECT json_agg(x) FROM workspaces x, o WHERE x.owner_id = o.id))`, id).Scan(&s)
	if err != nil {
		e.t.Fatal(err)
	}
	return s
}

// leakEnv is two workspaces, a member of A only, a member of both, and keys.
type leakEnv struct {
	*wsEnv
	ann, both, nobody *person
	keyA, keyB, readA caller
}

func startLeak(t *testing.T) *leakEnv {
	e, p := startWorkspaces(t, "ann@example.com", "both@example.com", "nobody@example.com")
	l := &leakEnv{wsEnv: e, ann: p[0], both: p[1], nobody: p[2]}
	for id, members := range map[string][]string{"team-a": {l.ann.subject, l.both.subject}, "team-b": {l.both.subject}} {
		name := "Team A"
		if id == "team-b" {
			name = "Team " + marker
		}
		e.want(201, "make "+id)(e.prov("PUT", "/"+id, `{"name":"`+name+`"}`))
		m, _ := json.Marshal(map[string]any{"revision": 1, "subjects": members})
		e.want(200, "members of "+id)(e.prov("PUT", "/"+id+"/members", string(m)))
		c := caller{name: "key", bearer: newKey(), workspace: id}
		e.want(200, "key of "+id)(e.prov("PUT", "/"+id+"/key", `{"secret":"`+c.bearer+`"}`))
		if id == "team-a" {
			l.keyA = c
		} else {
			l.keyB = c
		}
	}
	var owner int64
	if err := e.pool.QueryRow(e.ctx, `SELECT owner_id FROM workspaces WHERE external_id = 'team-a'`).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	// The API makes no read-only keys, but the server honours one.
	_, secret, err := auth.NewStore(e.pool).CreateAPIToken(e.ctx, auth.NewAPIToken{UserID: owner, Name: "ro", ReadOnly: true}, nil, audit.Entry{})
	if err != nil {
		t.Fatal(err)
	}
	l.readA = caller{name: "read-only", bearer: secret, readOnly: true}
	return l
}

// TestWorkspaceLeaks is the proof that nothing crosses between two workspaces
// (#0201), over every REST route and MCP tool the server registers.
//
// Reads are made with only A filled, and again after B is: they must be the same
// to the byte, so not even a total may move. Changes must leave every row of B
// as it was. Then the same reads are made with B open, and every one must be
// caught, which shows the check can see a leak.
func TestWorkspaceLeaks(t *testing.T) {
	e := startLeak(t)

	// Every route and tool has a case. A new one fails here until it does.
	for _, r := range e.routes {
		if !strings.Contains(r, " /api/") {
			continue
		}
		if len(wsReads[r]) == 0 && len(wsWrites[r]) == 0 && wsNoCase[r] == "" {
			t.Errorf("route %q has no workspace leak case: add one to wsReads or wsWrites", r)
		}
	}
	for _, tool := range mcpserver.Describe() {
		if len(wsTools[tool.Name]) == 0 {
			t.Errorf("MCP tool %q has no workspace leak case: add one to wsTools", tool.Name)
		}
	}
	if t.Failed() {
		t.FailNow()
	}

	// First sign-in of members with registration closed.
	for _, p := range []*person{e.ann, e.both} {
		body := e.want(200, "first sign-in of "+p.email)(e.signIn(p))
		if !strings.Contains(body, `"is_admin":false`) {
			t.Errorf("%s: a member's first sign-in must not make an admin: %s", p.email, body)
		}
	}

	e.seedWorkspace(e.keyA, "akey-1", "alpha", 3)
	keyed := func(c caller) *http.Client {
		return &http.Client{Transport: &keyTransport{e: e.wsEnv, token: c.bearer, readOnly: c.readOnly}}
	}
	toolClients := map[string]*http.Client{}
	for _, c := range []caller{e.keyA, e.keyB, e.readA} {
		toolClients[c.bearer] = keyed(c)
	}
	readers := []caller{
		{name: "get", client: e.ann.client},
		{name: "both", client: e.both.client, workspace: "team-a"},
		{name: "key", client: keyed(e.keyA)},
		{name: "read-only", client: keyed(e.readA), readOnly: true},
	}

	read := func(c caller) map[string]string {
		out := map[string]string{}
		for _, paths := range wsReads {
			for _, p := range paths {
				code, body := e.do(c, "GET", p, "")
				if p == "/api/me" {
					// Somebody in both workspaces is told both names; which one is
					// open is what counts.
					var me struct {
						Workspace json.RawMessage `json:"workspace"`
					}
					_ = json.Unmarshal([]byte(body), &me)
					body = string(me.Workspace)
				}
				out["GET "+p] = fmt.Sprintf("%d %s", code, timestamps.ReplaceAllString(body, "T"))
			}
		}
		return out
	}
	tools := func(c caller, write bool) map[string]string {
		cl := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "1"}, nil)
		cs, err := cl.Connect(e.ctx, &mcp.StreamableClientTransport{Endpoint: e.origin + "/mcp",
			HTTPClient: toolClients[c.bearer]}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer cs.Close()
		out := map[string]string{}
		for _, tool := range mcpserver.Describe() {
			if tool.Write != write {
				continue
			}
			for _, call := range wsTools[tool.Name] {
				var args map[string]any
				if err := json.Unmarshal([]byte(call.args), &args); err != nil {
					t.Fatal(err)
				}
				res, err := cs.CallTool(e.ctx, &mcp.CallToolParams{Name: tool.Name, Arguments: args})
				name := "tool " + tool.Name + " " + call.args
				if err != nil {
					out[name] = "ERROR " + err.Error()
					continue
				}
				b, _ := json.Marshal(res)
				status := "ok "
				if res.IsError {
					status = "ERROR "
				}
				out[name] = status + apiToken.ReplaceAllString(timestamps.ReplaceAllString(string(b), "T"), "")
			}
		}
		return out
	}

	before := map[string]map[string]string{}
	for _, c := range readers {
		before[c.name] = read(c)
	}
	toolsBefore := tools(e.keyA, false)
	for name, got := range before["get"] {
		if !strings.Contains(name, marker) && !strings.HasPrefix(got, "200 ") {
			t.Errorf("%s = %.200s; want 200, or it proves nothing", name, got)
		}
	}
	for tool, calls := range wsTools {
		for _, call := range calls {
			got, ran := toolsBefore["tool "+tool+" "+call.args]
			if ran && call.ok && strings.HasPrefix(got, "ERROR") {
				t.Errorf("tool %s %s = %.300s; want it to work", tool, call.args, got)
			}
		}
	}

	e.seedWorkspace(e.keyB, marker+"-1", marker, 977)

	// Reads.
	compare := func(who string, before, after map[string]string) {
		t.Helper()
		for name, was := range before {
			now := after[name]
			if now != was {
				t.Errorf("%s: %s changed when workspace B was filled:\n  before %.400s\n  after  %.400s", who, name, was, now)
			}
			// The caller's own words may come back in an error.
			if !strings.Contains(name, marker) && strings.Contains(strings.ToLower(now), marker) {
				t.Errorf("%s: %s shows workspace B: %.400s", who, name, now)
			}
		}
	}
	for _, c := range readers {
		compare(c.name, before[c.name], read(c))
	}
	compare("key (MCP)", toolsBefore, tools(e.keyA, false))
	compare("read-only key (MCP)", toolsBefore, tools(e.readA, false))

	// The control: with B open, every read must be caught.
	var blind []string
	control := func(before, after map[string]string) {
		for name, was := range before {
			if after[name] == was && name != "tool list_reports {}" {
				blind = append(blind, name)
			}
		}
	}
	control(before["both"], read(caller{name: "control", client: e.both.client, workspace: "team-b"}))
	control(toolsBefore, tools(e.keyB, false))
	if len(blind) > 0 {
		sort.Strings(blind)
		t.Errorf("the check cannot see a leak in:\n  %s", strings.Join(blind, "\n  "))
	}

	// Changes.
	var campaignB int64
	if err := e.pool.QueryRow(e.ctx, `SELECT c.id FROM campaigns c JOIN workspaces w ON w.owner_id = c.user_id
		WHERE w.external_id = 'team-b' AND c.slug = 'spring'`).Scan(&campaignB); err != nil {
		t.Fatal(err)
	}
	rowsB := e.snapshot("team-b")
	unchanged := func(what string) {
		t.Helper()
		if now := e.snapshot("team-b"); now != rowsB {
			t.Fatalf("%s changed workspace B", what)
		}
	}
	made := 0
	for _, c := range readers {
		for route, writes := range wsWrites {
			method, _, _ := strings.Cut(route, " ")
			for _, wr := range writes {
				fill := strings.NewReplacer("$P", c.name, "$BCAMPAIGN", fmt.Sprint(campaignB))
				want := wr.want
				if c.readOnly {
					want = 403
				}
				path := fill.Replace(wr.path)
				code, body := e.do(c, method, path, fill.Replace(wr.body))
				if code != want {
					t.Errorf("%s: %s %s %s = %d %.300s; want %d", c.name, method, path, wr.body, code, body, want)
				}
				if code < 300 && strings.Contains(strings.ToLower(body), marker) {
					t.Errorf("%s: %s %s shows workspace B: %.300s", c.name, method, path, body)
				}
				unchanged(c.name + ": " + method + " " + path)
				made++
			}
		}
	}
	for name, got := range tools(e.keyA, true) {
		for _, call := range wsTools[strings.Fields(name)[1]] {
			if strings.HasSuffix(name, " "+call.args) && call.ok == strings.HasPrefix(got, "ERROR") {
				t.Errorf("%s = %.300s; want ok=%t", name, got, call.ok)
			}
		}
		made++
	}
	unchanged("an MCP write tool")
	// One person, the same Idempotency-Key and body in both workspaces.
	var keys [2]string
	for i, ws := range []string{"team-a", "team-b"} {
		body := e.want(201, "create in "+ws)(e.do(caller{client: e.both.client, workspace: ws}, "POST", "/api/links",
			`{"destination_url":"https://example.com/idem"}`, "Idempotency-Key", "person-key"))
		var l struct{ Key string }
		_ = json.Unmarshal([]byte(body), &l)
		keys[i] = l.Key
	}
	if keys[0] == "" || keys[0] == keys[1] {
		t.Errorf("the same Idempotency-Key in two workspaces answered with links %v; want two different ones", keys)
	}

	reads, calls := 0, 0
	for _, p := range wsReads {
		reads += len(p)
	}
	for _, c := range wsTools {
		calls += len(c)
	}
	if t.Failed() {
		return
	}
	t.Logf("%d reads by %d callers, %d changes, %d MCP calls over %d tools; the control caught every read", reads, len(readers), made, calls, len(wsTools))
}

// TestWorkspaceAccess checks who reaches which workspace, by session and key.
func TestWorkspaceAccess(t *testing.T) {
	e := startLeak(t)
	e.want(403, "first sign-in of somebody in no workspace, registration closed")(e.signIn(e.nobody))
	e.want(200, "sign-in")(e.signIn(e.ann))
	e.want(200, "sign-in")(e.signIn(e.both))
	ann, both := caller{client: e.ann.client}, caller{client: e.both.client}

	for _, c := range []struct {
		what   string
		who    caller
		method string
		path   string
		status int
		code   string
	}{
		{"one workspace, none named", ann, "GET", "/api/links", 200, ""},
		{"another's workspace by header", caller{client: e.ann.client, workspace: "team-b"}, "GET", "/api/links", 404, "workspace_not_found"},
		{"another's workspace by address", ann, "GET", "/api/links?workspace=team-b", 404, "workspace_not_found"},
		{"another's events", ann, "GET", "/api/events?workspace=team-b", 404, "workspace_not_found"},
		{"several workspaces, none named", both, "GET", "/api/links", 409, "workspace_required"},
		{"two names", caller{client: e.both.client, workspace: "team-a"}, "GET", "/api/links?workspace=team-b", 400, "invalid_workspace"},
		{"an empty name", both, "GET", "/api/links?workspace=", 400, "invalid_workspace"},
		{"by address", both, "GET", "/api/links?workspace=team-b", 200, ""},
		{"key naming another workspace", caller{bearer: e.keyA.bearer, workspace: "team-b"}, "GET", "/api/links", 403, "workspace_mismatch"},
		{"key naming another workspace by address", caller{bearer: e.keyA.bearer}, "GET", "/api/links?workspace=team-b", 403, "workspace_mismatch"},
		{"member making a key", ann, "POST", "/account/api-tokens", 403, "workspace_keys_are_provisioned"},
		{"key on an admin route", e.keyA, "GET", "/admin/users", 403, "api_token_not_permitted"},
	} {
		code, body := e.do(c.who, c.method, c.path, "")
		if code != c.status || !strings.Contains(body, c.code) {
			t.Errorf("%s: %s %s = %d %.200s; want %d %s", c.what, c.method, c.path, code, body, c.status, c.code)
		}
	}
	body := e.want(200, "/api/me with a key")(e.do(caller{bearer: e.keyA.bearer}, "GET", "/api/me", ""))
	if !strings.Contains(body, `"email":""`) || !strings.Contains(body, `"workspace":{"id":"team-a"`) || strings.Contains(body, "workspaces") {
		t.Errorf("/api/me with a key = %s", body)
	}

	// A person's own token, from before workspaces, is refused.
	var annID int64
	if err := e.pool.QueryRow(e.ctx, `SELECT id FROM users WHERE email = 'ann@example.com'`).Scan(&annID); err != nil {
		t.Fatal(err)
	}
	_, personal, err := auth.NewStore(e.pool).CreateAPIToken(e.ctx, auth.NewAPIToken{UserID: annID, Name: "old"}, nil, audit.Entry{})
	if err != nil {
		t.Fatal(err)
	}
	e.want(401, "a person's own token")(e.do(caller{bearer: personal}, "GET", "/api/links", ""))

	// The change is recorded for the workspace, by the person.
	e.want(201, "create")(e.do(ann, "POST", "/api/links", `{"destination_url":"https://example.com/audit","key":"audit-1"}`))
	e.want(200, "purge")(e.do(ann, "DELETE", "/api/links/audit-1?purge=true", ""))
	for _, action := range []string{"link.created", "link.purged"} {
		var actor int64
		var ws string
		if err := e.pool.QueryRow(e.ctx, `SELECT a.actor_id, w.external_id FROM audit_log a JOIN workspaces w ON w.owner_id = a.user_id
			WHERE a.action = $1`, action).Scan(&actor, &ws); err != nil || actor != annID || ws != "team-a" {
			t.Errorf("audit %s: actor %d workspace %q (%v); want %d team-a", action, actor, ws, err, annID)
		}
	}

	// Removed from the only workspace: the very next request is refused, the
	// account stays, and the links stay.
	e.want(201, "create")(e.do(ann, "POST", "/api/links", `{"destination_url":"https://example.com/stays","key":"stays-1"}`))
	e.want(200, "remove ann")(e.prov("PUT", "/team-a/members", `{"revision":2,"subjects":["`+e.both.subject+`"]}`))
	if code, body := e.do(ann, "GET", "/api/links", ""); code != 403 || !strings.Contains(body, "no_workspace") {
		t.Errorf("a removed member's next request = %d %s; want 403 no_workspace", code, body)
	}
	if body := e.want(200, "/api/me without a workspace")(e.do(ann, "GET", "/api/me", "")); !strings.Contains(body, `"workspaces":[]`) {
		t.Errorf("/api/me without a workspace = %s", body)
	}
	e.want(200, "the link a removed member made")(e.do(caller{bearer: e.keyA.bearer}, "GET", "/api/links/stays-1", ""))
}

// stream is an open /api/events connection.
type stream struct {
	name string
	got  chan string // event data; closed when the server ends the stream
}

func (e *wsEnv) open(c caller) *stream {
	e.t.Helper()
	resp, err := c.http().Do(e.request(c, "GET", "/api/events", ""))
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != 200 {
		e.t.Fatalf("%s: /api/events = %d", c.name, resp.StatusCode)
	}
	s := &stream{name: c.name, got: make(chan string, 64)}
	go func() {
		defer close(s.got)
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			if d, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
				s.got <- d
			}
		}
	}()
	return s
}

// next returns the next event's data, or "" with ok false when the stream ended.
func (s *stream) next(t *testing.T) (string, bool) {
	t.Helper()
	select {
	case d, ok := <-s.got:
		return d, ok
	case <-time.After(10 * time.Second):
		t.Fatalf("%s: nothing on the stream in 10s", s.name)
		return "", false
	}
}

// TestWorkspaceEvents checks that live events stay in their workspace, and that
// a stream ends when its access does.
func TestWorkspaceEvents(t *testing.T) {
	e := startLeak(t)
	e.want(200, "sign-in")(e.signIn(e.ann))
	e.want(200, "sign-in")(e.signIn(e.both))
	key := caller{name: "key", bearer: e.keyA.bearer}
	annC := caller{name: "ann", client: &http.Client{Jar: e.ann.client.Jar}}
	bothA := caller{name: "both on A", client: &http.Client{Jar: e.both.client.Jar}, workspace: "team-a"}
	bothB := caller{name: "both on B", client: bothA.client, workspace: "team-b"}
	streamsA := []*stream{e.open(annC), e.open(bothA), e.open(key)}
	streamB := e.open(bothB)

	// A stream says it is connected just before it subscribes, so wait until each
	// has shown one event before counting on any.
	ready := func(c caller, prefix string, ss ...*stream) {
		t.Helper()
		for _, s := range ss {
			for i := 0; ; i++ {
				e.want(201, "warm up")(e.do(c, "POST", "/api/links", fmt.Sprintf(`{"destination_url":"https://example.com/warm/%s/%s/%d"}`, prefix, strings.ReplaceAll(s.name, " ", ""), i)))
				select {
				case <-s.got:
				case <-time.After(100 * time.Millisecond):
					if i < 50 {
						continue
					}
					t.Fatalf("%s never received an event", s.name)
				}
				break
			}
		}
	}
	ready(e.keyA, "a", streamsA...)
	ready(e.keyB, marker, streamB)

	create := func(c caller, dest string) {
		t.Helper()
		e.want(201, "create")(e.do(c, "POST", "/api/links", `{"destination_url":"https://example.com/`+dest+`"}`))
	}
	// expect skips warm-up events and fails on anything of the other workspace.
	expect := func(s *stream, dest, never string) {
		t.Helper()
		for {
			d, ok := s.next(t)
			if !ok {
				t.Fatalf("%s: the stream ended", s.name)
			}
			if strings.Contains(d, never) {
				t.Fatalf("%s: received the other workspace's event: %s", s.name, d)
			}
			if strings.Contains(d, "example.com/"+dest) {
				return
			}
		}
	}
	create(e.keyB, marker+"-secret")
	create(e.keyA, "after")
	for _, s := range streamsA {
		expect(s, "after", marker)
	}
	expect(streamB, marker+"-secret", "example.com/after")

	ended := func(s *stream, never, why string) {
		t.Helper()
		for {
			d, ok := s.next(t)
			if !ok {
				return
			}
			if strings.Contains(d, never) {
				t.Fatalf("%s: received an event after %s", s.name, why)
			}
		}
	}
	// Remove ann. Her stream ends; the others go on.
	e.want(200, "remove ann")(e.prov("PUT", "/team-a/members", `{"revision":2,"subjects":["`+e.both.subject+`"]}`))
	create(e.keyA, "too-late/1")
	ended(streamsA[0], "too-late/1", "removal")
	expect(streamsA[1], "too-late/1", marker)
	// Replace the key. The stream of the old one ends.
	next := newKey()
	e.want(200, "replace key")(e.prov("PUT", "/team-a/key", `{"secret":"`+next+`"}`))
	create(caller{bearer: next}, "too-late/2")
	ended(streamsA[2], "too-late/2", "its key was replaced")
	// Suspend. Every stream of the workspace ends.
	e.want(200, "suspend")(e.prov("PUT", "/team-a/state", `{"revision":3,"state":"suspended","links":"keep"}`))
	ended(streamsA[1], "too-late/3", "suspension")
}
