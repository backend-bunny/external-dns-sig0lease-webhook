// Package lease keeps names registered with a sig0lease proxy.
//
// Every name is held by its own key and changes in one atomic update. The
// Manager keeps what it registered in memory only: after a restart external-dns
// sends everything again, which the proxy takes as a refresh.
package lease

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"codeberg.org/miekg/dns"
	"github.com/NetworkCommons/sig0lease/client"
	"github.com/NetworkCommons/sig0lease/client/rfc9664"
	"github.com/NetworkCommons/sig0lease/pkg/dnsmsg"
	"github.com/NetworkCommons/sig0lease/pkg/keyrec"
	"golang.org/x/sync/errgroup"
	"sigs.k8s.io/external-dns/endpoint"

	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/metrics"
	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/names"
	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/records"
	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/resolve"
)

const (
	minBackoff = 5 * time.Second
	maxBackoff = 5 * time.Minute
)

// Resolver looks up the addresses of a host. Its error is resolve.ErrNotFound
// when DNS says that there are none.
type Resolver interface {
	Addresses(ctx context.Context, host string) ([]netip.Addr, error)
}

// Config configures a Manager. Recover, Send and Now are optional.
type Config struct {
	Zones    names.Zones
	Server   string // the proxy, "host:port", or a URL for DoH
	Network  client.Network
	Timeout  time.Duration // of one request to the proxy
	Lease    time.Duration
	KeyLease time.Duration
	Workers  int // how many names are updated at once
	Key      func(owner string) (*keyrec.LoadedKey, error)
	Resolver Resolver
	Log      *slog.Logger
	Metrics  *metrics.Metrics

	// Recover, if set, is called before a name is first updated, with the
	// records in DNS at it: the embedded proxy restores a lease it lost.
	Recover func(ctx context.Context, owner string, key *dns.KEY, published []dns.RR) error

	Send client.Transport // default: the network
	Now  func() time.Time // default: time.Now
}

// Changes are the endpoints to add and to remove. An endpoint to add replaces
// the one with its name and type.
type Changes struct {
	Add    []*endpoint.Endpoint
	Remove []*endpoint.Endpoint
}

// registration is what the proxy granted a name. It is never modified, only
// replaced.
type registration struct {
	endpoints []*endpoint.Endpoint
	records   []dns.RR
	addresses map[string][]netip.Addr // of the CNAME targets published as addresses
	expires   time.Time
	refresh   time.Time
	failures  int // refreshes failed since the last success
}

// Manager registers names and refreshes their leases.
type Manager struct {
	cfg Config

	apply sync.Mutex // held during Apply

	mu   sync.Mutex // guards the fields below
	held map[string]*registration
	// uncertain are records that may be in the zone: what a failed update tried
	// to register. The next update deletes those it does not register.
	uncertain map[string][]dns.RR
	// wake are names to refresh now: a CNAME target of theirs changed.
	wake  map[string]bool
	locks map[string]*sync.Mutex // one per name, held while it is updated
}

