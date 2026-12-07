package session

import (
	"container/heap"
	"context"
	"crypto/subtle"
	"sync"
	"time"
)

// MemoryStore is bounded, concurrent-safe, and intended for one process. It does
// not start background goroutines. Each operation reclaims at most 64 expired
// entries; capacity is never exceeded even when all entries are active.
type MemoryStore struct {
	mu       sync.Mutex
	capacity int
	items    map[string]*memoryEntry
	expiry   expiryHeap
}

type memoryEntry struct {
	value Session
	index int
}
type expiryHeap []*memoryEntry

func (h expiryHeap) Len() int           { return len(h) }
func (h expiryHeap) Less(i, j int) bool { return h[i].value.ExpiresAt.Before(h[j].value.ExpiresAt) }
func (h expiryHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i]; h[i].index = i; h[j].index = j }
func (h *expiryHeap) Push(v interface{}) {
	e := v.(*memoryEntry)
	e.index = len(*h)
	*h = append(*h, e)
}
func (h *expiryHeap) Pop() interface{} {
	old := *h
	e := old[len(old)-1]
	old[len(old)-1] = nil
	*h = old[:len(old)-1]
	e.index = -1
	return e
}

// NewMemoryStore uses 10000 entries when capacity is not positive.
func NewMemoryStore(capacity int) *MemoryStore {
	if capacity <= 0 {
		capacity = 10000
	}
	return &MemoryStore{capacity: capacity, items: make(map[string]*memoryEntry)}
}

func (m *MemoryStore) remove(e *memoryEntry) {
	delete(m.items, e.value.ID)
	heap.Remove(&m.expiry, e.index)
}
func (m *MemoryStore) cleanup(now time.Time) {
	for n := 0; n < 64 && len(m.expiry) > 0 && !m.expiry[0].value.ExpiresAt.After(now); n++ {
		m.remove(m.expiry[0])
	}
}
func (m *MemoryStore) get(id string, now time.Time) (*memoryEntry, error) {
	m.cleanup(now)
	e := m.items[id]
	if e == nil {
		return nil, ErrNotFound
	}
	if !e.value.ExpiresAt.After(now) {
		m.remove(e)
		return nil, ErrNotFound
	}
	return e, nil
}
func (m *MemoryStore) Create(ctx context.Context, value Session) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	m.cleanup(now)
	if value.ID == "" || value.UserID <= 0 || value.FamilyHash == "" || value.RefreshHash == "" || !value.ExpiresAt.After(now) {
		return ErrInvalid
	}
	if _, exists := m.items[value.ID]; exists {
		return ErrExists
	}
	if len(m.items) >= m.capacity {
		return ErrCapacity
	}
	e := &memoryEntry{value: value}
	m.items[value.ID] = e
	heap.Push(&m.expiry, e)
	return nil
}
func (m *MemoryStore) Get(ctx context.Context, id string) (Session, error) {
	if err := ctx.Err(); err != nil {
		return Session{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	e, err := m.get(id, time.Now())
	if err != nil {
		return Session{}, err
	}
	return e.value, nil
}
func (m *MemoryStore) Rotate(ctx context.Context, id, familyHash, currentHash, nextHash string, now time.Time) (Session, error) {
	if err := ctx.Err(); err != nil {
		return Session{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	e, err := m.get(id, now)
	if err != nil {
		return Session{}, err
	}
	if subtle.ConstantTimeCompare([]byte(e.value.FamilyHash), []byte(familyHash)) != 1 {
		return Session{}, ErrInvalid
	}
	if subtle.ConstantTimeCompare([]byte(e.value.RefreshHash), []byte(currentHash)) != 1 {
		m.remove(e)
		return Session{}, ErrReplay
	}
	if nextHash == "" || nextHash == currentHash {
		return Session{}, ErrInvalid
	}
	e.value.RefreshHash = nextHash
	return e.value, nil
}
func (m *MemoryStore) Revoke(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cleanup(time.Now())
	if e := m.items[id]; e != nil {
		m.remove(e)
	}
	return nil
}
