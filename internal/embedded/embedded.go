// Package embedded runs sig0lease's RFC 9664 handler inside the webhook, so
// that no separate proxy is needed. The webhook sends it the same signed
// updates it would send a proxy.
package embedded

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"codeberg.org/miekg/dns"
	"github.com/NetworkCommons/sig0lease/client"
	"github.com/NetworkCommons/sig0lease/handlers"
	"github.com/NetworkCommons/sig0lease/logging"
	"github.com/NetworkCommons/sig0lease/pkg/keyrec"
	"github.com/NetworkCommons/sig0lease/pkg/lease"
	"github.com/NetworkCommons/sig0lease/pkg/updatecore"

	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/names"
)

const (
	// requestTimeout is the proxy's default for server.request_timeout.
	requestTimeout = 15 * time.Second
	// saveEvery is how often changed leases are saved. What a crash loses in
	// between is recovered from DNS (Recover).
	saveEvery = 5 * time.Second
	// maxInflight is BIND's default sig0checks-quota: it refuses SIG(0)
	// requests beyond that.
	maxInflight = 1
)

// Backend keeps the leases across restarts.
type Backend interface {
	Load(ctx context.Context) (map[string][]byte, error)
	// Save sets the given keys and leaves others alone.
	Save(ctx context.Context, data map[string][]byte) error
}

// Config configures a Proxy.
type Config struct {
	Zones    names.Zones
	Upstream string        // the authoritative server, "host:port"
	KeysDir  string        // holds each zone's key pair: any-name.key and any-name.private
	Lease    time.Duration // what the webhook asks for
	TTL      time.Duration // of every record
	Backend  Backend       // nil: leases are kept in memory only
	Log      *slog.Logger
}

type zone struct {
	handler *handlers.UpdateHandler
	store   *store
	saved   uint64 // store.changes when it was last saved
}

// Proxy is a sig0lease proxy without a network listener.
type Proxy struct {
	cfg   Config
	zones map[string]*zone
	save  sync.Mutex // held during a save; guards zone.saved
}

// New sets the handlers up and restores the saved leases.
func New(ctx context.Context, cfg Config) (*Proxy, error) {
	if err := updatecore.SetMaxInflightUpdates(maxInflight); err != nil {
		return nil, err
	}
	keystore, err := os.MkdirTemp("", "zone-keys-")
	if err != nil {
		return nil, fmt.Errorf("a writable temporary directory is needed: %w", err)
	}
	// Only Setup reads it.
	defer func() { _ = os.RemoveAll(keystore) }()
	if err := linkKeys(cfg.KeysDir, keystore); err != nil {
		return nil, err
	}

	var saved map[string][]byte
	if cfg.Backend != nil {
		if saved, err = cfg.Backend.Load(ctx); err != nil {
			return nil, fmt.Errorf("load the saved leases: %w", err)
		}
	}

	level := "warn"
	if cfg.Log.Enabled(ctx, slog.LevelDebug) {
		level = "debug"
	}
	logger := logging.NewLogger(level)
	p := &Proxy{cfg: cfg, zones: map[string]*zone{}}
	var all []handlers.ZoneHandler
	for _, name := range cfg.Zones {
		z := &zone{handler: handlers.NewUpdateHandler(), store: newStore()}
		if data := saved[storeKey(name)]; len(data) > 0 {
			if err := z.store.unpack(data, time.Now().Add(cfg.Lease)); err != nil {
				return nil, fmt.Errorf("the saved leases of %s are damaged; remove the key %s to start without them: %w", name, storeKey(name), err)
			}
			cfg.Log.Info("restored leases", "zone", name, "names", len(z.store.ListAll()))
		}
		z.handler.SetLogger(logger)
		if err := z.handler.Setup(map[string]any{
			"upstream_zone":  name,
			"upstream":       cfg.Upstream,
			"keystore_dir":   keystore,
			"fcfs_naming":    true,
			"record_ttl_sec": int(cfg.TTL / time.Second),
			"lease_manager":  z.store,
		}); err != nil {
			return nil, fmt.Errorf("zone %s: %w", name, err)
		}
		p.zones[name] = z
		all = append(all, z.handler)
	}
	if err := handlers.SeparateZones(all); err != nil {
		return nil, err
	}
	return p, nil
}

func storeKey(zone string) string { return strings.TrimSuffix(zone, ".") + ".json.gz" }

// linkKeys links the key pairs in from into keystore under the names sig0lease
// looks for. Those have a "+", which a Secret's keys can't.
func linkKeys(from, keystore string) error {
	from, err := filepath.Abs(from)
	if err != nil {
		return err
	}
	files, err := filepath.Glob(filepath.Join(from, "*.key"))
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("no zone key in %s: want a .key and a .private file", from)
	}
	for _, public := range files {
		private := strings.TrimSuffix(public, ".key") + ".private"
		publicText, err := os.ReadFile(public) //nolint:gosec // the operator's own path
		if err != nil {
			return fmt.Errorf("zone key: %w", err)
		}
		privateText, err := os.ReadFile(private) //nolint:gosec // the operator's own path
		if err != nil {
			return fmt.Errorf("zone key: %w", err)
		}
		key, err := keyrec.ParseKey(filepath.Base(public), string(publicText), string(privateText))
		if err != nil {
			return fmt.Errorf("zone key %s: %w", public, err)
		}
		base := filepath.Join(keystore, fmt.Sprintf("K%s+%03d+%05d", names.Fqdn(key.KeyName()), key.Algorithm(), key.KeyTag()))
		if err := errors.Join(os.Symlink(public, base+".key"), os.Symlink(private, base+".private")); err != nil {
			return fmt.Errorf("zone key %s: %w", public, err)
		}
	}
	return nil
}