// New returns a Manager that holds nothing yet.
func New(cfg Config) *Manager {
	if cfg.Send == nil {
		cfg.Send = client.LiveTransport(cfg.Timeout)
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Manager{
		cfg:       cfg,
		held:      map[string]*registration{},
		uncertain: map[string][]dns.RR{},
		wake:      map[string]bool{},
		locks:     map[string]*sync.Mutex{},
	}
}

// Endpoints returns the endpoints registered now.
func (m *Manager) Endpoints() []*endpoint.Endpoint {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []*endpoint.Endpoint{}
	for _, owner := range slices.Sorted(maps.Keys(m.held)) {
		for _, ep := range m.held[owner].endpoints {
			out = append(out, ep.DeepCopy())
		}
	}
	return out
}

// Flattened reports whether ep is a CNAME at the name its key is at. Servers
// keep no CNAME next to a KEY, and BIND drops it without an error, so the
// target's addresses are published instead.
func Flattened(ep *endpoint.Endpoint, owner string) bool {
	return ep.RecordType == endpoint.RecordTypeCNAME && names.Fqdn(ep.DNSName) == owner
}

// Apply registers the changes. A name that fails does not stop the others;
// the error says which ones failed.
func (m *Manager) Apply(ctx context.Context, changes Changes) error {
	m.apply.Lock()
	defer m.apply.Unlock()

	type edit struct{ add, remove []*endpoint.Endpoint }
	edits := map[string]*edit{}
	var errs []error
	group := func(eps []*endpoint.Endpoint, put func(*edit, *endpoint.Endpoint)) {
		for _, ep := range eps {
			owner, err := m.cfg.Zones.Owner(ep.DNSName)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if edits[owner] == nil {
				edits[owner] = &edit{}
			}
			put(edits[owner], ep)
		}
	}
	group(changes.Remove, func(e *edit, ep *endpoint.Endpoint) { e.remove = append(e.remove, ep) })
	group(changes.Add, func(e *edit, ep *endpoint.Endpoint) { e.add = append(e.add, ep) })

	// Names that need another name's addresses go last, as that name may be
	// registered by the same changes.
	var first, last []string
	for owner, e := range edits {
		if slices.ContainsFunc(e.add, func(ep *endpoint.Endpoint) bool { return Flattened(ep, owner) }) {
			last = append(last, owner)
		} else {
			first = append(first, owner)
		}
	}
	for _, owners := range [][]string{first, last} {
		errs = append(errs, m.each(owners, func(owner string) error {
			defer m.lock(owner)()
			current := m.get(owner)
			var endpoints []*endpoint.Endpoint
			if current != nil {
				endpoints = current.endpoints
			}
			return m.update(ctx, owner, current, merge(endpoints, edits[owner].add, edits[owner].remove))
		}))
	}
	return errors.Join(errs...)
}

// merge returns current without remove, and with add replacing what has the
// same name and type.
func merge(current, add, remove []*endpoint.Endpoint) []*endpoint.Endpoint {
	key := func(ep *endpoint.Endpoint) string { return names.Fqdn(ep.DNSName) + " " + ep.RecordType }
	byKey := map[string]*endpoint.Endpoint{}
	for _, ep := range current {
		byKey[key(ep)] = ep
	}
	for _, ep := range remove {
		delete(byKey, key(ep))
	}
	for _, ep := range add {
		byKey[key(ep)] = ep.DeepCopy()
	}
	out := make([]*endpoint.Endpoint, 0, len(byKey))
	for _, k := range slices.Sorted(maps.Keys(byKey)) {
		out = append(out, byKey[k])
	}
	return out
}

// Run refreshes leases until ctx ends. It leaves them in place then, so that
// the names stay up while the webhook restarts.
func (m *Manager) Run(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.Refresh(ctx)
		}
	}
}

// Refresh refreshes the names that are due.
func (m *Manager) Refresh(ctx context.Context) {
	now := m.cfg.Now()
	m.mu.Lock()
	var due []string
	for owner, reg := range m.held {
		if m.wake[owner] || !now.Before(reg.refresh) {
			due = append(due, owner)
		}
	}
	clear(m.wake)
	m.mu.Unlock()
	_ = m.each(due, func(owner string) error {
		m.refresh(ctx, owner)
		return nil
	})
}

func (m *Manager) refresh(ctx context.Context, owner string) {
	defer m.lock(owner)()
	current := m.get(owner)
	if current == nil || ctx.Err() != nil {
		return
	}
	err := m.update(ctx, owner, current, current.endpoints)
	if err != nil {
		m.cfg.Log.Warn("refresh failed", "name", owner, "error", err)
	}
	if m.get(owner) != current {
		return // refreshed, if only in part, or lost to another key
	}
	now := m.cfg.Now()
	if !now.Before(current.expires) {
		m.cfg.Log.Error("lease ran out", "name", owner)
		m.cfg.Metrics.Lost.Inc()
		m.set(owner, nil)
		return
	}
	next := *current
	// Short leases need retries within their last fifth.
	first := min(minBackoff, max(time.Second, m.cfg.Lease/20))
	next.refresh = now.Add(min(maxBackoff, first<<min(next.failures, 10)))
	next.failures++
	m.set(owner, &next)
}

