package config

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

// Default values applied when an optional variable is unset.
const (
	defaultPort             = 8080
	defaultSESSmtpPort      = 587
	defaultCacheMaxCost     = 10000
	defaultCacheTTLSeconds  = 300
	defaultTimezone         = "UTC"
	defaultRedirectRate     = 120
	defaultRedirectMissRate = 20
)

// Config holds all runtime configuration loaded from the environment.
type Config struct {
	// Server
	Port int
	// BaseURL is the deployment's public base URL (BASE_URL), required
	// unconditionally by Load. It is the single source for every externally
	// visible URL the app produces: the short links the SPA displays and
	// copies (served to it via GET /api/me), the payload internal/qr encodes
	// into QR codes, the short-URL column of the campaign CSV export, and the
	// verification/recovery links in outgoing email (#0117). Callers should
	// tolerate a trailing slash; the handlers that hand it out or build on it
	// trim one.
	BaseURL string

	// Database
	DatabaseURL string

	// Storage backend selector. ONLY the explicit value "json" selects the
	// in-memory dev backend (see DevMode); anything else — including the default
	// empty value — uses Postgres. An empty DATABASE_URL does NOT engage dev mode,
	// so production can't accidentally fall back to the in-memory store.
	Storage string

	// WebAuthn
	WebAuthnRPID     string
	WebAuthnRPOrigin string

	// Sessions. SessionSecret also derives the click-IP hashing key (#0121).
	SessionSecret string

	// Email (AWS SES SMTP)
	SESSmtpHost     string
	SESSmtpPort     int
	SESSmtpUsername string
	SESSmtpPassword string
	EmailFrom       string

	// Cache
	CacheMaxCost    int
	CacheTTLSeconds int

	// Bootstrap
	AdminEmail string

	// DefaultTimezone (DEFAULT_TIMEZONE) is the IANA zone the reports API uses
	// to bucket days when a request carries no tz parameter (#0139). Optional,
	// validated at load, "UTC" when unset.
	DefaultTimezone string

	// Portiko (#0130): the embedded identity provider served under /id. Every
	// field is inert unless PortikoEnabled is true, which is the default
	// (PORTIKO_ENABLED unset or "false"), so a binary built with this code
	// behaves exactly as before on an instance that has not opted in.
	PortikoEnabled bool
	// PortikoIssuer (PORTIKO_ISSUER, #0194) turns on external mode: sign in
	// through a standalone Portiko provider on another host instead of the
	// embedded one. It is an absolute URL with no trailing slash (https, or
	// http for localhost). Empty means internal mode. It excludes PortikoEnabled.
	PortikoIssuer string
	// PortikoClientID (PORTIKO_CLIENT_ID, #0194) is the OAuth client id this
	// site signs in with. Required in external mode; in embedded mode it is
	// always "shortlinks" (idp.ClientID) and PORTIKO_CLIENT_ID is ignored.
	PortikoClientID string
	// PortikoCryptoKey (PORTIKO_CRYPTO_KEY) seals the provider's signing keys
	// and authorization codes: 32 bytes as 64 hex characters or base64.
	// Required when enabled. It must be stable across restarts.
	PortikoCryptoKey [32]byte
	// PortikoClientSecret (PORTIKO_CLIENT_SECRET) is the secret ShortLinks
	// itself signs in with, registered at every start. Required when enabled.
	PortikoClientSecret string
	// PortikoDatabaseURL (PORTIKO_DATABASE_URL) defaults to DATABASE_URL with
	// search_path=portiko, so the provider's tables live in their own schema.
	PortikoDatabaseURL string
	// PortikoTrustedProxies (PORTIKO_TRUSTED_PROXIES, comma-separated IPs or
	// CIDRs) are the proxies whose X-Forwarded-For the provider believes, so its
	// rate limits see real client addresses. Behind Apache on the same host this
	// is "127.0.0.1,::1".
	PortikoTrustedProxies []netip.Prefix

	// RedirectRatePerMin / RedirectMissRatePerMin (#0178) cap GET /u/{key}
	// per client IP: all requests, and 404/410 responses only.
	RedirectRatePerMin     int
	RedirectMissRatePerMin int

	// DevPortiko (DEV_PORTIKO, #0134) swaps dev mode's auto-login for a
	// stand-in of Portiko's sign-in: requests stay signed out until the
	// browser visits GET /auth/portiko/login. Only valid with STORAGE=json.
	DevPortiko bool

	// WorkspacesEnabled makes links belong to workspaces instead of people
	// (WORKSPACES_ENABLED, #0201, default off). It needs sign-in through Portiko,
	// embedded or external: members are named by their id there.
	WorkspacesEnabled bool
	// WorkspacesProvisioningHashes are the SHA-256 digests of the one or two
	// tokens the provisioning API accepts (WORKSPACES_PROVISIONING_TOKEN_SHA256).
	WorkspacesProvisioningHashes [][32]byte
}

