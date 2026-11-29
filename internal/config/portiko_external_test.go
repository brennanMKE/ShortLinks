package config

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

const testSecret = "0123456789abcdef0123"

// externalEnv is the smallest valid external-mode environment: no WebAuthn
// variables, since the provider owns the passkeys.
func externalEnv(t *testing.T) {
	t.Helper()
	setRequired(t)
	t.Setenv("WEBAUTHN_RP_ID", "")
	t.Setenv("WEBAUTHN_RP_ORIGIN", "")
	t.Setenv("PORTIKO_ISSUER", "https://accounts.example.com")
	t.Setenv("PORTIKO_CLIENT_ID", "go-example")
	t.Setenv("PORTIKO_CLIENT_SECRET", testSecret)
	t.Setenv("PORTIKO_CRYPTO_KEY", testPortikoKey)
}

func TestLoad_PortikoExternal(t *testing.T) {
	externalEnv(t)
	cfg, err := loadFromFile(noEnvFile)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.PortikoExternal() || !cfg.PortikoActive() || cfg.PortikoEnabled {
		t.Errorf("mode: external=%v active=%v enabled=%v", cfg.PortikoExternal(), cfg.PortikoActive(), cfg.PortikoEnabled)
	}
	if cfg.PortikoIssuer != "https://accounts.example.com" || cfg.PortikoClientID != "go-example" ||
		cfg.PortikoClientSecret != testSecret || cfg.PortikoCryptoKey[31] != 0xff {
		t.Errorf("unexpected config: %+v", cfg)
	}
}

// Every combination of the switches and the required values.
func TestLoad_PortikoExternalMatrix(t *testing.T) {
	cases := []struct {
		name    string
		env     map[string]string
		wantErr string // "" means valid
	}{
		{"issuer alone is external mode", nil, ""},
		{"issuer with PORTIKO_ENABLED=false", map[string]string{"PORTIKO_ENABLED": "false"}, ""},
		{"issuer and PORTIKO_ENABLED=true", map[string]string{"PORTIKO_ENABLED": "true"}, "cannot both be set"},
		{"issuer and PORTIKO_ENABLED=1", map[string]string{"PORTIKO_ENABLED": "1"}, "cannot both be set"},
		{"missing client id", map[string]string{"PORTIKO_CLIENT_ID": ""}, "PORTIKO_CLIENT_ID is required"},
		{"missing client secret", map[string]string{"PORTIKO_CLIENT_SECRET": ""}, "PORTIKO_CLIENT_SECRET"},
		{"short client secret", map[string]string{"PORTIKO_CLIENT_SECRET": "short"}, "at least 16"},
		{"missing crypto key", map[string]string{"PORTIKO_CRYPTO_KEY": ""}, "PORTIKO_CRYPTO_KEY is required when PORTIKO_ISSUER is set"},
		{"bad crypto key", map[string]string{"PORTIKO_CRYPTO_KEY": "abcd"}, "32 bytes"},
		{"http issuer on a real host", map[string]string{"PORTIKO_ISSUER": "http://accounts.example.com"}, "must use https"},
		{"http localhost", map[string]string{"PORTIKO_ISSUER": "http://localhost:8200"}, ""},
		{"http 127.0.0.1", map[string]string{"PORTIKO_ISSUER": "http://127.0.0.1:8200"}, ""},
		{"http [::1]", map[string]string{"PORTIKO_ISSUER": "http://[::1]:8200"}, ""},
		{"https with a port", map[string]string{"PORTIKO_ISSUER": "https://accounts.example.com:8443"}, ""},
		{"trailing slash", map[string]string{"PORTIKO_ISSUER": "https://accounts.example.com/"}, "must not end with a slash"},
		{"relative", map[string]string{"PORTIKO_ISSUER": "accounts.example.com"}, "absolute URL"},
		{"path only", map[string]string{"PORTIKO_ISSUER": "/id"}, "absolute URL"},
		{"query", map[string]string{"PORTIKO_ISSUER": "https://accounts.example.com?x=1"}, "query or fragment"},
		{"fragment", map[string]string{"PORTIKO_ISSUER": "https://accounts.example.com#x"}, "query or fragment"},
		{"wrong scheme", map[string]string{"PORTIKO_ISSUER": "ftp://accounts.example.com"}, "https"},
		{"credentials", map[string]string{"PORTIKO_ISSUER": "https://u:p@accounts.example.com"}, "credentials"},
		{"STORAGE=json", map[string]string{"STORAGE": "json"}, "STORAGE=json"},
		{"webauthn vars set are harmless", map[string]string{"WEBAUTHN_RP_ID": "example.com", "WEBAUTHN_RP_ORIGIN": "https://x.example.com"}, ""},
		{"provider-side variables are ignored", map[string]string{"PORTIKO_DATABASE_URL": "postgres://x", "PORTIKO_TRUSTED_PROXIES": "garbage"}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			externalEnv(t)
			for k, v := range c.env {
				t.Setenv(k, v)
			}
			cfg, err := loadFromFile(noEnvFile)
			if c.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if !cfg.PortikoExternal() {
					t.Error("not in external mode")
				}
				if len(cfg.PortikoTrustedProxies) != 0 || cfg.PortikoDatabaseURL != "" {
					t.Errorf("provider-side settings were read in external mode: %+v", cfg)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("error = %v, want one containing %q", err, c.wantErr)
			}
		})
	}
}