// update makes endpoints what owner has registered, in one request. The caller
// holds owner's lock. On failure the registration stays as it was.
func (m *Manager) update(ctx context.Context, owner string, current *registration, endpoints []*endpoint.Endpoint) error {
	next := &registration{addresses: map[string][]netip.Addr{}}
	var unresolved error // endpoints left out, while the others are registered
	for _, ep := range endpoints {
		var rrs []dns.RR
		var err error
		if Flattened(ep, owner) {
			rrs, err = m.flatten(ctx, owner, ep, current, next.addresses)
			if err != nil && !errors.Is(err, resolve.ErrNotFound) && current != nil {
				return err // a failed lookup must not take down what is registered
			}
		} else {
			rrs, err = records.FromEndpoint(ep)
		}
		if err != nil {
			unresolved = errors.Join(unresolved, err)
			continue
		}
		next.endpoints = append(next.endpoints, ep)
		next.records = append(next.records, rrs...)
	}
	next.records = records.Unique(next.records)

	m.mu.Lock()
	before := slices.Clone(m.uncertain[owner])
	m.mu.Unlock()
	if current != nil {
		before = append(before, current.records...)
	} else if len(next.records) > 0 {
		published := m.published(ctx, next.records)
		before = append(before, published...)
		if err := m.recover(ctx, owner, published); err != nil {
			m.cfg.Log.Warn("cannot recover a lost lease", "name", owner, "error", err)
		}
	}
	if len(next.records) == 0 && len(before) == 0 {
		return unresolved
	}
	if err := m.send(ctx, owner, next, before); err != nil {
		return errors.Join(err, unresolved)
	}
	if current != nil {
		before = current.records
	}
	m.wakeDependents(owner, before, next.records)
	return unresolved
}

// send registers next, or frees owner when next has no records, and stores the
// result.
func (m *Manager) send(ctx context.Context, owner string, next *registration, before []dns.RR) error {
	key, err := m.cfg.Key(owner)
	if err != nil {
		return err
	}
	gone := records.Unique(rfc9664.Diff(before, next.records))
	c, err := rfc9664.NewClient(rfc9664.Config{
		Name: owner, Key: key, Records: next.records, Gone: gone,
		RequestedLease: seconds(m.cfg.Lease), RequestedKeyLease: seconds(m.cfg.KeyLease),
		Server: m.cfg.Server, Network: m.cfg.Network, Timeout: m.cfg.Timeout, Send: m.cfg.Send,
	})
	if err != nil {
		return err
	}

	// The lease counts from when the request is sent (RFC 9664 section 5.2).
	sent := m.cfg.Now()
	started := time.Now()
	operation := "register"
	var resp *dns.Msg
	var outcome client.Outcome
	if len(next.records) == 0 {
		operation = "deregister"
		resp, outcome, err = c.Deregister(ctx, false)
	} else {
		resp, outcome, err = c.Register(ctx)
	}
	result := outcome.String()
	if err != nil {
		result = "error"
	}
	m.cfg.Metrics.Update(operation, result, time.Since(started))

	switch {
	case err != nil:
		m.keepUncertain(owner, before, next.records)
		return fmt.Errorf("%s %s: %w", operation, owner, err)
	case outcome == client.OutcomeConflict:
		// Nothing at the name is ours any more.
		if m.get(owner) != nil {
			m.cfg.Metrics.Lost.Inc()
		}
		m.set(owner, nil)
		if operation == "deregister" {
			return nil
		}
		return fmt.Errorf("register %s: another key holds the name until its lease ends", owner)
	case outcome != client.OutcomeSuccess:
		m.keepUncertain(owner, before, next.records)
		return fmt.Errorf("%s %s: the proxy answered %s", operation, owner, client.DescribeAnswer(resp, outcome))
	}

	if operation == "deregister" {
		m.set(owner, nil)
		m.cfg.Log.Info("deregistered", "name", owner)
		return nil
	}
	granted, _ := client.EffectiveLeaseDuration(resp, seconds(m.cfg.Lease), seconds(m.cfg.KeyLease))
	lease := time.Duration(granted) * time.Second
	next.expires = sent.Add(lease)
	// RFC 9664 section 5.2: at 80% of the lease, plus up to 5%.
	next.refresh = sent.Add(max(time.Second, lease*80/100+rand.N(lease/20+1))) //nolint:gosec // jitter
	previous := m.get(owner)
	m.set(owner, next)
	if previous == nil || len(gone) > 0 || len(rfc9664.Diff(next.records, previous.records)) > 0 {
		m.cfg.Log.Info("registered", "name", owner, "records", describe(next.records), "withdrawn", describe(gone), "lease", lease)
	} else {
		m.cfg.Log.Debug("refreshed", "name", owner, "lease", lease)
	}
	return nil
}

