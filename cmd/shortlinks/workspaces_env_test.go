package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kolonnade/Portiko/provider"
	"github.com/descope/virtualwebauthn"
	"github.com/go-webauthn/webauthn/protocol"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/brennanMKE/ShortLinks/internal/audit"
	"github.com/brennanMKE/ShortLinks/internal/auth"
	"github.com/brennanMKE/ShortLinks/internal/config"
	"github.com/brennanMKE/ShortLinks/internal/db"
	"github.com/brennanMKE/ShortLinks/internal/idp"
)

const (
	provToken  = "provisioning-token-for-tests"
	wsProvider = "portiko_ws_cmd" // schema of the stand-alone provider
)

// wsEnv is the production server with workspaces on, over the test database.
type wsEnv struct {
	t      *testing.T
	ctx    context.Context
	pool   *pgxpool.Pool
	dsn    string
	cfg    *config.Config
	origin string
	routes []string
	issuer string
	rp     virtualwebauthn.RelyingParty
}

// person is somebody with an account and passkey at the provider.
type person struct {
	subject, email string
	authn          virtualwebauthn.Authenticator
	cred           virtualwebauthn.Credential
	client         *http.Client
}

func newKey() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return auth.APITokenPrefix + base64.RawURLEncoding.EncodeToString(b)
}

// startWorkspaces boots the server in external mode. With people, a real
// provider runs on its own origin and holds an account for each email, while
// ShortLinks has never heard of any of them and has registration closed.
//
// Unlike the other database tests these fail without a database: a skipped leak
// test must not look like a passing one. Use -short to leave them out.
func startWorkspaces(t *testing.T, emails ...string) (*wsEnv, []*person) {
	t.Helper()
	if testing.Short() {
		t.Skip("-short")
	}
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Fatal("TEST_DATABASE_URL is not set: the workspace tests need a database (or run with -short)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	pool, err := db.Connect(ctx, dsn)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	reset := func() {
		c := context.WithoutCancel(ctx)
		for _, q := range []string{
			`DROP SCHEMA IF EXISTS ` + wsProvider + ` CASCADE`,
			`TRUNCATE purged_keys, rp_sessions, idempotency_keys, workspaces, webauthn_challenges, pending_registrations, sessions, passkey_credentials, audit_log, clicks, links, campaigns, api_tokens, users RESTART IDENTITY CASCADE`,
			`UPDATE settings SET value = 'false' WHERE key = 'registrations_enabled'`,
			`UPDATE settings SET value = 'default' WHERE key = 'home_mode'`,
		} {
			if _, err := pool.Exec(c, q); err != nil {
				t.Errorf("reset: %v", err)
			}
		}
	}
	reset()
	t.Cleanup(reset)
	t.Cleanup(cancel)

	slSrv := httptest.NewUnstartedServer(nil)
	e := &wsEnv{t: t, ctx: ctx, pool: pool, dsn: dsn, origin: "http://" + slSrv.Listener.Addr().String(), issuer: "http://127.0.0.1:1"}
	var people []*person
	if len(emails) > 0 {
		people = e.startProvider(emails)
	}
	e.cfg = &config.Config{
		BaseURL: e.origin, DatabaseURL: dsn, SessionSecret: "test-secret-test-secret-test-secret-1", AdminEmail: "root@example.com",
		CacheMaxCost: 1000, CacheTTLSeconds: 300, DefaultTimezone: "UTC", RedirectRatePerMin: 100000, RedirectMissRatePerMin: 100000,
		PortikoIssuer: e.issuer, PortikoClientID: "go-ws", PortikoClientSecret: "external-secret-0123456789",
		PortikoCryptoKey:  [32]byte{4, 4, 4, 4, 2},
		WorkspacesEnabled: true, WorkspacesProvisioningHashes: [][32]byte{sha256.Sum256([]byte("old-token")), sha256.Sum256([]byte(provToken))},
	}
	h, routes, closeFn, err := newPostgresHandler(ctx, e.cfg, pool)
	if err != nil {
		t.Fatalf("newPostgresHandler: %v", err)
	}
	t.Cleanup(closeFn)
	e.routes = routes
	slSrv.Config.Handler = h
	slSrv.Start()
	t.Cleanup(slSrv.Close)
	return e, people
}

