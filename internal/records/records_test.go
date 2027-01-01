package records

import (
	"slices"
	"strings"
	"testing"

	"codeberg.org/miekg/dns"
	"github.com/NetworkCommons/sig0lease/pkg/dnsmsg"
	"sigs.k8s.io/external-dns/endpoint"
)

func TestFromEndpoint(t *testing.T) {
	tests := []struct {
		name string
		ep   *endpoint.Endpoint
		want []string
	}{
		{"A", endpoint.NewEndpoint("App.example.org", "A", "192.0.2.1", "192.0.2.2", "192.0.2.1"),
			[]string{"app.example.org. A 192.0.2.1", "app.example.org. A 192.0.2.2"}},
		{"AAAA", endpoint.NewEndpoint("app.example.org", "AAAA", "2001:db8:0::1"), []string{"app.example.org. AAAA 2001:db8::1"}},
		{"CNAME", endpoint.NewEndpoint("x.app.example.org", "CNAME", "LB.example.net"), []string{"x.app.example.org. CNAME lb.example.net."}},
		{"MX", endpoint.NewEndpoint("app.example.org", "MX", "10 mail.example.net"), []string{"app.example.org. MX 10 mail.example.net."}},
		{"SRV", endpoint.NewEndpoint("_sip._tcp.app.example.org", "SRV", "10 5 5060 sip.example.net."),
			[]string{"_sip._tcp.app.example.org. SRV 10 5 5060 sip.example.net."}},
		{"wildcard", endpoint.NewEndpoint("*.app.example.org", "A", "192.0.2.1"), []string{"*.app.example.org. A 192.0.2.1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rrs, err := FromEndpoint(tt.ep)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, rr := range rrs {
				got = append(got, rr.Header().Name+" "+dns.TypeToString[dns.RRToType(rr)]+" "+rr.Data().String())
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestTXT(t *testing.T) {
	long := strings.Repeat("a", 300)
	tests := []struct {
		target string
		want   []string
	}{
		{`plain text`, []string{`plain text`}},
		{`"heritage=external-dns,external-dns/owner=x"`, []string{`heritage=external-dns,external-dns/owner=x`}},
		{`"one" "two"`, []string{`one`, `two`}},
		{`say "hi" \ there`, []string{`say "hi" \ there`}},
		{`"say \"hi\""`, []string{`say "hi"`}},
		{"café; $ORIGIN\nx", []string{"café; $ORIGIN\nx"}},
		{long, []string{long[:255], long[255:]}},
	}
	for _, tt := range tests {
		rrs, err := FromEndpoint(endpoint.NewEndpoint("app.example.org", "TXT", tt.target))
		if err != nil {
			t.Errorf("%q: %v", tt.target, err)
			continue
		}
		// Compare what a resolver would read: pack the record and unpack it.
		msg := dns.NewMsg("app.example.org.", dns.TypeTXT)
		msg.Answer = rrs
		if err := msg.Pack(); err != nil {
			t.Errorf("%q: %v", tt.target, err)
			continue
		}
		read := &dns.Msg{Data: msg.Data}
		if err := read.Unpack(); err != nil {
			t.Errorf("%q: %v", tt.target, err)
			continue
		}
		if got := dnsmsg.TXTStrings(read.Answer[0].(*dns.TXT)); !slices.Equal(got, tt.want) {
			t.Errorf("%q: got %q, want %q", tt.target, got, tt.want)
		}
	}
}

func TestFromEndpointRefuses(t *testing.T) {
	for _, ep := range []*endpoint.Endpoint{
		{DNSName: "app.example.org", RecordType: "A"},
		endpoint.NewEndpoint("app.example.org", "A", "lb.example.net"),
		endpoint.NewEndpoint("app.example.org", "A", "2001:db8::1"),
		endpoint.NewEndpoint("app.example.org", "AAAA", "192.0.2.1"),
		endpoint.NewEndpoint("app.example.org", "AAAA", "fe80::1%eth0"),
		endpoint.NewEndpoint("app.example.org", "CNAME", "a b.example.net"),
		endpoint.NewEndpoint("app.example.org", "CNAME", "x.example.net.\nevil.example.org. 0 IN A 192.0.2.6"),
		endpoint.NewEndpoint("app.example.org", "MX", "mail.example.net"),
		endpoint.NewEndpoint("app.example.org", "MX", "70000 mail.example.net"),
		endpoint.NewEndpoint("app.example.org", "SRV", "1 2 ; sip.example.net."),
		endpoint.NewEndpoint("app.example.org", "TXT", "\"a\nb\""),
		endpoint.NewEndpoint("app.example.org", "NS", "ns.example.net"),
	} {
		if rrs, err := FromEndpoint(ep); err == nil {
			t.Errorf("%s %s %q gave %v, want an error", ep.DNSName, ep.RecordType, ep.Targets, rrs)
		}
	}
}
