package lease

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"codeberg.org/miekg/dns"
	"github.com/NetworkCommons/sig0lease/client"
	leasepkg "github.com/NetworkCommons/sig0lease/pkg/lease"
	"github.com/NetworkCommons/sig0lease/pkg/sig0"
	"sigs.k8s.io/external-dns/endpoint"

	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/keys"
	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/metrics"
	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/names"
	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/resolve"
)

// fakeProxy is a sig0lease proxy and its DNS server in one: it checks
// signatures, lets the first key keep a name, and like BIND drops a CNAME next
// to a KEY without an error.
type fakeProxy struct {
	t *testing.T

	mu      sync.Mutex
	keys    map[string]string // owner -> public key
	zone    map[string]dns.RR // by leasepkg.RecordKey
	updates int
	granted uint32             // lease to grant, 0 for what is asked
	down    bool               // no answer, nothing applied
	deaf    bool               // no answer, but applied
	refuse  map[string]bool    // owners answered REFUSED
	sent    func(msg *dns.Msg) // called for each update
}

func newFakeProxy(t *testing.T) *fakeProxy {
	return &fakeProxy{t: t, keys: map[string]string{}, zone: map[string]dns.RR{}, refuse: map[string]bool{}}
}

func (p *fakeProxy) send(_ context.Context, _ string, _ client.Network, msg *dns.Msg) (*dns.Msg, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.down {
		return nil, errors.New("connection refused")
	}
	resp := &dns.Msg{}
	resp.Response = true
	if msg.Opcode == dns.OpcodeQuery {
		name, qtype := msg.Question[0].Header().Name, dns.RRToType(msg.Question[0])
		for _, rr := range p.zone {
			if t := dns.RRToType(rr); rr.Header().Name == name && (t == qtype || t == dns.TypeCNAME) {
				resp.Answer = append(resp.Answer, rr.Clone())
			}
		}
		return resp, nil
	}
	p.updates++
	if p.sent != nil {
		p.sent(msg)
	}

	var key *dns.KEY
	for _, rr := range msg.Ns {
		if k, ok := rr.(*dns.KEY); ok {
			key = k
		}
	}
	if key == nil {
		p.t.Error("an update has no KEY")
		return resp, nil
	}
	owner := key.Hdr.Name
	public := key.Clone().(*dns.KEY)
	public.Hdr.Class = dns.ClassINET
	if err := sig0.VerifySignature(msg, public); err != nil {
		p.t.Errorf("%s: bad signature: %v", owner, err)
	}
	if p.refuse[owner] {
		resp.Rcode = dns.RcodeRefused
		return resp, nil
	}
	if held := p.keys[owner]; held != "" && held != key.PublicKey {
		resp.Rcode = dns.RcodeYXDomain
		return resp, nil
	}
	if key.Hdr.Class == dns.ClassNONE {
		delete(p.keys, owner)
		maps.DeleteFunc(p.zone, func(_ string, rr dns.RR) bool {
			return rr.Header().Name == owner || strings.HasSuffix(rr.Header().Name, "."+owner)
		})
	} else {
		p.keys[owner] = key.PublicKey
	}
	for _, class := range []uint16{dns.ClassNONE, dns.ClassINET} { // deletes first
		for _, rr := range msg.Ns {
			if _, ok := rr.(*dns.KEY); ok || rr.Header().Class != class {
				continue
			}
			rr := rr.Clone()
			rr.Header().Class = dns.ClassINET
			switch {
			case class == dns.ClassNONE:
				delete(p.zone, leasepkg.RecordKey(rr))
			case dns.RRToType(rr) == dns.TypeCNAME && rr.Header().Name == owner:
			default:
				p.zone[leasepkg.RecordKey(rr)] = rr
			}
		}
	}
	if p.deaf {
		return nil, errors.New("timeout")
	}
	asked, err := leasepkg.FindAndDecode(msg)
	if err != nil {
		p.t.Errorf("%s: no lease in the update: %v", owner, err)
		return resp, nil
	}
	granted := asked.Lease
	if p.granted != 0 && granted != 0 {
		granted = p.granted
	}
	opt := &dns.OPT{Hdr: dns.Header{Name: "."}}
	if err := leasepkg.Encode8Byte(granted, *asked.KeyLease).Encode(opt); err != nil {
		p.t.Error(err)
	}
	resp.Extra = append(resp.Extra, opt)
	return resp, nil
}

// records lists the zone, without KEYs, as "name type data".
func (p *fakeProxy) records() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := []string{}
	for _, rr := range p.zone {
		out = append(out, fmt.Sprintf("%s %s %s", rr.Header().Name, dns.TypeToString[dns.RRToType(rr)], rr.Data()))
	}
	slices.Sort(out)
	return out
}

