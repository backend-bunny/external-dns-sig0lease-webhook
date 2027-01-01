// Package records converts external-dns endpoints to DNS records.
package records

import (
	"fmt"
	"net/netip"
	"strconv"
	"strings"

	"codeberg.org/miekg/dns"
	"codeberg.org/miekg/dns/rdata"
	"github.com/NetworkCommons/sig0lease/pkg/dnsmsg"
	"github.com/NetworkCommons/sig0lease/pkg/lease"
	"sigs.k8s.io/external-dns/endpoint"

	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/names"
)

// maxTXT is the most octets one string of a TXT record holds.
const maxTXT = 255

// FromEndpoint returns ep's records, one per target. They carry no TTL: the
// proxy sets its own.
func FromEndpoint(ep *endpoint.Endpoint) ([]dns.RR, error) {
	if len(ep.Targets) == 0 {
		return nil, fmt.Errorf("%s %s has no target", ep.DNSName, ep.RecordType)
	}
	hdr := dns.Header{Name: names.Fqdn(ep.DNSName), Class: dns.ClassINET}
	rrs := make([]dns.RR, 0, len(ep.Targets))
	for _, target := range ep.Targets {
		rr, err := fromTarget(hdr, ep.RecordType, target)
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w", ep.DNSName, ep.RecordType, err)
		}
		rrs = append(rrs, rr)
	}
	return Unique(rrs), nil
}

func fromTarget(hdr dns.Header, recordType, target string) (dns.RR, error) {
	switch recordType {
	case endpoint.RecordTypeA, endpoint.RecordTypeAAAA:
		addr, err := netip.ParseAddr(target)
		if err != nil || addr.Zone() != "" || addr.Is4() != (recordType == endpoint.RecordTypeA) {
			return nil, fmt.Errorf("target %q is not an address of this type", target)
		}
		return dnsmsg.AddressRR(hdr.Name, addr, 0), nil
	case endpoint.RecordTypeCNAME:
		host, err := targetHost(target)
		if err != nil {
			return nil, err
		}
		return &dns.CNAME{Hdr: hdr, CNAME: rdata.CNAME{Target: host}}, nil
	case endpoint.RecordTypeTXT:
		txt, err := txtStrings(target)
		if err != nil {
			return nil, err
		}
		return &dns.TXT{Hdr: hdr, TXT: rdata.TXT{Txt: txt}}, nil
	case endpoint.RecordTypeMX, endpoint.RecordTypeSRV:
		// Checked here because the library's parser wraps numbers over 65535.
		fields := strings.Fields(target)
		want := map[string]int{endpoint.RecordTypeMX: 2, endpoint.RecordTypeSRV: 4}[recordType]
		if len(fields) != want {
			return nil, fmt.Errorf("target %q has %d fields, want %d", target, len(fields), want)
		}
		for _, number := range fields[:want-1] {
			if _, err := strconv.ParseUint(number, 10, 16); err != nil {
				return nil, fmt.Errorf("target %q: %q is not a number up to 65535", target, number)
			}
		}
		host, err := targetHost(fields[want-1])
		if err != nil {
			return nil, err
		}
		fields[want-1] = host
		rr, err := dns.New(hdr.Name + " 0 IN " + recordType + " " + strings.Join(fields, " "))
		if err != nil {
			return nil, fmt.Errorf("target %q: %w", target, err)
		}
		return rr, nil
	}
	return nil, fmt.Errorf("record type %s is not supported", recordType)
}

func targetHost(target string) (string, error) {
	if target == "." { // no service at this name: RFC 2782, RFC 7505
		return target, nil
	}
	host := names.Fqdn(target)
	if !names.Valid(host) || strings.HasPrefix(host, "*") {
		return "", fmt.Errorf("target %q is not a hostname", target)
	}
	return host, nil
}

// txtStrings returns a TXT target as a record's strings. external-dns passes
// text either plain or quoted as in a zone file.
func txtStrings(target string) ([]string, error) {
	if len(target) >= 2 && target[0] == '"' && target[len(target)-1] == '"' {
		if strings.ContainsAny(target, "\r\n") {
			return nil, fmt.Errorf("quoted text has a line break")
		}
		rr, err := dns.New(". 0 IN TXT " + target)
		if err != nil {
			return nil, fmt.Errorf("quoted text: %w", err)
		}
		txt, ok := rr.(*dns.TXT)
		if !ok {
			return nil, fmt.Errorf("quoted text is not a TXT record")
		}
		var out []string
		for _, s := range dnsmsg.TXTStrings(txt) {
			out = append(out, split(s)...)
		}
		return out, nil
	}
	return split(target), nil
}

// split cuts text into strings of at most maxTXT octets, escaped as the DNS
// library wants them.
func split(text string) []string {
	var out []string
	for len(text) > maxTXT {
		out = append(out, dnsmsg.EscapeTXT(text[:maxTXT]))
		text = text[maxTXT:]
	}
	return append(out, dnsmsg.EscapeTXT(text))
}

// Unique returns rrs without repeats. Records are the same when the proxy's
// lease store says so, which ignores the TTL.
func Unique(rrs []dns.RR) []dns.RR {
	seen := make(map[string]bool, len(rrs))
	out := make([]dns.RR, 0, len(rrs))
	for _, rr := range rrs {
		if key := lease.RecordKey(rr); !seen[key] {
			seen[key] = true
			out = append(out, rr)
		}
	}
	return out
}