func (e *wsEnv) startProvider(emails []string) []*person {
	t, ctx := e.t, e.ctx
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err := e.pool.Exec(ctx, `CREATE SCHEMA `+wsProvider)
	must(err)
	sep := "?"
	if strings.Contains(e.dsn, "?") {
		sep = "&"
	}
	provDB := e.dsn + sep + "search_path=" + wsProvider
	_, err = provider.Migrate(ctx, provDB)
	must(err)
	srv := httptest.NewUnstartedServer(nil)
	e.issuer = "http://localhost:" + strings.Split(srv.Listener.Addr().String(), ":")[1]
	e.rp = virtualwebauthn.RelyingParty{ID: "localhost", Name: "Accounts", Origin: e.issuer}

	// Accounts with real passkeys: registered as ShortLinks users, copied to the
	// provider by the importer, then deleted here.
	seedCfg := &config.Config{BaseURL: e.issuer, DatabaseURL: e.dsn, WebAuthnRPID: "localhost", WebAuthnRPOrigin: e.issuer,
		PortikoEnabled: true, PortikoDatabaseURL: provDB, PortikoClientSecret: "0123456789abcdef0123"}
	_, err = e.pool.Exec(ctx, `UPDATE settings SET value = 'true' WHERE key = 'registrations_enabled'`)
	must(err)
	wa, err := auth.NewWebAuthn(seedCfg)
	must(err)
	reg := auth.NewRegistrationService(auth.NewStore(e.pool), wa, auth.NoOpMailer{}, nil, seedCfg)
	var people []*person
	for _, email := range emails {
		must(reg.StartRegistration(ctx, email, ""))
		var token string
		must(e.pool.QueryRow(ctx, `SELECT token FROM pending_registrations WHERE email = $1`, email).Scan(&token))
		creation, err := reg.VerifyRegistration(ctx, token)
		must(err)
		p := &person{email: email, cred: virtualwebauthn.NewCredential(virtualwebauthn.KeyTypeEC2),
			authn: virtualwebauthn.NewAuthenticatorWithOptions(virtualwebauthn.AuthenticatorOptions{
				UserHandle: []byte(creation.Response.User.ID.(protocol.URLEncodedBase64)), BackupEligible: true, BackupState: true})}
		raw, _ := json.Marshal(creation)
		opts, err := virtualwebauthn.ParseAttestationOptions(string(raw))
		must(err)
		body := virtualwebauthn.CreateAttestationResponse(e.rp, p.authn, p.cred, *opts)
		_, err = reg.FinishRegistration(ctx, token, "k", "", httptest.NewRequest("POST", "/", strings.NewReader(body)))
		must(err)
		p.authn.AddCredential(p.cred)
		people = append(people, p)
	}
	rep, err := idp.Import(ctx, seedCfg, e.pool, false)
	if err != nil || rep.CredentialsImported != len(emails) {
		t.Fatalf("seeding the provider: %+v, %v", rep, err)
	}
	for _, p := range people {
		must(e.pool.QueryRow(ctx, `SELECT subject FROM users WHERE email = $1`, p.email).Scan(&p.subject))
	}
	_, err = e.pool.Exec(ctx, `TRUNCATE webauthn_challenges, pending_registrations, sessions, passkey_credentials, audit_log, users RESTART IDENTITY CASCADE`)
	must(err)
	_, err = e.pool.Exec(ctx, `UPDATE settings SET value = 'false' WHERE key = 'registrations_enabled'`)
	must(err)

	prov, err := provider.New(ctx, &provider.Config{
		Issuer: e.issuer, DatabaseURL: provDB, ServiceName: "Accounts", WebAuthnRPID: "localhost",
		WebAuthnRPOrigins: []string{e.issuer}, CryptoKey: [32]byte{3, 3, 3}, DevInsecure: true,
	}, provider.Options{})
	must(err)
	must(prov.RegisterClient(ctx, provider.Client{
		ID: "go-ws", Secret: "external-secret-0123456789", Audience: e.origin, FirstParty: true,
		RedirectURIs: []string{e.origin + "/auth/portiko/callback"},
		Scopes:       []string{"openid", "profile", "email", "offline_access"},
	}))
	srv.Config.Handler = prov.Handler()
	srv.Start()
	t.Cleanup(func() { srv.Close(); prov.Close() })
	return people
}

