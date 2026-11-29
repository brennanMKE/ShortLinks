package idp

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/descope/virtualwebauthn"
	jose "github.com/go-jose/go-jose/v4"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Kolonnade/Portiko/profile"
	"github.com/Kolonnade/Portiko/protocol"
	"github.com/Kolonnade/Portiko/provider"
	"github.com/Kolonnade/Portiko/rp/session"
	"github.com/Kolonnade/Portiko/verify"

	"github.com/brennanMKE/ShortLinks/internal/auth"
	"github.com/brennanMKE/ShortLinks/internal/config"
	"github.com/brennanMKE/ShortLinks/internal/db"
	"github.com/brennanMKE/ShortLinks/internal/handlers"
	"github.com/brennanMKE/ShortLinks/internal/middleware"
)

// extSchema is the Postgres schema the stand-alone provider of these tests
// lives in, apart from ShortLinks' own tables and from the embedded provider's
// "portiko" schema.
const extSchema = "portiko_ext"

const extClientID = "sl-external"

func extReset(ctx context.Context, pool *pgxpool.Pool) {
	_, _ = pool.Exec(ctx, `DROP SCHEMA IF EXISTS `+extSchema+` CASCADE`)
	portalReset(ctx, pool)
}

func extDatabaseURL(dsn string) string {
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	return dsn + sep + "search_path=" + extSchema
}

// extProvider is a real Portiko provider on its own origin, "localhost", while
// ShortLinks under test listens on 127.0.0.1: two origins, two cookie scopes,
// as in production.
type extProvider struct {
	p      *provider.Provider
	srv    *httptest.Server
	origin string
	rp     virtualwebauthn.RelyingParty
}

// startExtProvider serves a provider on ln (a localhost listener). It registers
// ShortLinks at slOrigin as client extClientID, the way the provider's operator
// would.
func startExtProvider(t *testing.T, ctx context.Context, dsn string, ln net.Listener, slOrigin string) *extProvider {
	t.Helper()
	dbURL := extDatabaseURL(dsn)
	if err := ensureSchema(ctx, dbURL); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Migrate(ctx, dbURL); err != nil {
		t.Fatal(err)
	}
	origin := fmt.Sprintf("http://localhost:%d", ln.Addr().(*net.TCPAddr).Port)
	p, err := provider.New(ctx, &provider.Config{
		Issuer: origin, DatabaseURL: dbURL, ServiceName: "Accounts",
		WebAuthnRPID: "localhost", WebAuthnRPOrigins: []string{origin},
		CryptoKey: [32]byte{7, 7, 7, 1}, DevInsecure: true,
	}, provider.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.RegisterClient(ctx, provider.Client{
		ID: extClientID, Secret: "external-secret-0123456789", Audience: slOrigin, DisplayName: "ShortLinks",
		RedirectURIs:           []string{slOrigin + "/auth/portiko/callback"},
		PostLogoutRedirectURIs: []string{slOrigin + "/"},
		BackchannelLogoutURI:   slOrigin + "/auth/portiko/backchannel",
		EventsURI:              slOrigin + "/auth/portiko/events",
		Scopes:                 []string{"openid", "profile", "email", "offline_access"},
		FirstParty:             true,
	}); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(p.Handler())
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	t.Cleanup(func() { srv.Close(); p.Close() })
	return &extProvider{p: p, srv: srv, origin: origin,
		rp: virtualwebauthn.RelyingParty{ID: "localhost", Name: "Accounts", Origin: origin}}
}

// extShortLinks boots ShortLinks in external mode on slSrv, the way main wires
// it: Portiko guards, the Portal's routes, /id answering 404.
func extShortLinks(t *testing.T, ctx context.Context, dsn string, pool *pgxpool.Pool, slSrv *httptest.Server, slOrigin, issuer string, wrap func(http.Handler) http.Handler) (*Portal, *config.Config) {
	t.Helper()
	cfg := &config.Config{
		BaseURL: slOrigin, DatabaseURL: dsn, AdminEmail: "alice@example.com",
		PortikoIssuer: issuer, PortikoClientID: extClientID, PortikoClientSecret: "external-secret-0123456789",
		PortikoCryptoKey: [32]byte{9, 8, 7, 6, 5, 4, 3, 2, 1},
	}
	portal := NewPortal(cfg, pool)
	portal.backoffStart = 50 * time.Millisecond
	store := auth.NewStore(pool)
	requireAPI := middleware.RequireGuardOrAPIToken(portal.RequireSession, store, middleware.DefaultAPITokenLimits())
	requireAdmin := func(next http.Handler) http.Handler {
		return portal.RequireSession(middleware.RequireAdmin(next))
	}
	mux := http.NewServeMux()
	mux.Handle("GET /api/me", requireAPI(http.HandlerFunc(handlers.NewMeHandler(cfg.BaseURL).Me)))
	mux.Handle("GET /admin/ping", requireAdmin(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("pong")) })))
	mux.HandleFunc("GET /auth/login/start", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("old")) })
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	// A catch-all like the SPA's: without the /id guard, /id would answer 200 here.
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("spa")) })
	bindCtx, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	h, closeFn, err := MountPortal(bindCtx, cfg, pool, mux, portal)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeFn)
	if wrap != nil {
		h = wrap(h)
	}
	slSrv.Config.Handler = h
	slSrv.Start()
	t.Cleanup(slSrv.Close)
	return portal, cfg
}

