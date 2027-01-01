package names

import (
	"errors"
	"slices"
	"testing"
)

func TestParseZones(t *testing.T) {
	got, err := ParseZones([]string{" Example.ORG", "example.org.", "", "dev.example.net"})
	if err != nil {
		t.Fatal(err)
	}
	if want := (Zones{"example.org.", "dev.example.net."}); !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	for _, bad := range [][]string{nil, {""}, {"*.example.org"}, {"exa mple.org"}, {"a..b"}} {
		if got, err := ParseZones(bad); err == nil {
			t.Errorf("ParseZones(%q) = %v, want an error", bad, got)
		}
	}
}

func TestOwner(t *testing.T) {
	zones := Zones{"example.org.", "dev.example.org."}
	tests := []struct {
		host, owner string
		err         error
	}{
		{"app.example.org", "app.example.org.", nil},
		{"APP.Example.org.", "app.example.org.", nil},
		{"a.b.app.example.org", "app.example.org.", nil},
		{"_edns-a.app.example.org", "app.example.org.", nil},
		{"*.app.example.org", "app.example.org.", nil},
		{"app.dev.example.org", "app.dev.example.org.", nil},
		{"*.example.org", "", ErrWildcard},
		{"example.org", "", ErrApex},
		{"dev.example.org", "", ErrApex},
		{"app.example.com", "", ErrOutsideZones},
		{"notexample.org", "", ErrOutsideZones},
	}
	for _, tt := range tests {
		owner, err := zones.Owner(tt.host)
		if owner != tt.owner || !errors.Is(err, tt.err) {
			t.Errorf("Owner(%q) = %q, %v; want %q, %v", tt.host, owner, err, tt.owner, tt.err)
		}
	}
	for _, bad := range []string{"", ".", "a b.example.org", "a;b.example.org", "x.*.example.org", "a\n.example.org"} {
		if owner, err := zones.Owner(bad); err == nil {
			t.Errorf("Owner(%q) = %q, want an error", bad, owner)
		}
	}
}
