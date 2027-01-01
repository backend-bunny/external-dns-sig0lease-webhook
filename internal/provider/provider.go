// Package provider is the external-dns side: it decides which endpoints can be
// published and passes them on as leases.
package provider

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"sigs.k8s.io/external-dns/endpoint"

	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/lease"
	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/names"
	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/records"
)

// Changes is external-dns's plan.Changes as sent over HTTP. That package links
// most of the Kubernetes client, so it is not imported here.
type Changes struct {
	Create    []*endpoint.Endpoint `json:"create,omitempty"`
	UpdateOld []*endpoint.Endpoint `json:"updateOld,omitempty"`
	UpdateNew []*endpoint.Endpoint `json:"updateNew,omitempty"`
	Delete    []*endpoint.Endpoint `json:"delete,omitempty"`
}

// Leases registers endpoints: a lease.Manager.
type Leases interface {
	Endpoints() []*endpoint.Endpoint
	Apply(ctx context.Context, changes lease.Changes) error
}

// Provider implements external-dns's provider operations.
type Provider struct {
	zones  names.Zones
	leases Leases
	log    *slog.Logger

	mu      sync.Mutex
	skipped map[string]bool // what has been warned about, as every sync repeats it
}

// New returns a Provider for zones.
func New(zones names.Zones, leases Leases, log *slog.Logger) *Provider {
	return &Provider{zones: zones, leases: leases, log: log, skipped: map[string]bool{}}
}

// DomainFilter tells external-dns which names to send.
func (p *Provider) DomainFilter() *endpoint.DomainFilter {
	var zones []string
	for _, zone := range p.zones {
		zones = append(zones, strings.TrimSuffix(zone, "."))
	}
	return endpoint.NewDomainFilter(zones)
}

// Records returns the endpoints registered now.
func (p *Provider) Records() []*endpoint.Endpoint { return p.leases.Endpoints() }

// AdjustEndpoints returns the endpoints that can be published, without what a
// lease cannot carry, so that they compare equal to those Records returns.
func (p *Provider) AdjustEndpoints(endpoints []*endpoint.Endpoint) []*endpoint.Endpoint {
	out := []*endpoint.Endpoint{}
	for _, ep := range endpoints {
		if ep == nil {
			continue
		}
		if err := p.adjust(ep); err != nil {
			p.skip(ep, err)
			continue
		}
		out = append(out, ep)
	}
	return out
}

func (p *Provider) adjust(ep *endpoint.Endpoint) error {
	owner, err := p.zones.Owner(ep.DNSName)
	if err != nil {
		return err
	}
	if ep.SetIdentifier != "" {
		return errors.New("set identifiers are not supported")
	}
	if ep.RecordType == endpoint.RecordTypeCNAME && len(ep.Targets) > 1 && !lease.Flattened(ep, owner) {
		slices.Sort(ep.Targets)
		p.warn(ep, "a name has one CNAME: only the first target is used", "target", ep.Targets[0])
		ep.Targets = ep.Targets[:1]
	}
	if _, err := records.FromEndpoint(ep); err != nil {
		return err
	}
	ep.RecordTTL = 0 // the proxy sets the TTL
	ep.ProviderSpecific = nil
	return nil
}

func (p *Provider) skip(ep *endpoint.Endpoint, reason error) {
	p.warn(ep, "endpoint not published", "reason", reason.Error())
}

func (p *Provider) warn(ep *endpoint.Endpoint, msg string, args ...any) {
	key := strings.Join([]string{ep.DNSName, ep.RecordType, ep.Targets.String(), msg}, "\x00")
	p.mu.Lock()
	known := p.skipped[key]
	if len(p.skipped) > 10000 {
		clear(p.skipped)
	}
	p.skipped[key] = true
	p.mu.Unlock()
	if !known {
		p.log.Warn(msg, append([]any{"name", ep.DNSName, "type", ep.RecordType}, args...)...)
	}
}

// ApplyChanges registers changes.
func (p *Provider) ApplyChanges(ctx context.Context, changes Changes) error {
	return p.leases.Apply(ctx, lease.Changes{
		Add:    slices.Concat(changes.Create, changes.UpdateNew),
		Remove: slices.Concat(changes.Delete, changes.UpdateOld),
	})
}
