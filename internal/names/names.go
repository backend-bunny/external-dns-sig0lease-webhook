// Package names maps hostnames to the names that hold them: the label directly
// below a zone. That is the only name sig0lease lets a key register for itself
// when fcfs_naming is on.
package names

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Reasons Owner refuses a hostname.
var (
	ErrOutsideZones = errors.New("not in a configured zone")
	ErrApex         = errors.New("is a zone's own name, which no key can hold")
	// ErrWildcard: the owner's KEY would be at the wildcard, so every free name
	// in the zone would appear to have one, and nobody could register it.
	ErrWildcard = errors.New("is a wildcard directly below the zone, which would block every other name")
)

var hostname = regexp.MustCompile(`^(\*\.)?([a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?\.)+$`)

// Fqdn returns name in lower case with one trailing dot.
func Fqdn(name string) string {
	return strings.ToLower(strings.TrimSuffix(name, ".")) + "."
}

// Valid reports whether name, as Fqdn returns it, is a hostname: letters,
// digits, hyphens and underscores, with an optional leading wildcard label.
func Valid(name string) bool { return len(name) <= 254 && hostname.MatchString(name) }

// Zones are the zones the proxy serves for this webhook.
type Zones []string

// ParseZones returns the zones in list.
func ParseZones(list []string) (Zones, error) {
	var zones Zones
	for _, z := range list {
		if strings.TrimSpace(z) == "" {
			continue
		}
		zone := Fqdn(strings.TrimSpace(z))
		if !Valid(zone) || strings.HasPrefix(zone, "*") {
			return nil, fmt.Errorf("zone %q is not a domain name", z)
		}
		if !slices.Contains(zones, zone) {
			zones = append(zones, zone)
		}
	}
	if len(zones) == 0 {
		return nil, errors.New("no zone given")
	}
	return zones, nil
}

// Zone returns the deepest zone that host is in, which may be host itself, or
// "" if there is none.
func (z Zones) Zone(host string) string {
	zone := ""
	for _, candidate := range z {
		if (host == candidate || strings.HasSuffix(host, "."+candidate)) && len(candidate) > len(zone) {
			zone = candidate
		}
	}
	return zone
}

// Owner returns the name whose key holds host: with zone example.org,
// app.example.org. holds app.example.org and x.app.example.org. When zones
// nest, the deepest one decides.
func (z Zones) Owner(host string) (string, error) {
	host = Fqdn(host)
	if !Valid(host) {
		return "", fmt.Errorf("%q is not a hostname", host)
	}
	zone := z.Zone(host)
	switch zone {
	case "":
		return "", fmt.Errorf("%s %w", host, ErrOutsideZones)
	case host:
		return "", fmt.Errorf("%s %w", host, ErrApex)
	}
	below := strings.TrimSuffix(host, "."+zone)
	label := below[strings.LastIndexByte(below, '.')+1:]
	if label == "*" {
		return "", fmt.Errorf("%s %w", host, ErrWildcard)
	}
	return label + "." + zone, nil
}