// flatten returns the addresses of ep's targets as records of owner. When a
// lookup fails, the addresses registered before stay.
func (m *Manager) flatten(ctx context.Context, owner string, ep *endpoint.Endpoint, current *registration, addresses map[string][]netip.Addr) ([]dns.RR, error) {
	var rrs []dns.RR
	for _, target := range ep.Targets {
		host := names.Fqdn(target)
		if host == owner {
			return nil, fmt.Errorf("%s is a CNAME to itself: it %w", owner, resolve.ErrNotFound)
		}
		addrs, result := m.registered(host), "registered"
		if len(addrs) == 0 {
			var err error
			addrs, err = m.cfg.Resolver.Addresses(ctx, host)
			result = "resolved"
			switch {
			case errors.Is(err, resolve.ErrNotFound):
				m.cfg.Metrics.Resolutions.WithLabelValues("not_found").Inc()
				return nil, fmt.Errorf("CNAME target of %s: %w", owner, err)
			case err != nil:
				result = "error"
				if current == nil || len(current.addresses[host]) == 0 {
					m.cfg.Metrics.Resolutions.WithLabelValues(result).Inc()
					return nil, fmt.Errorf("CNAME target of %s: %w", owner, err)
				}
				addrs = current.addresses[host]
				m.cfg.Log.Warn("keeping the last known addresses", "name", owner, "target", host, "error", err)
			}
		}
		m.cfg.Metrics.Resolutions.WithLabelValues(result).Inc()
		addresses[host] = addrs
		for _, addr := range addrs {
			rrs = append(rrs, dnsmsg.AddressRR(owner, addr, 0))
		}
	}
	return rrs, nil
}

// registered returns the addresses this webhook registered at host. Asking DNS
// for them could get an answer cached from before they were.
func (m *Manager) registered(host string) []netip.Addr {
	owner, err := m.cfg.Zones.Owner(host)
	if err != nil {
		return nil
	}
	reg := m.get(owner)
	if reg == nil {
		return nil
	}
	return addressesAt(reg.records, host)
}

func addressesAt(rrs []dns.RR, host string) []netip.Addr {
	var addrs []netip.Addr
	for _, rr := range rrs {
		if rr.Header().Name != host {
			continue
		}
		switch rr := rr.(type) {
		case *dns.A:
			addrs = append(addrs, rr.Addr)
		case *dns.AAAA:
			addrs = append(addrs, rr.Addr)
		}
	}
	slices.SortFunc(addrs, netip.Addr.Compare)
	return addrs
}