func (p *fakeProxy) set(change func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	change()
}

type fakeResolver struct {
	mu    sync.Mutex
	addrs map[string][]string
	err   error
}

func (r *fakeResolver) Addresses(_ context.Context, host string) ([]netip.Addr, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return nil, r.err
	}
	var out []netip.Addr
	for _, a := range r.addrs[host] {
		out = append(out, netip.MustParseAddr(a))
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s %w", host, resolve.ErrNotFound)
	}
	return out, nil
}

type fixture struct {
	*Manager
	proxy    *fakeProxy
	resolver *fakeResolver
	now      time.Time
}

func setup(t *testing.T) *fixture {
	f := &fixture{
		proxy:    newFakeProxy(t),
		resolver: &fakeResolver{addrs: map[string][]string{}},
		now:      time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC),
	}
	f.restart(t)
	return f
}

// restart replaces the Manager with a new one, as a restarted webhook has.
func (f *fixture) restart(t *testing.T) {
	seed, err := keys.ParseSeed(base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")))
	if err != nil {
		t.Fatal(err)
	}
	f.Manager = New(Config{
		Zones: names.Zones{"example.org."}, Server: "proxy.invalid:53", Timeout: time.Second,
		Lease: time.Hour, KeyLease: 24 * time.Hour, Workers: 4,
		Key: seed.Key, Resolver: f.resolver, Log: slog.New(slog.DiscardHandler), Metrics: metrics.New("test"),
		Send: f.proxy.send, Now: func() time.Time { return f.now },
	})
}

func (f *fixture) add(eps ...*endpoint.Endpoint) error {
	return f.Apply(context.Background(), Changes{Add: eps})
}

func (f *fixture) pass(d time.Duration) {
	f.now = f.now.Add(d)
	f.Refresh(context.Background())
}

func (f *fixture) wantZone(t *testing.T, want ...string) {
	t.Helper()
	if got := f.proxy.records(); !slices.Equal(got, want) {
		t.Errorf("zone:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

func (f *fixture) wantHeld(t *testing.T, want ...string) {
	t.Helper()
	got := []string{}
	for _, ep := range f.Endpoints() {
		got = append(got, ep.DNSName+" "+ep.RecordType+" "+ep.Targets.String())
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("held %q, want %q", got, want)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func ep(name, recordType string, targets ...string) *endpoint.Endpoint {
	return endpoint.NewEndpoint(name, recordType, targets...)
}

func TestApply(t *testing.T) {
	f := setup(t)
	must(t, f.add(
		ep("app.example.org", "A", "192.0.2.1"),
		ep("www.app.example.org", "CNAME", "app.example.org"),
		ep("other.example.org", "TXT", "hello"),
	))
	f.wantZone(t, `app.example.org. A 192.0.2.1`, `other.example.org. TXT "hello"`, `www.app.example.org. CNAME app.example.org.`)
	if f.proxy.updates != 2 {
		t.Errorf("%d updates, want one for each of the 2 names", f.proxy.updates)
	}

	must(t, f.Apply(context.Background(), Changes{
		Add:    []*endpoint.Endpoint{ep("app.example.org", "A", "192.0.2.2", "192.0.2.3")},
		Remove: []*endpoint.Endpoint{ep("app.example.org", "A", "192.0.2.1"), ep("other.example.org", "TXT", "hello")},
	}))
	f.wantZone(t, `app.example.org. A 192.0.2.2`, `app.example.org. A 192.0.2.3`, `www.app.example.org. CNAME app.example.org.`)
	f.wantHeld(t, "app.example.org A 192.0.2.2;192.0.2.3", "www.app.example.org CNAME app.example.org")
	if f.proxy.keys["other.example.org."] != "" {
		t.Error("the name without endpoints is still held")
	}
}

func TestFailuresStayApart(t *testing.T) {
	f := setup(t)
	f.proxy.keys["taken.example.org."] = "someone else's"
	f.proxy.refuse["refused.example.org."] = true
	err := f.add(ep("taken.example.org", "A", "192.0.2.1"), ep("refused.example.org", "A", "192.0.2.1"), ep("app.example.org", "A", "192.0.2.1"))
	if err == nil || !strings.Contains(err.Error(), "taken.example.org") || !strings.Contains(err.Error(), "refused.example.org") || strings.Contains(err.Error(), "app.") {
		t.Errorf("error %v, want the two names that failed", err)
	}
	f.wantZone(t, "app.example.org. A 192.0.2.1")
	f.wantHeld(t, "app.example.org A 192.0.2.1")
}

func TestFailedDeleteIsRetried(t *testing.T) {
	f := setup(t)
	must(t, f.add(ep("app.example.org", "A", "192.0.2.1")))
	remove := Changes{Remove: []*endpoint.Endpoint{ep("app.example.org", "A", "192.0.2.1")}}
	f.proxy.set(func() { f.proxy.down = true })
	if f.Apply(context.Background(), remove) == nil {
		t.Error("no error while the proxy is down")
	}
	f.wantHeld(t, "app.example.org A 192.0.2.1")
	f.proxy.set(func() { f.proxy.down = false })
	must(t, f.Apply(context.Background(), remove))
	f.wantHeld(t)
	f.wantZone(t)
}

// The proxy applied an update, but the answer was lost. Whatever comes next
// must not leave its records behind.
func TestLostAnswer(t *testing.T) {
	f := setup(t)
	f.proxy.set(func() { f.proxy.deaf = true })
	if f.add(ep("app.example.org", "A", "192.0.2.1")) == nil {
		t.Error("no error without an answer")
	}
	f.wantHeld(t)
	f.proxy.set(func() { f.proxy.deaf = false })
	must(t, f.add(ep("app.example.org", "A", "192.0.2.2")))
	f.wantZone(t, "app.example.org. A 192.0.2.2")

	f.proxy.set(func() { f.proxy.deaf = true })
	if f.add(ep("app.example.org", "A", "192.0.2.3")) == nil {
		t.Error("no error without an answer")
	}
	f.proxy.set(func() { f.proxy.deaf = false })
	f.pass(time.Hour - time.Minute) // refreshes what is held
	f.wantHeld(t, "app.example.org A 192.0.2.2")
	f.wantZone(t, "app.example.org. A 192.0.2.2")
}

func TestRestartReplacesOldRecords(t *testing.T) {
	f := setup(t)
	must(t, f.add(ep("app.example.org", "A", "192.0.2.1"), ep("x.app.example.org", "CNAME", "a.example.net"), ep("same.example.org", "A", "192.0.2.9")))
	f.restart(t)
	f.wantHeld(t)
	must(t, f.add(ep("app.example.org", "A", "192.0.2.2"), ep("x.app.example.org", "A", "192.0.2.3"), ep("same.example.org", "A", "192.0.2.9")))
	f.wantZone(t, "app.example.org. A 192.0.2.2", "same.example.org. A 192.0.2.9", "x.app.example.org. A 192.0.2.3")
}

func TestRefreshFollowsTheGrantedLease(t *testing.T) {
	f := setup(t)
	f.proxy.granted = 600
	must(t, f.add(ep("app.example.org", "A", "192.0.2.1")))
	f.pass(479 * time.Second)
	if f.proxy.updates != 1 {
		t.Errorf("refreshed before 80%% of the granted lease")
	}
	f.pass(32 * time.Second) // 511s: past 85%
	if f.proxy.updates != 2 {
		t.Errorf("%d updates, want a refresh by 85%% of the granted lease", f.proxy.updates)
	}
	f.pass(time.Second)
	if f.proxy.updates != 2 {
		t.Error("refreshed again at once")
	}
}

func TestRefreshBacksOffThenGivesUp(t *testing.T) {
	f := setup(t)
	must(t, f.add(ep("app.example.org", "A", "192.0.2.1")))
	attempts := 0
	f.proxy.down = true
	f.cfg.Send = func(context.Context, string, client.Network, *dns.Msg) (*dns.Msg, error) {
		attempts++
		return nil, errors.New("connection refused")
	}
	for range 3599 {
		f.pass(time.Second)
	}
	f.wantHeld(t, "app.example.org A 192.0.2.1")
	if attempts < 5 || attempts > 12 {
		t.Errorf("%d attempts in the last fifth of an hour's lease", attempts)
	}
	f.pass(maxBackoff)
	f.wantHeld(t) // so that external-dns creates it again
}

func TestRefreshLosesNameToAnotherKey(t *testing.T) {
	f := setup(t)
	must(t, f.add(ep("app.example.org", "A", "192.0.2.1")))
	f.proxy.keys["app.example.org."] = "someone else's"
	f.pass(55 * time.Minute)
	f.wantHeld(t)
}

func TestFlattenedCNAME(t *testing.T) {
	f := setup(t)
	f.resolver.addrs["lb.example.net."] = []string{"192.0.2.1", "2001:db8::1"}
	must(t, f.add(ep("app.example.org", "CNAME", "lb.example.net")))
	f.wantZone(t, "app.example.org. A 192.0.2.1", "app.example.org. AAAA 2001:db8::1")
	f.wantHeld(t, "app.example.org CNAME lb.example.net") // as external-dns asked

	t.Run("follows the target on refresh", func(t *testing.T) {
		f.resolver.addrs["lb.example.net."] = []string{"192.0.2.2"}
		f.pass(55 * time.Minute)
		f.wantZone(t, "app.example.org. A 192.0.2.2")
	})
	t.Run("keeps the addresses when the lookup fails", func(t *testing.T) {
		f.resolver.err = errors.New("timeout")
		f.pass(55 * time.Minute)
		f.wantZone(t, "app.example.org. A 192.0.2.2")
		f.wantHeld(t, "app.example.org CNAME lb.example.net")
		if at := f.get("app.example.org.").refresh; !at.After(f.now.Add(40 * time.Minute)) {
			t.Error("the lease was not refreshed")
		}
		f.resolver.err = nil
	})
	t.Run("withdraws them when the target is gone", func(t *testing.T) {
		delete(f.resolver.addrs, "lb.example.net.")
		f.pass(55 * time.Minute)
		f.wantZone(t)
		f.wantHeld(t)
	})
}

func TestFlattenedCNAMEFailures(t *testing.T) {
	f := setup(t)
	if f.add(ep("app.example.org", "CNAME", "gone.example.net"), ep("x.app.example.org", "A", "192.0.2.5")) == nil {
		t.Error("no error for a target without addresses")
	}
	f.wantZone(t, "x.app.example.org. A 192.0.2.5") // the rest of the name is published

	if f.add(ep("self.example.org", "CNAME", "self.example.org")) == nil {
		t.Error("no error for a CNAME to itself")
	}

	// A failed lookup must not replace what works.
	must(t, f.add(ep("live.example.org", "A", "192.0.2.6")))
	f.resolver.err = errors.New("timeout")
	err := f.Apply(context.Background(), Changes{
		Remove: []*endpoint.Endpoint{ep("live.example.org", "A", "192.0.2.6")},
		Add:    []*endpoint.Endpoint{ep("live.example.org", "CNAME", "lb.example.net")},
	})
	if err == nil {
		t.Error("no error for a failed lookup")
	}
	f.wantHeld(t, "live.example.org A 192.0.2.6", "x.app.example.org A 192.0.2.5")
}

// The target is one of our own names, which DNS may not show yet.
func TestFlattenedCNAMEToOwnName(t *testing.T) {
	f := setup(t)
	must(t, f.add(ep("app.example.org", "CNAME", "ingress.example.org"), ep("ingress.example.org", "A", "192.0.2.1")))
	f.wantZone(t, "app.example.org. A 192.0.2.1", "ingress.example.org. A 192.0.2.1")

	must(t, f.add(ep("ingress.example.org", "A", "192.0.2.2")))
	f.pass(time.Second) // not due, but its target changed
	f.wantZone(t, "app.example.org. A 192.0.2.2", "ingress.example.org. A 192.0.2.2")
	updates := f.proxy.updates
	f.pass(time.Second)
	if f.proxy.updates != updates {
		t.Error("refreshed again without a change")
	}
}

// No update may put a CNAME at a key's own name: the server would drop it and
// still report success.
func TestNeverSendsCNAMEAtOwner(t *testing.T) {
	f := setup(t)
	f.resolver.addrs["lb.example.net."] = []string{"192.0.2.1"}
	f.proxy.sent = func(msg *dns.Msg) {
		for _, rr := range msg.Ns {
			if _, ok := rr.(*dns.CNAME); ok && strings.Count(rr.Header().Name, ".") == 3 {
				t.Errorf("sent %s", rr)
			}
		}
	}
	must(t, f.add(ep("app.example.org", "CNAME", "lb.example.net"), ep("x.app.example.org", "CNAME", "lb.example.net")))
	f.wantZone(t, "app.example.org. A 192.0.2.1", "x.app.example.org. CNAME lb.example.net.")
}

func TestConcurrentUse(t *testing.T) {
	f := setup(t)
	f.cfg.Now = time.Now
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for j := range 10 {
				_ = f.add(ep(fmt.Sprintf("n%d.example.org", j), "A", fmt.Sprintf("192.0.2.%d", i+1)))
			}
		})
		wg.Go(func() {
			for range 10 {
				f.Refresh(context.Background())
				f.Endpoints()
			}
		})
	}
	wg.Wait()
	if got := len(f.proxy.records()); got != 10 {
		t.Errorf("%d records, want one for each of the 10 names", got)
	}
}