// PortikoExternal reports whether sign-in goes through a Portiko provider on
// another host (PORTIKO_ISSUER set, #0194).
func (c *Config) PortikoExternal() bool { return c.PortikoIssuer != "" }

// PortikoActive reports whether ShortLinks signs in through Portiko at all,
// embedded or external. It is the one switch the route table, the guards and
// the SPA's sign-in mode read; PortikoEnabled alone means "run the embedded
// provider".
func (c *Config) PortikoActive() bool { return c.PortikoEnabled || c.PortikoExternal() }

// DevMode reports whether the dev store should be used instead of Postgres.
// It is true only when STORAGE=json is explicitly set. DATABASE_URL remains
// required in non-dev mode; set STORAGE=json to skip the DB entirely.
func (c *Config) DevMode() bool {
	return c.Storage == "json"
}

// Load reads configuration from the environment. In development it first loads
// a .env file (via godotenv) if one is present in the current working
// directory; a missing .env file is not an error, since the variables may
// already be set in the process environment (e.g. by systemd in production).
//
// Defaults are applied for unset optional variables, integer fields are parsed,
// and required fields are validated. If any required field is missing or any
// integer field fails to parse, Load returns an error describing every problem
// it found rather than just the first.
func Load() (*Config, error) {
	return loadFromFile(".env")
}

