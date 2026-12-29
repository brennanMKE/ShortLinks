package config

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

func TestLoad_Workspaces(t *testing.T) {
	sum := func(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }
	external := map[string]string{"PORTIKO_ISSUER": "https://accounts.example.com", "PORTIKO_CLIENT_ID": "x"}
	embedded := map[string]string{"PORTIKO_ENABLED": "true"}
	const digest = "WORKSPACES_PROVISIONING_TOKEN_SHA256"
	for _, c := range []struct {
		name   string
		mode   map[string]string
		on     string
		digest string
		hashes int
		err    string // "" means it loads
	}{
		{"off by default", nil, "", "", 0, ""},
		{"off ignores the digest", nil, "false", "nonsense", 0, ""},
		{"external provider", external, "true", sum("a"), 1, ""},
		{"embedded provider", embedded, "true", sum("a"), 1, ""},
		{"two digests", external, "1", sum("a") + ", " + sum("b"), 2, ""},
		{"no provider", nil, "true", sum("a"), 0, "needs sign-in through Portiko"},
		{"no digest", external, "true", "", 0, digest},
		{"three digests", external, "true", sum("a") + "," + sum("b") + "," + sum("c"), 0, digest},
		{"the token itself", external, "true", "my-token", 0, digest},
		{"digest of nothing", external, "true", sum(""), 0, digest},
		{"not a boolean", external, "yes please", sum("a"), 0, "invalid boolean for WORKSPACES_ENABLED"},
	} {
		t.Run(c.name, func(t *testing.T) {
			setRequired(t)
			t.Setenv("PORTIKO_CRYPTO_KEY", strings.Repeat("ab", 32))
			t.Setenv("PORTIKO_CLIENT_SECRET", "0123456789abcdef0123")
			for k, v := range c.mode {
				t.Setenv(k, v)
			}
			t.Setenv("WORKSPACES_ENABLED", c.on)
			t.Setenv(digest, c.digest)
			cfg, err := loadFromFile(noEnvFile)
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Fatalf("err = %v; want %q", err, c.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(cfg.WorkspacesProvisioningHashes) != c.hashes || cfg.WorkspacesEnabled != (c.hashes > 0) {
				t.Errorf("enabled=%t hashes=%d; want %d", cfg.WorkspacesEnabled, len(cfg.WorkspacesProvisioningHashes), c.hashes)
			}
		})
	}
}
