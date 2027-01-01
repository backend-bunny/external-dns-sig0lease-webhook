//go:build e2e

// Package e2e runs the webhook against the local stack, driven by
// external-dns's own client and planner: hack/e2e.sh.
package e2e

import (
	"bytes"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"codeberg.org/miekg/dns"
	"github.com/NetworkCommons/sig0lease/client"
	"sigs.k8s.io/external-dns/endpoint"
	"sigs.k8s.io/external-dns/pkg/apis/externaldns"
	"sigs.k8s.io/external-dns/plan"
	"sigs.k8s.io/external-dns/provider"
	"sigs.k8s.io/external-dns/provider/webhook"

	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/keys"
	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/resolve"
)

const leaseTime = 6 * time.Second

type stack struct {
	t        *testing.T
	bind     string
	binary   string
	seedFile string
	seed     string
	logs     bytes.Buffer
	cmd      *exec.Cmd
	provider provider.Provider
	ops      string
}

func newStack(t *testing.T) *stack {
	env := func(name string) string {
		v := os.Getenv(name)
		if v == "" {
			t.Fatalf("%s is not set: run through hack/e2e.sh", name)
		}
		return v
	}
	s := &stack{t: t, bind: "127.0.0.1:" + env("DEV_BIND_PORT"), binary: env("WEBHOOK_BINARY"), seed: keys.Generate()}
	s.seedFile = filepath.Join(t.TempDir(), "seed")
	if err := os.WriteFile(s.seedFile, []byte(s.seed), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if s.cmd != nil && s.cmd.ProcessState == nil {
			_ = s.cmd.Process.Kill()
			_ = s.cmd.Wait()
		}
		if t.Failed() {
			t.Logf("webhook log:\n%s", s.logs.String())
		}
	})
	return s
}

func freePort(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	return port
}

