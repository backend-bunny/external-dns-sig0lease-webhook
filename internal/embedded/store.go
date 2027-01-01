package embedded

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"sync/atomic"
	"time"

	"codeberg.org/miekg/dns"
	"github.com/NetworkCommons/sig0lease/pkg/lease"
)

// maxSnapshot bounds what a saved store may unpack to.
const maxSnapshot = 256 << 20

// store is sig0lease's lease store, which counts its changes so that the Proxy
// knows when to save it.
type store struct {
	*lease.InMemoryLeaseStore
	changes atomic.Uint64
}

func newStore() *store { return &store{InMemoryLeaseStore: lease.NewInMemoryManager()} }

// pack returns the store's content, compressed.
func (s *store) pack() ([]byte, error) {
	snapshot, err := s.ExportSnapshot()
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	if err := json.NewEncoder(z).Encode(snapshot); err != nil {
		return nil, err
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// unpack fills the store with what pack returned. No lease in it ends before
// until: sig0lease would otherwise delete, at once, every record whose lease
// ran out while nothing ran to refresh it.
func (s *store) unpack(data []byte, until time.Time) error {
	z, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return err
	}
	var snapshot lease.LeaseTreeSnapshot
	if err := json.NewDecoder(io.LimitReader(z, maxSnapshot)).Decode(&snapshot); err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	for i := range snapshot.Nodes {
		if snapshot.Nodes[i].ExpiresAt.Before(until) {
			snapshot.Nodes[i].ExpiresAt = until
		}
	}
	return s.ImportSnapshot(&snapshot)
}

// The methods that change the store. lease.LeaseStorage lists them.

func (s *store) Register(key *dns.KEY, leaseTime, keyLease uint32, zone string) error {
	defer s.changes.Add(1)
	return s.InMemoryLeaseStore.Register(key, leaseTime, keyLease, zone)
}

func (s *store) RegisterWithParent(parent string, key *dns.KEY, leaseTime, keyLease uint32, zone string) error {
	defer s.changes.Add(1)
	return s.InMemoryLeaseStore.RegisterWithParent(parent, key, leaseTime, keyLease, zone)
}

func (s *store) RenewLease(key *dns.KEY, leaseTime, keyLease uint32) error {
	defer s.changes.Add(1)
	return s.InMemoryLeaseStore.RenewLease(key, leaseTime, keyLease)
}

func (s *store) Delete(node string) error {
	defer s.changes.Add(1)
	return s.InMemoryLeaseStore.Delete(node)
}

func (s *store) DeleteSubtree(node string) error {
	defer s.changes.Add(1)
	return s.InMemoryLeaseStore.DeleteSubtree(node)
}

func (s *store) UpsertNonKEYRecords(owner string, rrs []dns.RR, leaseTime uint32, zone string) error {
	defer s.changes.Add(1)
	return s.InMemoryLeaseStore.UpsertNonKEYRecords(owner, rrs, leaseTime, zone)
}

func (s *store) RemoveNonKEYRecords(owner string) {
	defer s.changes.Add(1)
	s.InMemoryLeaseStore.RemoveNonKEYRecords(owner)
}

func (s *store) RemoveSingleNonKEYRecord(owner, record string) error {
	defer s.changes.Add(1)
	return s.InMemoryLeaseStore.RemoveSingleNonKEYRecord(owner, record)
}
