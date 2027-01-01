package keys

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"

	"codeberg.org/miekg/dns"
	"github.com/NetworkCommons/sig0lease/pkg/dnsmsg"
	"github.com/NetworkCommons/sig0lease/pkg/sig0"
)

func testSeed(t *testing.T) Seed {
	t.Helper()
	seed, err := ParseSeed(base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")))
	if err != nil {
		t.Fatal(err)
	}
	return seed
}

// The keys were also computed with Python's hmac and OpenSSL. A change here locks every deployed webhook out of its names until their key
// leases end.
func TestKeyIsStable(t *testing.T) {
	for owner, want := range map[string]string{
		"app.example.org.": "cInMhYCs5eOqHA/CXmzD4r66bEBxPSJAgArtry/KJdU=",
		"www.example.org.": "QWHm6jxXGs4QIB2NPZAOEpIzMWyBHu/PNmLoJ8xL5Zk=",
	} {
		key, err := testSeed(t).Key(owner)
		if err != nil {
			t.Fatal(err)
		}
		if key.PublicKey.PublicKey != want {
			t.Errorf("%s: public key %s, want %s", owner, key.PublicKey.PublicKey, want)
		}
	}
}

func TestKeyIgnoresSpelling(t *testing.T) {
	a, _ := testSeed(t).Key("app.example.org.")
	b, _ := testSeed(t).Key("APP.example.org")
	if a.PublicKey.PublicKey != b.PublicKey.PublicKey {
		t.Error("the same name in another spelling got another key")
	}
}

func TestKeySigns(t *testing.T) {
	key, err := testSeed(t).Key("app.example.org.")
	if err != nil {
		t.Fatal(err)
	}
	msg, err := dnsmsg.NewLeaseUpdate("example.org.", []*dns.KEY{key.PublicKey}, nil, 0, 3600)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := sig0.SignMessage(msg, key.PublicKey, key.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := signed.Pack(); err != nil {
		t.Fatal(err)
	}
	if err := sig0.VerifySignature(signed, key.PublicKey); err != nil {
		t.Errorf("the signature does not verify: %v", err)
	}
}

func TestParseSeed(t *testing.T) {
	if _, err := ParseSeed(Generate() + "\n"); err != nil {
		t.Errorf("a generated seed is refused: %v", err)
	}
	if a, b := Generate(), Generate(); a == b {
		t.Error("two generated seeds are equal")
	}
	for _, bad := range []string{"", "not-base64!", "c2hvcnQ="} {
		_, err := ParseSeed(bad)
		if err == nil {
			t.Errorf("ParseSeed(%q) succeeded", bad)
		} else if bad != "" && strings.Contains(err.Error(), bad) {
			t.Errorf("the error quotes the seed: %v", err)
		}
	}
}

func TestSeedIsNotPrinted(t *testing.T) {
	seed := testSeed(t)
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		if out := fmt.Sprintf(verb, seed); out != "[seed]" {
			t.Errorf("%s prints %q", verb, out)
		}
	}
}
