// Command external-dns-sig0lease-webhook is an external-dns webhook provider
// that publishes DNS records as SIG(0)-signed leases (RFC 9664) through a
// sig0lease proxy.
package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"codeberg.org/miekg/dns"
	"github.com/NetworkCommons/sig0lease/client"

	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/config"
	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/embedded"
	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/keys"
	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/kube"
	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/lease"
	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/metrics"
	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/provider"
	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/resolve"
	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/server"
)

const (
	name  = "external-dns-sig0lease-webhook"
	usage = `usage: ` + name + ` [--version] [keygen | NAME=value ...]

It serves the external-dns webhook API, configured by environment variables
(see the README). NAME=value arguments are defaults for variables that are not
set. keygen prints a new seed.
`
	// stopTimeout is how long requests may take to finish on shutdown.
	stopTimeout = 15 * time.Second
	// saveTimeout is how long the last save of the leases may take after that.
	// Kubernetes kills a pod 30 seconds after asking it to stop.
	saveTimeout  = 10 * time.Second
	readyTimeout = 3 * time.Second
)

// version is set at build time with -ldflags "-X main.version=X.Y.Z".
var version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

// run is main without the process exit: it returns the exit code.
func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { _, _ = io.WriteString(stderr, usage) }
	showVersion := fs.Bool("version", false, "print the version and exit")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	switch {
	case *showVersion:
		_, _ = fmt.Fprintf(stdout, "%s %s\n", name, version)
		return 0
	case fs.NArg() == 1 && fs.Arg(0) == "keygen":
		_, _ = fmt.Fprintln(stdout, keys.Generate())
		return 0
	}
	defaults := map[string]string{}
	for _, arg := range fs.Args() {
		variable, value, ok := strings.Cut(arg, "=")
		if !ok {
			fs.Usage()
			return 2
		}
		defaults[variable] = value
	}

	cfg, err := config.Load(func(variable string) string { return cmp.Or(getenv(variable), defaults[variable]) })
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "invalid configuration:\n%v\n", err)
		return 2
	}
	options := &slog.HandlerOptions{Level: cfg.LogLevel}
	var handler slog.Handler = slog.NewJSONHandler(stderr, options)
	if cfg.LogText {
		handler = slog.NewTextHandler(stderr, options)
	}
	log := slog.New(handler)
	if err := serve(ctx, cfg, log); err != nil {
		log.Error("stopped", "error", err)
		return 1
	}
	return 0
}

// serve runs the webhook until ctx ends or a listener fails.
func serve(ctx context.Context, cfg config.Config, log *slog.Logger) error {
	m := metrics.New(version)
	leases := lease.Config{
		Zones: cfg.Zones, Server: cfg.Server, Network: cfg.Network, Timeout: cfg.Timeout,
		Lease: cfg.Lease, KeyLease: cfg.KeyLease, Workers: cfg.Workers,
		Key: cfg.Seed.Key, Resolver: resolve.New(cfg.Resolver), Log: log, Metrics: m,
		Send: client.LiveTransport(cfg.Timeout),
	}
	var proxy *embedded.Proxy
	if cfg.Server == "" {
		var err error
		if proxy, err = newProxy(ctx, cfg, log); err != nil {
			return err
		}
		leases.Server, leases.Send, leases.Recover = "embedded", proxy.Send, proxy.Recover
	}
	manager := lease.New(leases)

	api, err := net.Listen("tcp", cfg.APIAddr)
	if err != nil {
		return err
	}
	health, err := net.Listen("tcp", cfg.HealthAddr)
	if err != nil {
		_ = api.Close()
		return err
	}
	// No write timeout: applying changes takes as long as the proxy needs.
	servers := map[*http.Server]net.Listener{
		{Handler: server.API(provider.New(cfg.Zones, manager, log), log), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: time.Minute}: api,
		{Handler: server.Ops(m.Handler(), ready(cfg, leases), cfg.ReadinessCache), ReadHeaderTimeout: 5 * time.Second}:                  health,
	}

	signalled := ctx
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var wg sync.WaitGroup
	for s, l := range servers {
		wg.Go(func() {
			if err := s.Serve(l); !errors.Is(err, http.ErrServerClosed) {
				cancel(fmt.Errorf("serve %s: %w", l.Addr(), err))
			}
		})
	}
	wg.Go(func() { manager.Run(ctx) })
	if proxy != nil {
		proxy.Start()
		wg.Go(func() { proxy.Run(ctx) })
	}
	log.Info("started", "version", version, "proxy", leases.Server, "upstream", cfg.Upstream, "zones", cfg.Zones,
		"api", api.Addr().String(), "health", health.Addr().String())

	<-ctx.Done()
	cause := context.Cause(ctx)
	stopping, done := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
	defer done()
	for s := range servers {
		if err := s.Shutdown(stopping); err != nil {
			log.Warn("a request did not finish", "error", err)
		}
	}
	wg.Wait()
	if proxy != nil {
		// Requests are done by now. Saving gets its own time, as they may have
		// used up theirs.
		saving, done := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
		defer done()
		if err := proxy.Close(saving); err != nil {
			log.Error("cannot save the leases", "error", err)
		}
	}
	if signalled.Err() == nil {
		return cause // a listener failed
	}
	log.Info("stopped; the records stay in DNS")
	return nil
}

// newProxy returns the sig0lease proxy to run inside the webhook.
func newProxy(ctx context.Context, cfg config.Config, log *slog.Logger) (*embedded.Proxy, error) {
	var backend embedded.Backend
	if cfg.StoreSecret == "" {
		log.Warn("leases are kept in memory only: hostnames removed while the webhook is down stay in DNS")
	} else {
		secret, err := kube.NewSecret(cfg.StoreSecret, cfg.ServiceAccountDir, os.Getenv)
		if err != nil {
			return nil, fmt.Errorf("SIG0LEASE_STORE_SECRET: %w", err)
		}
		backend = secret
	}
	return embedded.New(ctx, embedded.Config{
		Zones: cfg.Zones, Upstream: cfg.Upstream, KeysDir: cfg.ZoneKeysDir,
		Lease: cfg.Lease, TTL: cfg.TTL, Backend: backend, Log: log,
	})
}

// ready returns a check that the proxy, or the DNS server behind the embedded
// one, answers.
func ready(cfg config.Config, leases lease.Config) func(context.Context) error {
	send := leases.Send
	if cfg.Server != "" {
		send = client.LiveTransport(min(cfg.Timeout, readyTimeout))
	}
	return func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, readyTimeout)
		defer cancel()
		resp, err := send(ctx, cfg.Server, cfg.Network, dns.NewMsg(cfg.Zones[0], dns.TypeSOA))
		if err != nil {
			return fmt.Errorf("no answer from DNS: %w", err)
		}
		if resp.Rcode == dns.RcodeServerFailure {
			return fmt.Errorf("the DNS server of %s does not answer", cfg.Zones[0])
		}
		return nil
	}
}
