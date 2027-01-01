// Package config reads the webhook's settings from the environment.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/NetworkCommons/sig0lease/client"

	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/keys"
	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/kube"
	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/names"
)

// Config is the webhook's configuration.
type Config struct {
	// Server is the sig0lease proxy, or empty to run one inside the webhook.
	Server  string
	Network client.Network // how to reach Server

	// The embedded proxy's settings.
	Upstream    string        // the authoritative server, "host:port"
	ZoneKeysDir string        // the key pairs that may update the zones
	TTL         time.Duration // of every record
	StoreSecret string        // the Secret that keeps the leases; empty for none
	// ServiceAccountDir is where the pod's service account is mounted.
	ServiceAccountDir string

	Zones    names.Zones
	Seed     keys.Seed
	Lease    time.Duration
	KeyLease time.Duration
	Timeout  time.Duration // of one request to the proxy
	Workers  int
	Resolver string // for CNAME targets; empty for the system's

	APIAddr        string
	HealthAddr     string
	ReadinessCache time.Duration
	LogLevel       slog.Level
	LogText        bool
}

// Load reads the configuration. getenv is os.Getenv. The error lists every
// problem, not just the first.
func Load(getenv func(string) string) (Config, error) {
	var cfg Config
	var errs []error
	fail := func(name string, err error) { errs = append(errs, fmt.Errorf("%s: %w", name, err)) }
	value := func(name, fallback string) string {
		if v := strings.TrimSpace(getenv(name)); v != "" {
			return v
		}
		return fallback
	}
	duration := func(name string, fallback, least time.Duration) time.Duration {
		d, err := time.ParseDuration(value(name, fallback.String()))
		if err != nil {
			fail(name, errors.New("want a duration such as 30s or 1h"))
		} else if d < least || d/time.Second > math.MaxUint32 {
			fail(name, fmt.Errorf("must be at least %s and fit 32 bits of seconds", least))
		}
		return d
	}

	var err error
	if cfg.Network, err = client.ParseNetwork(value("SIG0LEASE_TRANSPORT", "tcp")); err != nil {
		fail("SIG0LEASE_TRANSPORT", err)
	}
	cfg.Server = value("SIG0LEASE_SERVER", "")
	cfg.Upstream = value("SIG0LEASE_UPSTREAM", "")
	cfg.ZoneKeysDir = value("SIG0LEASE_ZONE_KEYS_DIR", "")
	cfg.StoreSecret = value("SIG0LEASE_STORE_SECRET", "")
	cfg.ServiceAccountDir = value("SERVICE_ACCOUNT_DIR", kube.ServiceAccountDir)
	cfg.TTL = duration("SIG0LEASE_TTL", 5*time.Minute, time.Second)
	switch {
	case cfg.Server != "" && cfg.Upstream != "":
		fail("SIG0LEASE_UPSTREAM", errors.New("cannot be used with SIG0LEASE_SERVER: give the DNS server to update, or the sig0lease proxy that does it"))
	case cfg.Server != "":
		if err := cfg.Network.CheckServer(cfg.Server); err != nil {
			fail("SIG0LEASE_SERVER", err)
		}
	case cfg.Upstream == "":
		fail("SIG0LEASE_UPSTREAM", errors.New("required: the host:port of the DNS server to update, unless SIG0LEASE_SERVER gives a sig0lease proxy"))
	default:
		if err := client.CheckHostPort(cfg.Upstream); err != nil {
			fail("SIG0LEASE_UPSTREAM", err)
		}
		if cfg.ZoneKeysDir == "" {
			fail("SIG0LEASE_ZONE_KEYS_DIR", errors.New("required with SIG0LEASE_UPSTREAM: a directory with the key that may update each zone"))
		}
	}
	if cfg.Zones, err = names.ParseZones(strings.Split(value("SIG0LEASE_ZONES", ""), ",")); err != nil {
		fail("SIG0LEASE_ZONES", err)
	}
	if path := value("SIG0LEASE_SEED_FILE", ""); path == "" {
		fail("SIG0LEASE_SEED_FILE", errors.New("required: a file with the seed the keygen command printed"))
	} else if text, err := os.ReadFile(path); err != nil { //nolint:gosec // the operator's own path
		fail("SIG0LEASE_SEED_FILE", err)
	} else if cfg.Seed, err = keys.ParseSeed(string(text)); err != nil {
		fail("SIG0LEASE_SEED_FILE", err)
	}
	cfg.Lease = duration("SIG0LEASE_LEASE", time.Hour, 5*time.Second)
	cfg.KeyLease = duration("SIG0LEASE_KEY_LEASE", 7*24*time.Hour, 5*time.Second)
	if cfg.Lease > cfg.KeyLease {
		fail("SIG0LEASE_LEASE", errors.New("must not be longer than SIG0LEASE_KEY_LEASE"))
	}
	cfg.Timeout = duration("SIG0LEASE_TIMEOUT", 20*time.Second, time.Second)
	if cfg.Workers, err = strconv.Atoi(value("SIG0LEASE_WORKERS", "4")); err != nil || cfg.Workers < 1 {
		fail("SIG0LEASE_WORKERS", errors.New("want a number, at least 1"))
	}
	if cfg.Resolver = value("SIG0LEASE_RESOLVER", ""); cfg.Resolver != "" {
		if err := client.CheckHostPort(cfg.Resolver); err != nil {
			fail("SIG0LEASE_RESOLVER", err)
		}
	}

	cfg.APIAddr = net.JoinHostPort(value("SERVER_HOST", "localhost"), value("SERVER_PORT", "8888"))
	cfg.HealthAddr = value("HEALTH_SERVER_ADDR", ":8080")
	cfg.ReadinessCache = duration("READINESS_CACHE_TTL", 30*time.Second, 0)
	if err := cfg.LogLevel.UnmarshalText([]byte(value("LOG_LEVEL", "info"))); err != nil {
		fail("LOG_LEVEL", errors.New("want debug, info, warn or error"))
	}
	switch value("LOG_FORMAT", "json") {
	case "json":
	case "text":
		cfg.LogText = true
	default:
		fail("LOG_FORMAT", errors.New("want json or text"))
	}
	return cfg, errors.Join(errs...)
}