// loadFromFile is the internal implementation of Load with an explicit .env
// path, kept unexported so tests can avoid touching the real working directory.
func loadFromFile(path string) (*Config, error) {
	// Load .env if present. A missing file is not an error; any other error
	// (e.g. malformed file) is surfaced to the caller.
	if _, statErr := os.Stat(path); statErr == nil {
		if err := godotenv.Load(path); err != nil {
			return nil, fmt.Errorf("config: loading %s: %w", path, err)
		}
	}

	var errs []string

	cfg := &Config{
		Port:             getInt("PORT", defaultPort, &errs),
		BaseURL:          os.Getenv("BASE_URL"),
		DatabaseURL:      os.Getenv("DATABASE_URL"),
		Storage:          os.Getenv("STORAGE"),
		WebAuthnRPID:     os.Getenv("WEBAUTHN_RP_ID"),
		WebAuthnRPOrigin: os.Getenv("WEBAUTHN_RP_ORIGIN"),
		SessionSecret:    os.Getenv("SESSION_SECRET"),
		SESSmtpHost:      os.Getenv("SES_SMTP_HOST"),
		SESSmtpPort:      getInt("SES_SMTP_PORT", defaultSESSmtpPort, &errs),
		SESSmtpUsername:  os.Getenv("SES_SMTP_USERNAME"),
		SESSmtpPassword:  os.Getenv("SES_SMTP_PASSWORD"),
		EmailFrom:        os.Getenv("EMAIL_FROM"),
		CacheMaxCost:     getInt("CACHE_MAX_COST", defaultCacheMaxCost, &errs),
		CacheTTLSeconds:  getInt("CACHE_TTL_SECONDS", defaultCacheTTLSeconds, &errs),
		AdminEmail:       os.Getenv("ADMIN_EMAIL"),
		DefaultTimezone:  defaultTimezone,
		PortikoIssuer:    strings.TrimSpace(os.Getenv("PORTIKO_ISSUER")),

		RedirectRatePerMin:     getInt("REDIRECT_RATE_PER_MIN", defaultRedirectRate, &errs),
		RedirectMissRatePerMin: getInt("REDIRECT_MISS_RATE_PER_MIN", defaultRedirectMissRate, &errs),
	}
	if cfg.RedirectRatePerMin < 1 {
		errs = append(errs, "REDIRECT_RATE_PER_MIN must be at least 1")
	}
	if cfg.RedirectMissRatePerMin > cfg.RedirectRatePerMin {
		errs = append(errs, "REDIRECT_MISS_RATE_PER_MIN must not exceed REDIRECT_RATE_PER_MIN")
	}
	if cfg.RedirectMissRatePerMin < 1 {
		errs = append(errs, "REDIRECT_MISS_RATE_PER_MIN must be at least 1")
	}

	if tz := strings.TrimSpace(os.Getenv("DEFAULT_TIMEZONE")); tz != "" {
		if _, err := time.LoadLocation(tz); err != nil || tz == "Local" {
			errs = append(errs, fmt.Sprintf("invalid IANA time zone for DEFAULT_TIMEZONE: %q", tz))
		} else {
			cfg.DefaultTimezone = tz
		}
	}

	// Validate required fields. When STORAGE=json (dev mode) DATABASE_URL is
	// not required; in all other cases every variable below must be present.
	// Collect every missing required variable so the error is comprehensive.
	devMode := cfg.DevMode()
	required := requiredFields(cfg)
	for _, r := range required {
		if r.value == "" && !(r.skipInDev && devMode) {
			errs = append(errs, fmt.Sprintf("missing required variable %s", r.name))
		}
	}

	loadPortiko(cfg, &errs)
	loadWorkspaces(cfg, &errs)

	switch strings.ToLower(strings.TrimSpace(os.Getenv("DEV_PORTIKO"))) {
	case "", "false", "0":
	case "true", "1":
		if devMode {
			cfg.DevPortiko = true
		} else {
			errs = append(errs, "DEV_PORTIKO=true is a dev-mode stand-in and needs STORAGE=json")
		}
	default:
		errs = append(errs, fmt.Sprintf("invalid boolean for DEV_PORTIKO: %q (use true or false)", os.Getenv("DEV_PORTIKO")))
	}

	if len(errs) > 0 {
		return nil, fmt.Errorf("config: %s", strings.Join(errs, "; "))
	}

	return cfg, nil
}

