package core

import (
	"hash/fnv"
	"sync"
)

// StripedLocker provides O(1) bounded-memory per-key mutual exclusion without unbounded map growth.
type StripedLocker struct {
	stripes []sync.Mutex
	mask    uint32
}

// NewStripedLocker creates a locker with a power-of-two number of stripes (default 256).
func NewStripedLocker(stripes int) *StripedLocker {
	n := 256
	if stripes > 0 {
		n = 1
		for n < stripes {
			n <<= 1
		}
	}
	return &StripedLocker{
		stripes: make([]sync.Mutex, n),
		mask:    uint32(n - 1),
	}
}

// Lock acquires the stripe mutex for key and returns an unlock closure.
func (s *StripedLocker) Lock(key string) func() {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	idx := h.Sum32() & s.mask
	s.stripes[idx].Lock()
	return func() { s.stripes[idx].Unlock() }
}
