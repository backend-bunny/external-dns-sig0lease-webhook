package config

import (
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NetworkCommons/sig0lease/client"

	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/keys"
)

func seedFile(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "seed")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func load(env map[string]string) (Config, error) {
	return Load(func(name string) string { return env[name] })
}

func TestDefaults(t *testing.T) {
	cfg, err := load(map[string]string{
		"SIG0LEASE_SERVER":    "proxy.example.org:53",
		"SIG0LEASE_ZONES":     "example.org, dev.example.org",
		"SIG0LEASE_SEED_FILE": seedFile(t, keys.Generate()+"\n"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Network != client.NetworkTCP || len(cfg.Zones) != 2 || cfg.Lease != time.Hour || cfg.KeyLease != 168*time.Hour ||
		cfg.APIAddr != "localhost:8888" || cfg.HealthAddr != ":8080" || cfg.LogLevel != slog.LevelInfo || cfg.LogText || cfg.Workers != 4 {
		t.Errorf("unexpected defaults: %+v", cfg)
	}
}

func TestModes(t *testing.T) {
	seed := seedFile(t, keys.Generate())
	for _, tt := range []struct {
		name   string
		env    map[string]string
		errors string // the variable blamed, or ""
	}{
		{"external", map[string]string{"SIG0LEASE_SERVER": "proxy.example.org:53"}, ""},
		{"embedded", map[string]string{"SIG0LEASE_UPSTREAM": "ns.example.org:53", "SIG0LEASE_ZONE_KEYS_DIR": "/keys"}, ""},
		{"neither", nil, "SIG0LEASE_UPSTREAM:"},
		{"both", map[string]string{"SIG0LEASE_SERVER": "proxy.example.org:53", "SIG0LEASE_UPSTREAM": "ns.example.org:53"}, "SIG0LEASE_UPSTREAM:"},
		{"no zone key", map[string]string{"SIG0LEASE_UPSTREAM": "ns.example.org:53"}, "SIG0LEASE_ZONE_KEYS_DIR:"},
		{"no port", map[string]string{"SIG0LEASE_UPSTREAM": "ns.example.org", "SIG0LEASE_ZONE_KEYS_DIR": "/keys"}, "SIG0LEASE_UPSTREAM:"},
	} {
		env := map[string]string{"SIG0LEASE_ZONES": "example.org", "SIG0LEASE_SEED_FILE": seed}
		maps.Copy(env, tt.env)
		_, err := load(env)
		if (err == nil) != (tt.errors == "") || (err != nil && !strings.HasPrefix(err.Error(), tt.errors)) {
			t.Errorf("%s: error %v, want one for %q", tt.name, err, tt.errors)
		}
	}
}

func TestErrorsNameEveryProblem(t *testing.T) {
	secret := "not-a-seed-but-still-secret"
	_, err := load(map[string]string{
		"SIG0LEASE_SERVER": "proxy.example.org", "SIG0LEASE_ZONES": "*.example.org",
		"SIG0LEASE_SEED_FILE": seedFile(t, secret), "SIG0LEASE_LEASE": "2h", "SIG0LEASE_KEY_LEASE": "1h",
		"SIG0LEASE_TIMEOUT": "20", "SIG0LEASE_WORKERS": "0", "SIG0LEASE_RESOLVER": "192.0.2.53",
		"LOG_LEVEL": "loud", "LOG_FORMAT": "xml",
	})
	if err == nil {
		t.Fatal("no error")
	}
	for _, name := range []string{"SIG0LEASE_SERVER", "SIG0LEASE_ZONES", "SIG0LEASE_SEED_FILE", "SIG0LEASE_LEASE",
		"SIG0LEASE_TIMEOUT", "SIG0LEASE_WORKERS", "SIG0LEASE_RESOLVER", "LOG_LEVEL", "LOG_FORMAT"} {
		if !strings.Contains(err.Error(), name+":") {
			t.Errorf("no error for %s in:\n%v", name, err)
		}
	}
	if strings.Contains(err.Error(), secret) {
		t.Error("the error quotes the seed file")
	}
}