// wakeDependents makes the names refresh whose CNAME target is one of changed's
// names, if its addresses changed.
func (m *Manager) wakeDependents(changed string, before, after []dns.RR) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for owner, reg := range m.held {
		if owner == changed {
			continue
		}
		for host := range reg.addresses {
			if (host == changed || strings.HasSuffix(host, "."+changed)) &&
				!slices.Equal(addressesAt(before, host), addressesAt(after, host)) {
				m.wake[owner] = true
			}
		}
	}
}

// published returns the records in the zone at the names of rrs, of their types
// and the types an endpoint at the name may have had before. An earlier run may
// have registered them. The proxy ignores deletes of records that are not ours.
func (m *Manager) published(ctx context.Context, rrs []dns.RR) []dns.RR {
	types := map[string]map[uint16]bool{}
	for _, rr := range rrs {
		name := rr.Header().Name
		if types[name] == nil {
			// The answer for an address includes a CNAME at the name.
			types[name] = map[uint16]bool{dns.TypeA: true, dns.TypeAAAA: true}
		}
		if t := dns.RRToType(rr); t != dns.TypeCNAME {
			types[name][t] = true
		}
	}
	var out []dns.RR
	for name, set := range types {
		for t := range set {
			resp, err := m.cfg.Send(ctx, m.cfg.Server, m.cfg.Network, dns.NewMsg(name, t))
			if err != nil {
				m.cfg.Log.Warn("cannot look for old records", "name", name, "error", err)
				return out // the update will fail too, with a better error
			}
			if resp.Rcode != dns.RcodeSuccess && resp.Rcode != dns.RcodeNameError {
				m.cfg.Log.Warn("cannot look for old records: the proxy does not answer queries for the zone", "name", name, "rcode", dns.RcodeToString[resp.Rcode])
				return out
			}
			for _, rr := range resp.Answer {
				if names.Fqdn(rr.Header().Name) != name {
					continue // the target of a CNAME
				}
				switch rr.(type) {
				case *dns.A, *dns.AAAA, *dns.CNAME, *dns.TXT, *dns.MX, *dns.SRV:
					out = append(out, rr)
				}
			}
		}
	}
	return out
}

func (m *Manager) recover(ctx context.Context, owner string, published []dns.RR) error {
	if m.cfg.Recover == nil {
		return nil
	}
	key, err := m.cfg.Key(owner)
	if err != nil {
		return err
	}
	return m.cfg.Recover(ctx, owner, key.PublicKey, published)
}

// each runs do for every owner, cfg.Workers at a time, and joins the errors.
func (m *Manager) each(owners []string, do func(owner string) error) error {
	slices.Sort(owners)
	errs := make([]error, len(owners))
	var group errgroup.Group
	group.SetLimit(m.cfg.Workers)
	for i, owner := range owners {
		group.Go(func() error {
			errs[i] = do(owner)
			return nil
		})
	}
	_ = group.Wait()
	return errors.Join(errs...)
}

// lock takes owner's lock and returns its release.
func (m *Manager) lock(owner string) func() {
	m.mu.Lock()
	l := m.locks[owner]
	if l == nil {
		l = &sync.Mutex{}
		m.locks[owner] = l
	}
	m.mu.Unlock()
	l.Lock()
	return l.Unlock
}

func (m *Manager) get(owner string) *registration {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.held[owner]
}

// set stores owner's registration, nil for none.
func (m *Manager) set(owner string, reg *registration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if reg == nil {
		delete(m.held, owner)
	} else {
		m.held[owner] = reg
	}
	if reg == nil || reg.failures == 0 {
		delete(m.uncertain, owner)
	}
	m.cfg.Metrics.Names.Set(float64(len(m.held)))
}

func (m *Manager) keepUncertain(owner string, before, tried []dns.RR) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.uncertain[owner] = records.Unique(slices.Concat(before, tried))
}

func seconds(d time.Duration) uint32 { return uint32(d / time.Second) } //nolint:gosec // the configuration limits leases

func describe(rrs []dns.RR) []string {
	out := make([]string, 0, len(rrs))
	for _, rr := range rrs {
		out = append(out, rfc9664.Describe(rr))
	}
	return out
}