func (s *stack) start() {
	s.t.Helper()
	port := freePort(s.t)
	s.ops = "127.0.0.1:" + freePort(s.t)
	s.cmd = exec.Command(s.binary)
	s.cmd.Env = []string{
		"SIG0LEASE_SERVER=127.0.0.1:" + os.Getenv("DEV_PROXY_PORT"), "SIG0LEASE_ZONES=dev.test", "SIG0LEASE_SEED_FILE=" + s.seedFile,
		"SIG0LEASE_LEASE=" + leaseTime.String(), "SIG0LEASE_KEY_LEASE=" + leaseTime.String(), "SIG0LEASE_RESOLVER=" + s.bind,
		"SERVER_HOST=127.0.0.1", "SERVER_PORT=" + port, "HEALTH_SERVER_ADDR=" + s.ops, "LOG_LEVEL=debug",
	}
	s.cmd.Stderr = &s.logs
	if err := s.cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	s.eventually("the webhook is ready", func() bool {
		resp, err := http.Get("http://" + s.ops + "/readyz")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
	var err error
	s.provider, err = webhook.New(s.t.Context(), &externaldns.Config{
		WebhookProviderURL: "http://127.0.0.1:" + port, WebhookProviderReadTimeout: 10 * time.Second, WebhookProviderWriteTimeout: 20 * time.Second,
	}, nil)
	if err != nil {
		s.t.Fatal(err)
	}
}

// sync does what external-dns does on every interval with the noop registry,
// and returns how many changes it made.
func (s *stack) sync(desired ...*endpoint.Endpoint) (int, error) {
	s.t.Helper()
	current, err := s.provider.Records(s.t.Context())
	if err != nil {
		s.t.Fatal(err)
	}
	if desired, err = s.provider.AdjustEndpoints(desired); err != nil {
		s.t.Fatal(err)
	}
	c := (&plan.Plan{
		Policies: []plan.Policy{&plan.SyncPolicy{}}, Current: current, Desired: desired,
		DomainFilter:   endpoint.MatchAllDomainFilters{s.provider.GetDomainFilter()},
		ManagedRecords: []string{"A", "AAAA", "CNAME", "TXT", "SRV", "MX"},
	}).Calculate().Changes
	n := len(c.Create) + len(c.UpdateNew) + len(c.Delete)
	if n == 0 {
		return 0, nil
	}
	return n, s.provider.ApplyChanges(s.t.Context(), c)
}

func (s *stack) mustSync(desired ...*endpoint.Endpoint) int {
	s.t.Helper()
	n, err := s.sync(desired...)
	if err != nil {
		s.t.Fatal(err)
	}
	return n
}

// dig returns BIND's records of the type at name.
func (s *stack) dig(name, recordType string) []string {
	s.t.Helper()
	resp, err := client.New(s.bind, "tcp", 5*time.Second).Query(dns.NewMsg(name+".dev.test.", dns.StringToType[recordType]))
	if err != nil {
		s.t.Fatal(err)
	}
	out := []string{}
	for _, rr := range resp.Answer {
		if dns.RRToType(rr) == dns.StringToType[recordType] {
			out = append(out, rr.Data().String())
		}
	}
	slices.Sort(out)
	return out
}

func (s *stack) want(name, recordType string, want ...string) {
	s.t.Helper()
	if got := s.dig(name, recordType); !slices.Equal(got, want) && len(got)+len(want) > 0 {
		s.t.Errorf("%s %s: %q, want %q", name, recordType, got, want)
	}
}

func (s *stack) eventually(what string, ok func() bool) {
	s.t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if ok() {
			return
		}
	}
	s.t.Fatalf("timed out waiting until %s", what)
}

func ep(name, recordType string, targets ...string) *endpoint.Endpoint {
	return endpoint.NewEndpoint(name+".dev.test", recordType, targets...)
}

func TestWebhook(t *testing.T) {
	s := newStack(t)
	s.start()

	desired := func() []*endpoint.Endpoint {
		return []*endpoint.Endpoint{
			ep("app", "A", "192.0.2.1", "192.0.2.2"),
			ep("app", "AAAA", "2001:db8::1"),
			ep("app", "TXT", `say "hi"; \ there`),
			ep("app", "MX", "10 mail.example.net"),
			ep("_sip._tcp.app", "SRV", "1 2 5060 sip.example.net."),
			ep("*.app", "A", "192.0.2.3"),
			ep("alias", "CNAME", "app.dev.test"),         // a name this run registers
			ep("static", "CNAME", "ns.dev.test"),         // a name only DNS knows
			ep("deep.cluster", "CNAME", "a.example.net"), // stays a CNAME
			ep("brief", "A", "192.0.2.4"),
		}
	}
	if n := s.mustSync(desired()...); n != 10 {
		t.Errorf("first sync made %d changes, want 10", n)
	}
	check := func() {
		t.Helper()
		s.want("app", "A", "192.0.2.1", "192.0.2.2")
		s.want("app", "AAAA", "2001:db8::1")
		s.want("app", "TXT", `"say \"hi\"; \\ there"`)
		s.want("app", "MX", "10 mail.example.net.")
		s.want("_sip._tcp.app", "SRV", "1 2 5060 sip.example.net.")
		s.want("anything.app", "A", "192.0.2.3")
		s.want("alias", "A", "192.0.2.1", "192.0.2.2")
		s.want("alias", "AAAA", "2001:db8::1")
		s.want("static", "A", "127.0.0.1")
		s.want("deep.cluster", "CNAME", "a.example.net.")
		s.want("brief", "A", "192.0.2.4")
	}
	check()
	if n := s.mustSync(desired()...); n != 0 {
		t.Errorf("second sync made %d changes, want none", n)
	}

	t.Log("leases are refreshed")
	time.Sleep(2 * leaseTime)
	check()

	t.Log("changes reach DNS, also for names that follow another")
	eps := desired()
	eps[0].Targets = endpoint.Targets{"192.0.2.9"}
	eps[8].Targets = endpoint.Targets{"b.example.net"}
	if n := s.mustSync(eps[:9]...); n != 3 { // without "brief"
		t.Errorf("sync made %d changes, want 3", n)
	}
	s.want("app", "A", "192.0.2.9")
	s.want("app", "AAAA", "2001:db8::1")
	s.want("deep.cluster", "CNAME", "b.example.net.")
	s.want("brief", "A")
	s.want("brief", "KEY")
	s.eventually("the alias follows", func() bool { return slices.Equal(s.dig("alias", "A"), []string{"192.0.2.9"}) })

	t.Log("after a crash, old records are replaced")
	_ = s.cmd.Process.Kill()
	_ = s.cmd.Wait()
	s.start()
	eps = desired()
	eps[0].Targets = endpoint.Targets{"192.0.2.10"}
	eps[8] = ep("deep.cluster", "A", "192.0.2.11")
	s.mustSync(eps...)
	s.want("app", "A", "192.0.2.10")
	s.want("deep.cluster", "CNAME")
	s.want("deep.cluster", "A", "192.0.2.11")
	s.want("brief", "A", "192.0.2.4")

	t.Log("shutdown leaves the records until their leases end")
	if err := s.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := s.cmd.Wait(); err != nil {
		t.Errorf("exit after SIGTERM: %v", err)
	}
	s.want("app", "A", "192.0.2.10")
	s.eventually("everything expired", func() bool {
		return len(s.dig("app", "A"))+len(s.dig("app", "KEY"))+len(s.dig("alias", "A"))+len(s.dig("deep.cluster", "A")) == 0
	})

	raw, _ := base64.StdEncoding.DecodeString(s.seed)
	if log := s.logs.String(); strings.Contains(log, s.seed) || strings.Contains(log, string(raw)) {
		t.Error("the log contains the seed")
	}
}

// Two webhooks with different seeds: the second cannot take the first's name.
func TestNameHeldByAnotherKey(t *testing.T) {
	first, second := newStack(t), newStack(t)
	first.start()
	second.start()
	first.mustSync(ep("shared", "A", "192.0.2.1"))
	n, err := second.sync(ep("shared", "A", "192.0.2.66"), ep("free", "A", "192.0.2.67"))
	if n != 2 || !errors.Is(err, provider.SoftError) {
		t.Errorf("%d changes, error %v; want 2 and an error to retry", n, err)
	}
	first.want("shared", "A", "192.0.2.1")
	second.want("free", "A", "192.0.2.67") // not held back by the other
}

// Withdrawing records depends on telling "no such host" from a failed lookup.
func TestResolver(t *testing.T) {
	s := newStack(t)
	addrs, err := resolve.New(s.bind).Addresses(t.Context(), "ns.dev.test")
	if err != nil || len(addrs) != 1 || addrs[0].String() != "127.0.0.1" {
		t.Errorf("ns.dev.test: %v, %v", addrs, err)
	}
	for _, host := range []string{"missing.dev.test", "dev.test"} { // no name, no address
		if _, err := resolve.New(s.bind).Addresses(t.Context(), host); !errors.Is(err, resolve.ErrNotFound) {
			t.Errorf("%s: %v, want ErrNotFound", host, err)
		}
	}
	if _, err := resolve.New(s.bind).Addresses(t.Context(), "host.example.net"); err == nil || errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("a name the server refuses: %v, want another error than ErrNotFound", err)
	}
	if _, err := resolve.New("127.0.0.1:"+freePort(t)).Addresses(t.Context(), "ns.dev.test"); err == nil || errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("no server: %v, want another error than ErrNotFound", err)
	}
}
