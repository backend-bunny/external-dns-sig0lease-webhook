package server

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"sigs.k8s.io/external-dns/endpoint"
	"sigs.k8s.io/external-dns/pkg/apis/externaldns"
	"sigs.k8s.io/external-dns/plan"
	extprovider "sigs.k8s.io/external-dns/provider"
	"sigs.k8s.io/external-dns/provider/webhook"
	"sigs.k8s.io/external-dns/provider/webhook/api"

	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/lease"
	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/names"
	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/provider"
)

// memory is a Leases that grants everything.
type memory struct {
	eps []*endpoint.Endpoint
	err error
}

func (m *memory) Endpoints() []*endpoint.Endpoint { return append([]*endpoint.Endpoint{}, m.eps...) }

func (m *memory) Apply(_ context.Context, c lease.Changes) error {
	if m.err != nil {
		return m.err
	}
	for _, gone := range c.Remove {
		m.eps = slices.DeleteFunc(m.eps, func(ep *endpoint.Endpoint) bool {
			return ep.DNSName == gone.DNSName && ep.RecordType == gone.RecordType
		})
	}
	m.eps = append(m.eps, c.Add...)
	return nil
}

func start(t *testing.T, leases *memory) (string, extprovider.Provider) {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	srv := httptest.NewServer(API(provider.New(names.Zones{"example.org."}, leases, log), log))
	t.Cleanup(srv.Close)
	client, err := webhook.New(t.Context(), &externaldns.Config{
		WebhookProviderURL: srv.URL, WebhookProviderReadTimeout: 5 * time.Second, WebhookProviderWriteTimeout: 5 * time.Second,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return srv.URL, client
}

// syncOnce does what external-dns does on every interval with the noop registry.
func syncOnce(t *testing.T, p extprovider.Provider, desired ...*endpoint.Endpoint) *plan.Changes {
	t.Helper()
	current, err := p.Records(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	desired, err = p.AdjustEndpoints(desired)
	if err != nil {
		t.Fatal(err)
	}
	changes := (&plan.Plan{
		Policies: []plan.Policy{&plan.SyncPolicy{}}, Current: current, Desired: desired,
		DomainFilter:   endpoint.MatchAllDomainFilters{p.GetDomainFilter()},
		ManagedRecords: []string{"A", "AAAA", "CNAME", "TXT", "SRV", "MX"},
	}).Calculate().Changes
	if changes.HasChanges() {
		if err := p.ApplyChanges(t.Context(), changes); err != nil {
			t.Fatal(err)
		}
	}
	return changes
}

// external-dns's own client and planner against this server.
func TestContract(t *testing.T) {
	if MediaType != api.MediaTypeFormatAndVersion {
		t.Errorf("media type %q, external-dns has %q", MediaType, api.MediaTypeFormatAndVersion)
	}
	leases := &memory{}
	_, p := start(t, leases)
	if f := p.GetDomainFilter(); !f.Match("app.example.org") || f.Match("app.example.com") {
		t.Errorf("domain filter %v does not match the zone", f)
	}

	desired := func() []*endpoint.Endpoint {
		return []*endpoint.Endpoint{
			endpoint.NewEndpointWithTTL("app.example.org", "A", 60, "192.0.2.1", "192.0.2.2").WithProviderSpecific("alias", "true"),
			endpoint.NewEndpoint("www.example.org", "CNAME", "lb.example.net"),
			endpoint.NewEndpoint("app.example.org", "TXT", "hello"),
			endpoint.NewEndpoint("_sip._tcp.app.example.org", "SRV", "1 2 5060 sip.example.net."),
			endpoint.NewEndpoint("app.example.org", "MX", "10 mail.example.net"),
			// Dropped, so they must not show up as a change either:
			endpoint.NewEndpoint("example.org", "A", "192.0.2.1"),
			endpoint.NewEndpoint("*.example.org", "A", "192.0.2.1"),
			endpoint.NewEndpoint("app.example.com", "A", "192.0.2.1"),
			endpoint.NewEndpoint("set.example.org", "A", "192.0.2.1").WithSetIdentifier("eu"),
		}
	}
	if c := syncOnce(t, p, desired()...); len(c.Create) != 5 {
		t.Errorf("first sync creates %v, want 5 endpoints", c.Create)
	}
	if c := syncOnce(t, p, desired()...); c.HasChanges() {
		t.Errorf("second sync is not empty: %+v", c)
	}
	changed := desired()
	changed[0].Targets = endpoint.Targets{"192.0.2.3"}
	if c := syncOnce(t, p, changed...); len(c.UpdateNew) != 1 || len(c.Create)+len(c.Delete) != 0 {
		t.Errorf("changed target: %+v, want one update", c)
	}
	if c := syncOnce(t, p); len(c.Delete) != 5 || len(leases.eps) != 0 {
		t.Errorf("nothing desired: %+v, %d left", c, len(leases.eps))
	}
}

func TestFailedChangesAreRetried(t *testing.T) {
	_, p := start(t, &memory{err: errors.New("held by another key")})
	err := p.ApplyChanges(t.Context(), &plan.Changes{Create: []*endpoint.Endpoint{endpoint.NewEndpoint("app.example.org", "A", "192.0.2.1")}})
	if !errors.Is(err, extprovider.SoftError) {
		t.Errorf("error %v, want one that external-dns retries", err)
	}
}

func TestBadRequests(t *testing.T) {
	url, _ := start(t, &memory{})
	for _, tt := range []struct {
		method, path, body string
		status             int
	}{
		{"POST", "/records", "{", 400},
		{"POST", "/adjustendpoints", `{"a":1}`, 400},
		{"DELETE", "/records", "", 405},
		{"GET", "/nothing", "", 404},
	} {
		req, _ := http.NewRequestWithContext(t.Context(), tt.method, url+tt.path, strings.NewReader(tt.body))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != tt.status {
			t.Errorf("%s %s: %d, want %d", tt.method, tt.path, resp.StatusCode, tt.status)
		}
	}
}

func TestOps(t *testing.T) {
	var failure error
	checks := 0
	h := Ops(http.NotFoundHandler(), func(context.Context) error { checks++; return failure }, time.Hour)
	get := func(path string) (int, string) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		body, _ := io.ReadAll(rec.Body)
		return rec.Code, string(body)
	}
	for range 3 {
		if code, _ := get("/readyz"); code != 200 {
			t.Errorf("/readyz: %d", code)
		}
	}
	if checks != 1 {
		t.Errorf("the proxy was asked %d times, want once", checks)
	}
	failure = errors.New("no answer")
	h = Ops(http.NotFoundHandler(), func(context.Context) error { return failure }, 0)
	if code, body := get("/readyz"); code != 503 || !strings.Contains(body, "no answer") {
		t.Errorf("/readyz: %d %q", code, body)
	}
	if code, _ := get("/healthz"); code != 200 {
		t.Errorf("/healthz: %d while the proxy is down", code)
	}
}