// loadPortiko reads the PORTIKO_* settings (#0130, #0194). With PORTIKO_ENABLED
// and PORTIKO_ISSUER both unset it reads nothing else and reports no error, so
// a stray or malformed PORTIKO_* value cannot stop an instance that has not
// opted in from booting.
func loadPortiko(cfg *Config, errs *[]string) {
	enabled := false
	switch strings.ToLower(strings.TrimSpace(os.Getenv("PORTIKO_ENABLED"))) {
	case "", "false", "0":
	case "true", "1":
		enabled = true
	default:
		*errs = append(*errs, fmt.Sprintf("invalid boolean for PORTIKO_ENABLED: %q (use true or false)", os.Getenv("PORTIKO_ENABLED")))
		return
	}
	external := cfg.PortikoExternal()
	if external && enabled {
		*errs = append(*errs, "PORTIKO_ISSUER and PORTIKO_ENABLED=true cannot both be set: an instance signs in through the embedded provider or an external one, not both")
		return
	}
	if !external && !enabled {
		return
	}
	why := "PORTIKO_ENABLED=true"
	if external {
		why = "PORTIKO_ISSUER is set"
		cfg.PortikoClientID = strings.TrimSpace(os.Getenv("PORTIKO_CLIENT_ID"))
		if err := validateIssuer(cfg.PortikoIssuer); err != nil {
			*errs = append(*errs, "PORTIKO_ISSUER "+err.Error())
		}
		if cfg.PortikoClientID == "" {
			*errs = append(*errs, "PORTIKO_CLIENT_ID is required when PORTIKO_ISSUER is set")
		}
		for _, name := range []string{"PORTIKO_DATABASE_URL", "PORTIKO_TRUSTED_PROXIES"} {
			if os.Getenv(name) != "" {
				slog.Warn(name+" is ignored when PORTIKO_ISSUER is set (the provider runs elsewhere)", "variable", name)
			}
		}
	} else {
		cfg.PortikoEnabled = true
		// The embedded provider always registers "shortlinks", so production
		// cannot drift from it; a configured id would only confuse.
		cfg.PortikoClientID = defaultPortikoClientID
		if os.Getenv("PORTIKO_CLIENT_ID") != "" {
			slog.Warn("PORTIKO_CLIENT_ID is ignored with PORTIKO_ENABLED=true: the embedded provider's client id is always " + defaultPortikoClientID)
		}
	}
	if cfg.DevMode() {
		*errs = append(*errs, why+" needs Postgres; it cannot be combined with STORAGE=json")
	}
	key, err := decodePortikoKey(os.Getenv("PORTIKO_CRYPTO_KEY"))
	if err != nil {
		msg := strings.Replace(err.Error(), "PORTIKO_ENABLED=true", why, 1)
		*errs = append(*errs, "PORTIKO_CRYPTO_KEY "+msg+" (generate one with: openssl rand -hex 32)")
	}
	cfg.PortikoCryptoKey = key
	cfg.PortikoClientSecret = os.Getenv("PORTIKO_CLIENT_SECRET")
	if len(cfg.PortikoClientSecret) < 16 {
		*errs = append(*errs, "PORTIKO_CLIENT_SECRET is required when "+why+" and must be at least 16 characters (generate one with: openssl rand -hex 32)")
	}
	if external {
		return // the provider's database and proxies are the provider operator's
	}
	cfg.PortikoDatabaseURL = os.Getenv("PORTIKO_DATABASE_URL")
	for _, p := range strings.Split(os.Getenv("PORTIKO_TRUSTED_PROXIES"), ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if prefix, err := netip.ParsePrefix(p); err == nil {
			cfg.PortikoTrustedProxies = append(cfg.PortikoTrustedProxies, prefix)
		} else if addr, err := netip.ParseAddr(p); err == nil {
			cfg.PortikoTrustedProxies = append(cfg.PortikoTrustedProxies, netip.PrefixFrom(addr, addr.BitLen()))
		} else {
			*errs = append(*errs, fmt.Sprintf("PORTIKO_TRUSTED_PROXIES: %q is not an IP address or CIDR", p))
		}
	}
}

// defaultPortikoClientID is the client id the embedded provider registers for
// ShortLinks; it equals idp.ClientID.
const defaultPortikoClientID = "shortlinks"