// Outside external mode the WebAuthn variables stay required, and PORTIKO_CLIENT_ID
// is optional (default "shortlinks") or ignored.
func TestLoad_PortikoWebAuthnStillRequiredOtherwise(t *testing.T) {
	for _, enabled := range []string{"", "true"} {
		setRequired(t)
		t.Setenv("WEBAUTHN_RP_ID", "")
		t.Setenv("WEBAUTHN_RP_ORIGIN", "")
		t.Setenv("PORTIKO_ENABLED", enabled)
		t.Setenv("PORTIKO_CRYPTO_KEY", testPortikoKey)
		t.Setenv("PORTIKO_CLIENT_SECRET", testSecret)
		_, err := loadFromFile(noEnvFile)
		if err == nil || !strings.Contains(err.Error(), "WEBAUTHN_RP_ID") || !strings.Contains(err.Error(), "WEBAUTHN_RP_ORIGIN") {
			t.Errorf("PORTIKO_ENABLED=%q: error = %v, want both WebAuthn variables named", enabled, err)
		}
	}
}

// The embedded provider always uses "shortlinks"; PORTIKO_CLIENT_ID is ignored
// there, with a warning.
func TestLoad_PortikoEmbeddedClientID(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	defer slog.SetDefault(old)

	setRequired(t)
	t.Setenv("PORTIKO_ENABLED", "true")
	t.Setenv("PORTIKO_CRYPTO_KEY", testPortikoKey)
	t.Setenv("PORTIKO_CLIENT_SECRET", testSecret)
	cfg, err := loadFromFile(noEnvFile)
	if err != nil || cfg.PortikoClientID != "shortlinks" || cfg.PortikoExternal() || !cfg.PortikoActive() {
		t.Fatalf("default: %+v, %v", cfg, err)
	}
	if buf.Len() != 0 {
		t.Errorf("unexpected warning: %s", buf.String())
	}
	t.Setenv("PORTIKO_CLIENT_ID", "custom")
	if cfg, err = loadFromFile(noEnvFile); err != nil || cfg.PortikoClientID != "shortlinks" {
		t.Fatalf("override: %+v, %v", cfg, err)
	}
	if !strings.Contains(buf.String(), "PORTIKO_CLIENT_ID is ignored") {
		t.Errorf("no warning that PORTIKO_CLIENT_ID is ignored: %q", buf.String())
	}
}

// With neither switch set, nothing about Portiko is read: today's behavior.
func TestLoad_PortikoUnsetIsUnchanged(t *testing.T) {
	setRequired(t)
	t.Setenv("PORTIKO_CLIENT_ID", "stray")
	t.Setenv("PORTIKO_CLIENT_SECRET", "stray")
	cfg, err := loadFromFile(noEnvFile)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PortikoExternal() || cfg.PortikoActive() || cfg.PortikoClientID != "" || cfg.PortikoIssuer != "" {
		t.Errorf("Portiko settings were read: %+v", cfg)
	}
}

func TestLoad_PortikoExternalWarnsAboutProviderSideVariables(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	defer slog.SetDefault(old)

	externalEnv(t)
	if _, err := loadFromFile(noEnvFile); err != nil || buf.Len() != 0 {
		t.Fatalf("no provider-side variables: err=%v log=%q", err, buf.String())
	}
	t.Setenv("PORTIKO_DATABASE_URL", "postgres://x")
	t.Setenv("PORTIKO_TRUSTED_PROXIES", "127.0.0.1")
	if _, err := loadFromFile(noEnvFile); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"PORTIKO_DATABASE_URL", "PORTIKO_TRUSTED_PROXIES"} {
		if !strings.Contains(buf.String(), name) || !strings.Contains(buf.String(), "level=WARN") {
			t.Errorf("no warning naming %s in %q", name, buf.String())
		}
	}
}
