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
	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/names"
)

// Config is the webhook's configuration.
type Config struct {
	Server   string         // the sig0lease proxy
	Network  client.Network // how to reach it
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
	if cfg.Server = value("SIG0LEASE_SERVER", ""); cfg.Server == "" {
		fail("SIG0LEASE_SERVER", errors.New("required: the sig0lease proxy's host:port"))
	} else if err := cfg.Network.CheckServer(cfg.Server); err != nil {
		fail("SIG0LEASE_SERVER", err)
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