func waitFor(t *testing.T, what string, within time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func newBrowser() *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{Jar: jar, Timeout: 15 * time.Second}
}

func noFollowBrowser() *http.Client {
	c := newBrowser()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c
}

// TestExternalPortikoSignIn is the #0194 acceptance test: ShortLinks in
// external mode against a real Portiko provider on a different origin. It runs
// the passkey sign-in with a virtual authenticator, then the logout paths
// (RP-initiated logout, sign out everywhere, and a back-channel logout and a
// profile event pushed by the provider), and shows tokens signed by any other
// key are refused.
func TestExternalPortikoSignIn(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping live DB integration test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	pool, err := db.Connect(ctx, dsn)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	// Cleanups run last-in first-out: servers and the bind goroutine's context
	// go first, then the reset, and the pool closes last, so nothing running in
	// the background ever touches a closed pool.
	t.Cleanup(pool.Close)
	extReset(ctx, pool)
	t.Cleanup(func() { extReset(context.WithoutCancel(ctx), pool) })
	t.Cleanup(cancel)

	provLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	slSrv := httptest.NewUnstartedServer(nil)
	slOrigin := "http://" + slSrv.Listener.Addr().String() // 127.0.0.1:port

	// The provider's account for alice: seeded the way #0131's import does, from
	// a real ShortLinks passkey registration, so a real virtual authenticator
	// can sign in. The registration's relying party is the provider's origin.
	provOrigin := fmt.Sprintf("http://localhost:%d", provLn.Addr().(*net.TCPAddr).Port)
	seedCfg := &config.Config{
		BaseURL: provOrigin, DatabaseURL: dsn, WebAuthnRPID: "localhost", WebAuthnRPOrigin: provOrigin,
		PortikoEnabled: true, PortikoDatabaseURL: extDatabaseURL(dsn),
		PortikoClientSecret: "0123456789abcdef0123",
	}
	if _, err := pool.Exec(ctx, `INSERT INTO settings (key, value, updated_at) VALUES ('registrations_enabled', 'true', now())
		ON CONFLICT (key) DO UPDATE SET value = 'true'`); err != nil {
		t.Fatal(err)
	}
	wa, err := auth.NewWebAuthn(seedCfg)
	if err != nil {
		t.Fatal(err)
	}
	reg := auth.NewRegistrationService(auth.NewStore(pool), wa, auth.NoOpMailer{}, nil, seedCfg)
	vrp := virtualwebauthn.RelyingParty{ID: "localhost", Name: "Accounts", Origin: provOrigin}
	alice := registerUser(t, ctx, reg, pool, vrp, "alice@example.com")
	if rep, err := Import(ctx, seedCfg, pool, false); err != nil || rep.CredentialsImported != 1 {
		t.Fatalf("seeding the provider: %+v, %v", rep, err)
	}
	// ShortLinks has never seen the provider's subject: the first sign-in must
	// link it by verified email.
	if _, err := pool.Exec(ctx, `UPDATE users SET subject = NULL`); err != nil {
		t.Fatal(err)
	}

	prov := startExtProvider(t, ctx, dsn, provLn, slOrigin)
	// Record the logout token the real provider delivers, as a control for the
	// forged ones below.
	var capMu sync.Mutex
	var realLogoutToken string
	tap := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/auth/portiko/backchannel" {
				body, _ := io.ReadAll(r.Body)
				r.Body = io.NopCloser(strings.NewReader(string(body)))
				if v, err := url.ParseQuery(string(body)); err == nil && v.Get("logout_token") != "" {
					capMu.Lock()
					realLogoutToken = v.Get("logout_token")
					capMu.Unlock()
				}
			}
			next.ServeHTTP(w, r)
		})
	}
	portal, _ := extShortLinks(t, ctx, dsn, pool, slSrv, slOrigin, prov.origin, tap)
	waitFor(t, "the relying party to bind to the provider", 10*time.Second, portal.Bound)

	get := func(c *http.Client, target string) (int, string, *http.Response) {
		t.Helper()
		resp, err := c.Get(target)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), resp
	}
	post := func(c *http.Client, target, ctype, body string, hdr map[string]string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, target, strings.NewReader(body))
		req.Header.Set("Content-Type", ctype)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	// --- /id does not exist; the old passkey routes are gone ---
	anon := newBrowser()
	for _, p := range []string{"/id", "/id/", "/id/.well-known/openid-configuration", "/id/accounts/v1/ping"} {
		if code, body, _ := get(anon, slOrigin+p); code != http.StatusNotFound {
			t.Errorf("external mode: GET %s = %d %q, want 404", p, code, body)
		}
	}
	if code, _, _ := get(anon, slOrigin+"/auth/login/start"); code != http.StatusNotFound {
		t.Errorf("old /auth/login/start = %d, want 404", code)
	}
	if code, body, _ := get(anon, slOrigin+"/health"); code != 200 || body != "ok" {
		t.Errorf("/health = %d %q", code, body)
	}
	if code, body, _ := get(anon, slOrigin+"/api/me"); code != http.StatusUnauthorized || body != `{"error":"unauthenticated"}` {
		t.Errorf("anonymous /api/me = %d %s", code, body)
	}

	// --- login redirects to the external issuer's authorize endpoint ---
	nf := noFollowBrowser()
	code, _, resp := get(nf, slOrigin+"/auth/portiko/login?return_to=/api/me")
	loc := resp.Header.Get("Location")
	if code != http.StatusFound || !strings.HasPrefix(loc, prov.origin+"/oauth/authorize") ||
		!strings.Contains(loc, "client_id="+extClientID) {
		t.Errorf("login = %d Location %q, want a redirect to %s/oauth/authorize for client %s", code, loc, prov.origin, extClientID)
	}

	// signIn drives the browser through the provider's passkey page and back.
	signIn := func(c *http.Client, returnTo string) (int, string) {
		t.Helper()
		resp, err := c.Get(slOrigin + "/auth/portiko/login?return_to=" + url.QueryEscape(returnTo))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		reqID := resp.Request.URL.Query().Get("authRequestID")
		if reqID == "" || resp.Request.URL.Host != strings.TrimPrefix(prov.origin, "http://") {
			t.Fatalf("the sign-in did not land on the external provider with an authRequestID: %s", resp.Request.URL)
		}
		code, raw, _ := get(c, prov.origin+"/accounts/v1/login/start")
		if code != http.StatusOK {
			t.Fatalf("login/start = %d %s", code, raw)
		}
		opts, err := virtualwebauthn.ParseAssertionOptions(raw)
		if err != nil {
			t.Fatalf("assertion options: %s", raw)
		}
		assertion := virtualwebauthn.CreateAssertionResponse(alice.rp, alice.auth, alice.cred, *opts)
		code, body := post(c, prov.origin+"/accounts/v1/login/finish?authRequestID="+url.QueryEscape(reqID), "application/json", assertion, nil)
		if code != http.StatusOK {
			t.Fatalf("provider sign-in: %d %s", code, body)
		}
		var out struct {
			Redirect string `json:"redirect"`
		}
		if err := json.Unmarshal([]byte(body), &out); err != nil || out.Redirect == "" {
			t.Fatalf("provider sign-in gave no redirect: %s", body)
		}
		next := out.Redirect
		if !strings.HasPrefix(next, "http") {
			next = prov.origin + next
		}
		code, body, _ = get(c, next) // provider callback -> ShortLinks callback -> returnTo
		return code, body
	}

	// --- alice signs in ---
	ca := newBrowser()
	code, body := signIn(ca, "/api/me")
	if code != http.StatusOK {
		t.Fatalf("sign-in landing on /api/me = %d %s", code, body)
	}
	var me struct {
		ID      int64  `json:"id"`
		Email   string `json:"email"`
		IsAdmin bool   `json:"is_admin"`
	}
	if err := json.Unmarshal([]byte(body), &me); err != nil {
		t.Fatal(err)
	}
	if me.ID != alice.userID || me.Email != "alice@example.com" || !me.IsAdmin {
		t.Errorf("/api/me = %+v, want alice (%d), admin", me, alice.userID)
	}
	if c, b, _ := get(ca, slOrigin+"/admin/ping"); c != 200 || b != "pong" {
		t.Errorf("/admin/ping = %d %q", c, b)
	}
	var subject string
	if err := pool.QueryRow(ctx, `SELECT subject FROM users WHERE id = $1`, alice.userID).Scan(&subject); err != nil || !strings.HasPrefix(subject, "usr_") {
		t.Errorf("users.subject = %q, %v; want the provider's subject recorded on first sign-in", subject, err)
	}
	sidOf := func(c *http.Client) string {
		u, _ := url.Parse(slOrigin)
		for _, ck := range c.Jar.Cookies(u) {
			if ck.Name == session.CookieName {
				return ck.Value
			}
		}
		return ""
	}
	sid := sidOf(ca)
	sess, err := portal.state.Load().sessions.Get(ctx, sid)
	if err != nil || sess.Subject != subject {
		t.Fatalf("rp session = %+v, %v; want subject %q", sess, err, subject)
	}
	if iss := jwtClaims(t, sess.IDToken)["iss"]; iss != prov.origin {
		t.Errorf("ID token iss = %v, want the external issuer %s", iss, prov.origin)
	}
	if aud := jwtClaims(t, sess.IDToken)["aud"]; fmt.Sprint(aud) != "["+extClientID+"]" && fmt.Sprint(aud) != extClientID {
		t.Errorf("ID token aud = %v, want %s", aud, extClientID)
	}

	// --- a profile event pushed by the provider is accepted ---
	sameOrigin := map[string]string{"Origin": prov.origin}
	if code, body := post(ca, prov.origin+"/accounts/v1/profile", "application/json", `{"display_name":"Alice Pushed","avatar":"`+profile.Avatars[0].Key+`"}`, sameOrigin); code != http.StatusOK {
		t.Fatalf("provider profile update = %d %s", code, body)
	}
	waitFor(t, "the pushed profile event to reach ShortLinks", 10*time.Second, func() bool {
		s, err := portal.state.Load().sessions.Get(ctx, sid)
		return err == nil && s.Name == "Alice Pushed"
	})

	// --- forged tokens: right issuer, audience and kid, wrong key ---
	forge := func(typ string, claims map[string]any) string {
		t.Helper()
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		_, jwksBody, _ := get(anon, prov.origin+"/.well-known/jwks.json")
		var set jose.JSONWebKeySet
		if err := json.Unmarshal([]byte(jwksBody), &set); err != nil || len(set.Keys) == 0 {
			t.Fatalf("provider key set: %s", jwksBody)
		}
		signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: &jose.JSONWebKey{Key: key, KeyID: set.Keys[0].KeyID}},
			(&jose.SignerOptions{}).WithType(jose.ContentType(typ)))
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		base := map[string]any{"iss": prov.origin, "sub": subject, "aud": extClientID,
			"iat": now.Unix(), "exp": now.Add(time.Minute).Unix(), "jti": "forged-" + typ}
		for k, v := range claims {
			base[k] = v
		}
		payload, _ := json.Marshal(base)
		jws, err := signer.Sign(payload)
		if err != nil {
			t.Fatal(err)
		}
		tok, err := jws.CompactSerialize()
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	forgedLogout := forge(protocol.TypeLogoutToken, map[string]any{"events": map[string]any{protocol.EventBackchannelLogout: map[string]any{}}})
	// Prove it is the signature that fails: the same verifier, issuer and
	// audience the relying party uses reject the forged tokens as ErrSignature.
	keys := verify.NewKeySet(prov.origin+"/.well-known/jwks.json", http.DefaultClient)
	vopts := func(typ string) verify.Options {
		return verify.Options{Issuer: prov.origin, Audience: extClientID, Keys: keys, Type: typ, Leeway: 30 * time.Second}
	}
	if _, err := verify.Token(ctx, forgedLogout, vopts(protocol.TypeLogoutToken)); !errors.Is(err, verify.ErrSignature) {
		t.Errorf("forged logout token: verify error = %v, want ErrSignature", err)
	}
	forgedEventTok := forge(protocol.TypeEventToken, map[string]any{"events": map[string]any{protocol.EventTokenClaimsChange: map[string]any{}}})
	if _, err := verify.Token(ctx, forgedEventTok, vopts(protocol.TypeEventToken)); !errors.Is(err, verify.ErrSignature) {
		t.Errorf("forged events token: verify error = %v, want ErrSignature", err)
	}
	if code, _ := post(anon, slOrigin+"/auth/portiko/backchannel", "application/x-www-form-urlencoded", "logout_token="+url.QueryEscape(forgedLogout), nil); code != http.StatusBadRequest {
		t.Errorf("a logout token signed by another key = %d, want 400", code)
	}
	forgedEvent := forge(protocol.TypeEventToken, map[string]any{"events": map[string]any{protocol.EventTokenClaimsChange: map[string]any{
		"event_timestamp": time.Now().Unix(),
		"claims":          map[string]any{"name": "Mallory", "avatar": "", "updated_at": time.Now().Unix() + 1000},
	}}})
	if code, _ := post(anon, slOrigin+"/auth/portiko/events", "application/secevent+jwt", forgedEvent, nil); code != http.StatusBadRequest {
		t.Errorf("an events token signed by another key = %d, want 400", code)
	}
	if s, err := portal.state.Load().sessions.Get(ctx, sid); err != nil || s.Name != "Alice Pushed" {
		t.Errorf("after the forged tokens the session is %+v, %v; want it untouched", s, err)
	}
	if code, _, _ := get(ca, slOrigin+"/api/me"); code != http.StatusOK {
		t.Errorf("forged logout token ended the session: /api/me = %d", code)
	}

	// --- a back-channel logout from the provider ends the session ---
	if code, body := post(ca, prov.origin+"/accounts/v1/logout/all", "application/json", `{}`, sameOrigin); code != http.StatusOK && code != http.StatusNoContent {
		t.Fatalf("provider logout/all = %d %s", code, body)
	}
	waitFor(t, "the back-channel logout to end the ShortLinks session", 10*time.Second, func() bool {
		code, _, _ := get(ca, slOrigin+"/api/me")
		return code == http.StatusUnauthorized
	})

	// Control: the logout token the provider really sent verifies under the same
	// options that reject the forged one, so the forgeries failed on the key.
	capMu.Lock()
	real := realLogoutToken
	capMu.Unlock()
	if real == "" {
		t.Error("no back-channel logout token was captured")
	} else if _, err := verify.Token(ctx, real, vopts(protocol.TypeLogoutToken)); err != nil {
		t.Errorf("the provider's own logout token does not verify: %v", err)
	}

	// --- sign in again: RP-initiated logout, then sign out everywhere ---
	ca2 := newBrowser()
	if code, _ := signIn(ca2, "/api/me"); code != http.StatusOK {
		t.Fatalf("second sign-in = %d", code)
	}
	if code, _ := post(ca2, slOrigin+"/auth/logout", "application/json", "{}", nil); code != http.StatusOK {
		t.Errorf("POST /auth/logout = %d, want 200 (the final page of the redirect chain)", code)
	}
	if code, _, _ := get(ca2, slOrigin+"/api/me"); code != http.StatusUnauthorized {
		t.Errorf("/api/me after logout = %d, want 401", code)
	}
	// The provider's sign-in ended too, so a new login needs the passkey again.
	if code, _, resp := get(noFollowBrowserWithJar(ca2), slOrigin+"/auth/portiko/login"); code != http.StatusFound ||
		strings.Contains(resp.Header.Get("Location"), "/auth/portiko/callback") {
		t.Errorf("login after logout = %d %q", code, resp.Header.Get("Location"))
	}
	cb1, cb2 := newBrowser(), newBrowser()
	if code, _ := signIn(cb1, "/api/me"); code != 200 {
		t.Fatalf("sign-in = %d", code)
	}
	if code, _ := signIn(cb2, "/api/me"); code != 200 {
		t.Fatalf("sign-in = %d", code)
	}
	if code, body := post(cb1, slOrigin+"/auth/logout/all", "application/json", "{}", nil); code != 200 || !strings.Contains(body, `"revoked_count":2`) {
		t.Errorf("logout/all = %d %s, want 200 and revoked_count 2", code, body)
	}
	for name, c := range map[string]*http.Client{"first browser": cb1, "second browser": cb2} {
		if code, _, _ := get(c, slOrigin+"/api/me"); code != http.StatusUnauthorized {
			t.Errorf("%s after sign out everywhere: /api/me = %d, want 401", name, code)
		}
	}
	if n := count(t, ctx, pool, `SELECT count(*) FROM users`); n != 1 {
		t.Errorf("users = %d, want 1 (alice, linked by email, not duplicated)", n)
	}
}