// Start begins expiring leases.
func (p *Proxy) Start() {
	for _, name := range p.cfg.Zones {
		p.zones[name].handler.Start()
	}
}

// Run saves changed leases until ctx ends.
func (p *Proxy) Run(ctx context.Context) {
	ticker := time.NewTicker(saveEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := p.Save(ctx); err != nil && ctx.Err() == nil {
				p.cfg.Log.Error("cannot save the leases; trying again", "error", err)
			}
		}
	}
}

// Close stops the handlers and saves the leases.
func (p *Proxy) Close(ctx context.Context) error {
	for _, z := range p.zones {
		z.handler.Shutdown()
	}
	return p.Save(ctx)
}

// Save saves the leases of the zones that changed since the last save.
func (p *Proxy) Save(ctx context.Context) error {
	if p.cfg.Backend == nil {
		return nil
	}
	p.save.Lock()
	defer p.save.Unlock()
	data := map[string][]byte{}
	changes := map[*zone]uint64{}
	for name, z := range p.zones {
		// Read before packing: a change during it is saved again next time.
		n := z.store.changes.Load()
		if n == z.saved {
			continue
		}
		packed, err := z.store.pack()
		if err != nil {
			return fmt.Errorf("zone %s: %w", name, err)
		}
		data[storeKey(name)] = packed
		changes[z] = n
	}
	if len(data) == 0 {
		return nil
	}
	if err := p.cfg.Backend.Save(ctx, data); err != nil {
		return err
	}
	for z, n := range changes {
		z.saved = n
	}
	p.cfg.Log.Debug("saved leases", "zones", slices.Sorted(maps.Keys(data)))
	return nil
}

// Send answers msg as a sig0lease proxy does. It is a client.Transport.
func (p *Proxy) Send(ctx context.Context, _ string, _ client.Network, msg *dns.Msg) (*dns.Msg, error) {
	z, err := p.zoneOf(msg)
	if err != nil {
		return nil, err
	}
	// The handler expects a message as it comes off the network.
	if err := msg.Pack(); err != nil {
		return nil, fmt.Errorf("pack: %w", err)
	}
	in := &dns.Msg{Data: bytes.Clone(msg.Data)}
	if err := in.Unpack(); err != nil {
		return nil, fmt.Errorf("unpack: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	result := z.handler.Handle(ctx, inProcess{}, in)
	if result == nil || result.Message == nil {
		return nil, errors.New("sig0lease did not answer")
	}
	if result.Error != nil {
		p.cfg.Log.Debug("sig0lease refused a request", "error", result.Error)
	}
	return result.Message, nil
}

// zoneOf returns the zone msg is about. An update names the zone itself, as
// the webhook's names are all directly below one.
func (p *Proxy) zoneOf(msg *dns.Msg) (*zone, error) {
	if len(msg.Question) != 1 {
		return nil, errors.New("want one question")
	}
	name := names.Fqdn(msg.Question[0].Header().Name)
	if z := p.zones[p.cfg.Zones.Zone(name)]; z != nil {
		return z, nil
	}
	return nil, fmt.Errorf("%s is in no configured zone", name)
}

// Recover puts leases back that are in DNS but not in the store, because they
// were not saved before a crash or the saved ones are gone. sig0lease refuses
// to register such names. published are owner's records in DNS. They are ours
// only if owner's KEY in DNS is key.
func (p *Proxy) Recover(ctx context.Context, owner string, key *dns.KEY, published []dns.RR) error {
	zoneName := p.cfg.Zones.Zone(owner)
	z := p.zones[zoneName]
	if z == nil {
		return fmt.Errorf("%s is in no configured zone", owner)
	}
	var missing []dns.RR
	for _, rr := range published {
		if z.store.LookupNonKEYRecord(rr) == nil {
			missing = append(missing, rr)
		}
	}
	known := z.store.LookupByKEY(key) != nil
	if known && len(missing) == 0 {
		return nil
	}
	resp, err := p.Send(ctx, "", client.NetworkTCP, dns.NewMsg(owner, dns.TypeKEY))
	if err != nil {
		return err
	}
	ours := slices.ContainsFunc(resp.Answer, func(rr dns.RR) bool {
		k, ok := rr.(*dns.KEY)
		return ok && k.Algorithm == key.Algorithm && k.PublicKey == key.PublicKey
	})
	if !ours {
		return nil
	}
	seconds := uint32(p.cfg.Lease / time.Second) //nolint:gosec // the configuration limits leases
	if !known {
		if err := z.store.Register(key, seconds, seconds, zoneName); err != nil {
			return err
		}
	}
	if len(missing) > 0 {
		if err := z.store.UpsertNonKEYRecords(lease.NodeKey(key), missing, seconds, zoneName); err != nil {
			return err
		}
	}
	p.cfg.Log.Info("recovered a lease from DNS", "name", owner, "records", len(missing))
	return nil
}

// inProcess is the connection of a request that came over none.
type inProcess struct{}

func (inProcess) LocalAddr() net.Addr         { return &net.TCPAddr{} }
func (inProcess) RemoteAddr() net.Addr        { return &net.TCPAddr{} }
func (inProcess) Conn() net.Conn              { return nil }
func (inProcess) Write(b []byte) (int, error) { return len(b), nil }
func (inProcess) Close() error                { return nil }
func (inProcess) Session() *dns.Session       { return nil }
func (inProcess) Hijack()                     {}
