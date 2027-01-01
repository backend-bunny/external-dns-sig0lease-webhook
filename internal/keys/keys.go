// Package keys derives the SIG(0) key of every name from one seed, so that
// nothing but the seed has to be stored and a restart finds the same keys.
package keys

import (
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"codeberg.org/miekg/dns"
	"codeberg.org/miekg/dns/rdata"
	"github.com/NetworkCommons/sig0lease/pkg/keyrec"

	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/names"
)

const seedSize = 32

// context separates these keys from anything else derived from the seed.
// Changing it changes every key, which locks out every name already held.
const context = "external-dns-sig0lease-webhook/ed25519/v1 "

// Seed is the secret every key is derived from.
type Seed struct{ bytes []byte }

// String keeps the seed out of logs and error messages.
func (Seed) String() string { return "[seed]" }

// GoString is String, for %#v.
func (Seed) GoString() string { return "[seed]" }

// Generate returns a new seed in the form ParseSeed reads.
func Generate() string {
	b := make([]byte, seedSize)
	_, _ = rand.Read(b) // never fails: crypto/rand aborts the program instead
	return base64.StdEncoding.EncodeToString(b)
}

// ParseSeed reads a seed: 32 bytes in base64. Its errors never quote the text.
func ParseSeed(text string) (Seed, error) {
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(text))
	if err != nil {
		return Seed{}, errors.New("the seed is not valid base64; make one with the keygen command")
	}
	if len(b) != seedSize {
		return Seed{}, fmt.Errorf("the seed is %d bytes, want %d; make one with the keygen command", len(b), seedSize)
	}
	return Seed{b}, nil
}

// Key returns the key that holds owner.
func (s Seed) Key(owner string) (*keyrec.LoadedKey, error) {
	owner = names.Fqdn(owner)
	private, err := hkdf.Key(sha256.New, s.bytes, nil, context+owner, ed25519.SeedSize)
	if err != nil {
		return nil, fmt.Errorf("derive the key of %s: %w", owner, err)
	}
	key := ed25519.NewKeyFromSeed(private)
	public := &dns.KEY{DNSKEY: dns.DNSKEY{
		Hdr: dns.Header{Name: owner, Class: dns.ClassINET},
		DNSKEY: rdata.DNSKEY{
			Protocol:  3,
			Algorithm: dns.ED25519,
			PublicKey: base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey)),
		},
	}}
	return &keyrec.LoadedKey{
		Name:       fmt.Sprintf("K%s+%03d+%05d", owner, dns.ED25519, public.KeyTag()),
		PublicKey:  public,
		PrivateKey: key,
	}, nil
}
