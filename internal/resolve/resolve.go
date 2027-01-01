// Package resolve looks up the addresses of hostnames.
package resolve

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"time"

	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/names"
)

// ErrNotFound: DNS says that the host does not exist or has no address. Any
// other error is a lookup that failed, which says nothing about the host.
var ErrNotFound = errors.New("has no address")

// Resolver looks hostnames up in DNS.
type Resolver struct{ net *net.Resolver }

// New returns a Resolver that asks server ("host:port"), or the system's
// resolvers when server is empty.
func New(server string) *Resolver {
	r := &net.Resolver{PreferGo: true}
	if server != "" {
		r.Dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, server)
		}
	}
	return &Resolver{r}
}

// Addresses returns host's addresses, sorted.
func (r *Resolver) Addresses(ctx context.Context, host string) ([]netip.Addr, error) {
	// Fully qualified, so that no search domain is tried.
	addrs, err := r.net.LookupNetIP(ctx, "ip", names.Fqdn(host))
	if dnsErr, ok := errors.AsType[*net.DNSError](err); ok && dnsErr.IsNotFound {
		return nil, fmt.Errorf("%s %w", host, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("look up %s: %w", host, err)
	}
	for i := range addrs {
		addrs[i] = addrs[i].Unmap()
	}
	slices.SortFunc(addrs, netip.Addr.Compare)
	return slices.Compact(addrs), nil
}