// noFollowBrowserWithJar is c's cookies without following redirects.
func noFollowBrowserWithJar(c *http.Client) *http.Client {
	return &http.Client{Jar: c.Jar, Timeout: c.Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// TestExternalPortikoIssuerUnreachableAtStartup: with the provider down the
// instance still starts and serves, sign-in answers 503 (never lets a request
// through), and binding succeeds on its own once the provider comes up.
func TestExternalPortikoIssuerUnreachableAtStartup(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping live DB integration test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	pool, err := db.Connect(ctx, dsn)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	// Cleanups run last-in first-out: servers and the bind goroutine's context
	// go first, then the reset, and the pool closes last, so nothing running in
	// the background ever touches a closed pool.
	t.Cleanup(pool.Close)
	extReset(ctx, pool)
	t.Cleanup(func() { extReset(context.WithoutCancel(ctx), pool) })
	t.Cleanup(cancel)

	// Reserve the provider's address, then free it: nothing listens there yet.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	issuer := fmt.Sprintf("http://localhost:%d", port)

	slSrv := httptest.NewUnstartedServer(nil)
	slOrigin := "http://" + slSrv.Listener.Addr().String()
	portal, _ := extShortLinks(t, ctx, dsn, pool, slSrv, slOrigin, issuer, nil)

	c := noFollowBrowser()
	status := func(method, path string) (int, string, http.Header) {
		t.Helper()
		req, _ := http.NewRequest(method, slOrigin+path, strings.NewReader(""))
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), resp.Header
	}
	if code, body, _ := status("GET", "/health"); code != 200 || body != "ok" {
		t.Errorf("/health while the provider is down = %d %q", code, body)
	}
	code, _, h := status("GET", "/auth/portiko/login")
	if code != http.StatusServiceUnavailable || h.Get("Retry-After") == "" {
		t.Errorf("login while the provider is down = %d Retry-After %q, want 503 with Retry-After", code, h.Get("Retry-After"))
	}
	for _, p := range []string{"/auth/portiko/callback"} {
		if code, _, _ := status("GET", p); code != http.StatusServiceUnavailable {
			t.Errorf("GET %s while down = %d, want 503", p, code)
		}
	}
	for _, p := range []string{"/auth/portiko/backchannel", "/auth/portiko/events", "/auth/logout"} {
		if code, _, _ := status("POST", p); code != http.StatusServiceUnavailable {
			t.Errorf("POST %s while down = %d, want 503", p, code)
		}
	}
	// Protected routes fail closed: 503, never 200.
	for _, p := range []string{"/api/me", "/admin/ping"} {
		if code, body, _ := status("GET", p); code != http.StatusServiceUnavailable || !strings.Contains(body, "sign_in_unavailable") {
			t.Errorf("GET %s while down = %d %q, want 503 sign_in_unavailable", p, code, body)
		}
	}
	if code, _, _ := status("POST", "/auth/logout/all"); code != http.StatusServiceUnavailable {
		t.Errorf("logout/all while down = %d, want 503", code)
	}
	if code, _, _ := status("GET", "/id/.well-known/openid-configuration"); code != http.StatusNotFound {
		t.Errorf("/id while down = %d, want 404", code)
	}
	if portal.Bound() {
		t.Fatal("bound with no provider")
	}

	// The provider comes up on the address ShortLinks has been retrying.
	ln, err = net.Listen("tcp", addr)
	if err != nil {
		t.Skipf("could not reuse %s for the provider: %v", addr, err)
	}
	prov := startExtProvider(t, ctx, dsn, ln, slOrigin)
	waitFor(t, "ShortLinks to bind once the provider is up", 15*time.Second, portal.Bound)
	code, _, h = status("GET", "/auth/portiko/login")
	if code != http.StatusFound || !strings.HasPrefix(h.Get("Location"), prov.origin+"/oauth/authorize") {
		t.Errorf("login after the provider came up = %d %q", code, h.Get("Location"))
	}
	if code, _, _ := status("GET", "/api/me"); code != http.StatusUnauthorized {
		t.Errorf("/api/me after binding = %d, want 401", code)
	}
}