// signIn drives the person's browser through the provider's passkey page and
// back to ShortLinks, and returns how that ended.
func (e *wsEnv) signIn(p *person) (int, string) {
	t := e.t
	t.Helper()
	jar, _ := cookiejar.New(nil)
	p.client = &http.Client{Jar: jar, Timeout: 20 * time.Second}
	do := func(method, target, body string) (int, string, *url.URL) {
		t.Helper()
		req, _ := http.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, err := p.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), resp.Request.URL
	}
	var reqID string
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(25 * time.Millisecond) {
		// The relying party binds in the background.
		_, _, at := do("GET", e.origin+"/auth/portiko/login?return_to=/api/me", "")
		if reqID = at.Query().Get("authRequestID"); reqID != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("sign-in did not reach the provider: %s", at)
		}
	}
	_, raw, _ := do("GET", e.issuer+"/accounts/v1/login/start", "")
	opts, err := virtualwebauthn.ParseAssertionOptions(raw)
	if err != nil {
		t.Fatalf("assertion options: %s", raw)
	}
	code, body, _ := do("POST", e.issuer+"/accounts/v1/login/finish?authRequestID="+url.QueryEscape(reqID),
		virtualwebauthn.CreateAssertionResponse(e.rp, p.authn, p.cred, *opts))
	var out struct{ Redirect string }
	if err := json.Unmarshal([]byte(body), &out); err != nil || out.Redirect == "" {
		t.Fatalf("provider sign-in: %d %s", code, body)
	}
	if !strings.HasPrefix(out.Redirect, "http") {
		out.Redirect = e.issuer + out.Redirect
	}
	code, body, _ = do("GET", out.Redirect, "")
	return code, body
}

// caller is one way of making requests.
type caller struct {
	name      string
	client    *http.Client // a signed-in browser, or nil
	bearer    string
	workspace string // named in the X-Workspace header
	readOnly  bool
}

func (e *wsEnv) request(c caller, method, path, body string) *http.Request {
	req, err := http.NewRequestWithContext(e.ctx, method, e.origin+path, strings.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+c.bearer)
	}
	if c.workspace != "" {
		req.Header.Set("X-Workspace", c.workspace)
	}
	return req
}

// keyTransport sends a workspace's API key. The server allows a key 60 requests
// at once and then 10 a second; rather than wait, it goes on with a new key of
// the same workspace.
type keyTransport struct {
	e        *wsEnv
	mu       sync.Mutex
	token    string
	readOnly bool
}

func (k *keyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
	}
	for {
		r2 := r.Clone(r.Context())
		r2.Body = io.NopCloser(bytes.NewReader(body))
		r2.Header.Set("Authorization", "Bearer "+k.token)
		resp, err := http.DefaultTransport.RoundTrip(r2)
		if err != nil || resp.StatusCode != http.StatusTooManyRequests {
			return resp, err
		}
		resp.Body.Close()
		var owner int64
		if err := k.e.pool.QueryRow(k.e.ctx, `SELECT user_id FROM api_tokens WHERE token_hash = $1`, auth.HashAPIToken(k.token)).Scan(&owner); err != nil {
			return nil, err
		}
		_, k.token, err = auth.NewStore(k.e.pool).CreateAPIToken(k.e.ctx,
			auth.NewAPIToken{UserID: owner, Name: newKey(), ReadOnly: k.readOnly}, nil, audit.Entry{})
		if err != nil {
			return nil, err
		}
	}
}

func (c caller) http() *http.Client {
	if c.client != nil {
		return c.client
	}
	return http.DefaultClient
}

// do returns the status and the body as text; a zip is unpacked, so what is in
// it can be searched.
func (e *wsEnv) do(c caller, method, path, body string, header ...string) (int, string) {
	e.t.Helper()
	req := e.request(c, method, path, body)
	if key, ok := strings.CutSuffix(path, "?purge=true"); ok {
		req.Header.Set("X-Confirm-Purge", key[strings.LastIndex(key, "/")+1:])
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := c.http().Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if strings.HasPrefix(string(b), "PK\x03\x04") {
		z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
		if err != nil {
			e.t.Fatal(err)
		}
		var out strings.Builder
		for _, f := range z.File {
			out.WriteString("FILE " + f.Name + "\n")
			r, err := f.Open()
			if err != nil {
				e.t.Fatal(err)
			}
			_, _ = io.Copy(&out, r)
			r.Close()
		}
		return resp.StatusCode, out.String()
	}
	return resp.StatusCode, string(b)
}

// prov makes one provisioning call.
func (e *wsEnv) prov(method, path, body string) (int, string) {
	e.t.Helper()
	return e.do(caller{bearer: provToken}, method, "/provisioning/v1/workspaces"+path, body)
}

// want fails unless a call answered status.
func (e *wsEnv) want(status int, what string) func(int, string) string {
	e.t.Helper()
	return func(got int, body string) string {
		e.t.Helper()
		if got != status {
			e.t.Fatalf("%s = %d %s; want %d", what, got, body, status)
		}
		return body
	}
}

func testServer(t *testing.T, h http.Handler) string {
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}

// bound waits until the server at origin has reached the provider; before that
// every signed-in route answers 503.
func (e *wsEnv) bound(origin string) {
	e.t.Helper()
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		resp, err := http.Get(origin + "/api/me")
		if err != nil {
			e.t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized {
			return
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("sign-in is still not available: %d", resp.StatusCode)
		}
	}
}