// validateIssuer checks a PORTIKO_ISSUER value: an absolute URL with a host, no
// query, fragment or trailing slash, and https unless the host is localhost,
// 127.0.0.1 or [::1] (any port).
func validateIssuer(v string) error {
	u, err := url.Parse(v)
	if err != nil || u.Host == "" || u.Opaque != "" {
		return fmt.Errorf("must be an absolute URL such as https://accounts.example.com (got %q)", v)
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(v, "#") {
		return fmt.Errorf("must not have a query or fragment (got %q)", v)
	}
	if u.User != nil {
		return fmt.Errorf("must not carry credentials (got %q)", v)
	}
	if strings.HasSuffix(v, "/") {
		return fmt.Errorf("must not end with a slash (got %q)", v)
	}
	switch u.Scheme {
	case "https":
	case "http":
		switch u.Hostname() {
		case "localhost", "127.0.0.1", "::1":
		default:
			return fmt.Errorf("must use https unless the host is localhost, 127.0.0.1 or [::1] (got %q)", v)
		}
	default:
		return fmt.Errorf("must start with https:// (got %q)", v)
	}
	return nil
}

// decodePortikoKey accepts 32 bytes as 64 hex characters or as base64.
func decodePortikoKey(v string) ([32]byte, error) {
	var key [32]byte
	v = strings.TrimSpace(v)
	if v == "" {
		return key, fmt.Errorf("is required when PORTIKO_ENABLED=true")
	}
	if b, err := hex.DecodeString(v); err == nil && len(b) == 32 {
		copy(key[:], b)
		return key, nil
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(v); err == nil && len(b) == 32 {
			copy(key[:], b)
			return key, nil
		}
	}
	return key, fmt.Errorf("must be 32 bytes as 64 hex characters or base64")
}

// loadWorkspaces reads WORKSPACES_* (#0201). It runs after loadPortiko. With the
// setting off nothing else is read.
func loadWorkspaces(cfg *Config, errs *[]string) {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("WORKSPACES_ENABLED"))) {
	case "", "false", "0":
		return
	case "true", "1":
	default:
		*errs = append(*errs, fmt.Sprintf("invalid boolean for WORKSPACES_ENABLED: %q (use true or false)", os.Getenv("WORKSPACES_ENABLED")))
		return
	}
	cfg.WorkspacesEnabled = true
	if cfg.DevMode() {
		return // the dev store has two sample workspaces and no provisioning API
	}
	if !cfg.PortikoActive() {
		*errs = append(*errs, "WORKSPACES_ENABLED=true needs sign-in through Portiko: set PORTIKO_ISSUER or PORTIKO_ENABLED=true")
	}
	const name = "WORKSPACES_PROVISIONING_TOKEN_SHA256"
	for _, v := range strings.Split(os.Getenv(name), ",") {
		if v = strings.TrimSpace(v); v == "" {
			continue
		}
		b, err := hex.DecodeString(v)
		// The digest of an empty token would let a request without one in.
		if err != nil || len(b) != sha256.Size || [32]byte(b) == sha256.Sum256(nil) {
			*errs = append(*errs, name+" must be one or two SHA-256 digests of a token, 64 hex characters each, separated by a comma")
			return
		}
		cfg.WorkspacesProvisioningHashes = append(cfg.WorkspacesProvisioningHashes, [32]byte(b))
	}
	if n := len(cfg.WorkspacesProvisioningHashes); n < 1 || n > 2 {
		*errs = append(*errs, name+" must hold one digest, or two while replacing a token, when WORKSPACES_ENABLED=true")
	}
}

// requiredField describes one environment variable Load insists on.
type requiredField struct {
	name      string
	value     string
	skipInDev bool // when true, skip this check in dev mode
}

// requiredFields is the single source of truth for which variables Load
// requires. Tests derive their fixtures from it so they cannot drift.
func requiredFields(cfg *Config) []requiredField {
	fields := []requiredField{
		{"BASE_URL", cfg.BaseURL, false},
		{"DATABASE_URL", cfg.DatabaseURL, true}, // not required when STORAGE=json
	}
	// An external Portiko provider (#0194) owns the passkeys, so this instance
	// has no WebAuthn relying party of its own.
	if !cfg.PortikoExternal() {
		fields = append(fields,
			requiredField{"WEBAUTHN_RP_ID", cfg.WebAuthnRPID, false},
			requiredField{"WEBAUTHN_RP_ORIGIN", cfg.WebAuthnRPOrigin, false})
	}
	return append(fields,
		requiredField{"SESSION_SECRET", cfg.SessionSecret, false},
		requiredField{"ADMIN_EMAIL", cfg.AdminEmail, false})
}

// getInt reads an integer environment variable, returning def when the variable
// is unset or empty. If the variable is set but cannot be parsed as an integer,
// an error message is appended to errs and def is returned.
func getInt(name string, def int, errs *[]string) int {
	raw := os.Getenv(name)
	if raw == "" {
		return def
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		*errs = append(*errs, fmt.Sprintf("invalid integer for %s: %q", name, raw))
		return def
	}
	return v
}
