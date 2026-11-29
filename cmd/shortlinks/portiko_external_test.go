package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Portiko/provider"

	"github.com/brennanMKE/ShortLinks/internal/config"
	"github.com/brennanMKE/ShortLinks/internal/db"
)

// TestPortikoExternalMode boots the production route table with PORTIKO_ISSUER
// set (#0194) against a real stand-alone provider and checks what the switch
// changes: /id is a 404, the passkey routes are gone, the Portiko sign-in
// routes redirect to the external issuer, protected routes answer 401, and
// /api/public/home reports the same "portiko" mode the embedded provider does,
// so the SPA uses the redirect sign-in. The provider is never started by
// ShortLinks: no portiko schema appears.
func TestPortikoExternalMode(t *testing.T) {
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
	// Cleanups run last-in first-out: the background binder's context is
	// cancelled and the schemas dropped before the pool closes.
	t.Cleanup(pool.Close)
	const extSchema = "portiko_ext_cmd"
	drop := func() {
		_, _ = pool.Exec(ctx, `DROP SCHEMA IF EXISTS portiko CASCADE`)
		_, _ = pool.Exec(ctx, `DROP SCHEMA IF EXISTS `+extSchema+` CASCADE`)
	}
	drop()
	t.Cleanup(func() {
		_, _ = pool.Exec(context.WithoutCancel(ctx), `DROP SCHEMA IF EXISTS portiko CASCADE`)
		_, _ = pool.Exec(context.WithoutCancel(ctx), `DROP SCHEMA IF EXISTS `+extSchema+` CASCADE`)
	})
	t.Cleanup(cancel)

	// The provider, on its own origin.
	if _, err := pool.Exec(ctx, `CREATE SCHEMA `+extSchema); err != nil {
		t.Fatal(err)
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	provDB := dsn + sep + "search_path=" + extSchema
	if _, err := provider.Migrate(ctx, provDB); err != nil {
		t.Fatal(err)
	}
	provSrv := httptest.NewUnstartedServer(nil)
	issuer := "http://localhost:" + strings.Split(provSrv.Listener.Addr().String(), ":")[1]
	prov, err := provider.New(ctx, &provider.Config{
		Issuer: issuer, DatabaseURL: provDB, ServiceName: "Accounts", WebAuthnRPID: "localhost",
		WebAuthnRPOrigins: []string{issuer}, CryptoKey: [32]byte{3, 3, 3}, DevInsecure: true,
	}, provider.Options{})
	if err != nil {
		t.Fatal(err)
	}
	provSrv.Config.Handler = prov.Handler()
	provSrv.Start()
	t.Cleanup(func() { provSrv.Close(); prov.Close() })

	slSrv := httptest.NewUnstartedServer(nil)
	slOrigin := "http://" + slSrv.Listener.Addr().String()
	if err := prov.RegisterClient(ctx, provider.Client{
		ID: "go-ext", Secret: "external-secret-0123456789", Audience: slOrigin,
		RedirectURIs: []string{slOrigin + "/auth/portiko/callback"},
	}); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		BaseURL: slOrigin, DatabaseURL: dsn, SessionSecret: "test-secret-test-secret-test-secret-1",
		CacheMaxCost: 1000, CacheTTLSeconds: 60, DefaultTimezone: "UTC",
		// No WebAuthn settings: an external instance has none.
		PortikoIssuer: issuer, PortikoClientID: "go-ext", PortikoClientSecret: "external-secret-0123456789",
		PortikoCryptoKey: [32]byte{4, 4, 4, 4, 2},
	}
	h, _, closeFn, err := newPostgresHandler(ctx, cfg, pool)
	if err != nil {
		t.Fatalf("newPostgresHandler: %v", err)
	}
	t.Cleanup(closeFn)
	slSrv.Config.Handler = h
	slSrv.Start()
	t.Cleanup(slSrv.Close)

	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	do := func(method, path string) (int, string, http.Header) {
		t.Helper()
		req, _ := http.NewRequest(method, slOrigin+path, strings.NewReader(""))
		resp, err := noFollow.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), resp.Header
	}

	// The relying party binds in the background.
	deadline := time.Now().Add(15 * time.Second)
	for {
		code, _, _ := do("GET", "/auth/portiko/login")
		if code == http.StatusFound {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("login still answers %d after 15s", code)
		}
		time.Sleep(50 * time.Millisecond)
	}

	code, _, hdr := do("GET", "/auth/portiko/login?return_to=/x")
	if loc := hdr.Get("Location"); code != http.StatusFound || !strings.HasPrefix(loc, issuer+"/oauth/authorize") || !strings.Contains(loc, "client_id=go-ext") {
		t.Errorf("login = %d %q, want a redirect to %s/oauth/authorize for go-ext", code, loc, issuer)
	}
	for _, p := range []string{"/id", "/id/", "/id/.well-known/openid-configuration", "/id/accounts/v1/login/start"} {
		if code, _, _ := do("GET", p); code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404 in external mode", p, code)
		}
	}
	if code, _, _ := do("GET", "/auth/login/start"); code != http.StatusNotFound {
		t.Errorf("GET /auth/login/start = %d, want 404", code)
	}
	for _, p := range []string{"/auth/register/start", "/auth/recover"} {
		if code, _, _ := do("POST", p); code != http.StatusNotFound {
			t.Errorf("POST %s = %d, want 404", p, code)
		}
	}
	for _, p := range []string{"/api/me", "/admin/users"} {
		if code, _, _ := do("GET", p); code != http.StatusUnauthorized {
			t.Errorf("GET %s without a session = %d, want 401", p, code)
		}
	}
	if code, _, _ := do("POST", "/auth/logout/all"); code != http.StatusUnauthorized {
		t.Errorf("POST /auth/logout/all without a session = %d, want 401", code)
	}
	if code, _, _ := do("GET", "/health"); code != http.StatusOK {
		t.Errorf("/health = %d", code)
	}
	code, body, _ := do("GET", "/api/public/home")
	var home struct {
		Portiko bool `json:"portiko"`
	}
	if err := json.Unmarshal([]byte(body), &home); code != http.StatusOK || err != nil || !home.Portiko {
		t.Errorf("/api/public/home = %d %s, want portiko:true", code, body)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.schemata WHERE schema_name = 'portiko'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("external mode created the embedded provider's schema: count=%d err=%v", n, err)
	}
}
