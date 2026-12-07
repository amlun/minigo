package cache

import (
	"bytes"
	"container/list"
	"context"
	"errors"
	"strings"
	"sync"
	"time"
)

// MemoryOptions bounds retained entries and key/value bytes. Zero fields use
// defaults; negative values are invalid. MaxBytes excludes Go object overhead,
// which is separately bounded by MaxEntries.
type MemoryOptions struct {
	MaxEntries    int
	MaxBytes      int64
	MaxValueBytes int
}

type memoryEntry struct {
	key       string
	value     []byte
	expiresAt time.Time
}

// Memory is a concurrent LRU cache. Expired entries are removed on access or
// eviction, without a background cleanup goroutine.
type Memory struct {
	mu      sync.Mutex
	entries map[string]*list.Element
	lru     list.List
	bytes   int64
	options MemoryOptions
	now     func() time.Time
}

var _ Cache = (*Memory)(nil)

func NewMemory(options MemoryOptions) (*Memory, error) {
	if options.MaxEntries < 0 || options.MaxBytes < 0 || options.MaxValueBytes < 0 {
		return nil, errors.New("cache: memory limits must not be negative")
	}
	if options.MaxEntries == 0 {
		options.MaxEntries = 1024
	}
	if options.MaxBytes == 0 {
		options.MaxBytes = 16 << 20
	}
	if options.MaxValueBytes == 0 {
		options.MaxValueBytes = DefaultMaxValueBytes
	}
	return &Memory{entries: make(map[string]*list.Element), options: options, now: time.Now}, nil
}

func (m *Memory) Get(ctx context.Context, key string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateKey(key); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	element := m.entries[key]
	if element == nil {
		return nil, ErrMiss
	}
	entry := element.Value.(*memoryEntry)
	if !m.now().Before(entry.expiresAt) {
		m.remove(element)
		return nil, ErrMiss
	}
	m.lru.MoveToFront(element)
	return bytes.Clone(entry.value), nil
}

func (m *Memory) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateWrite(key, value, ttl, m.options.MaxValueBytes); err != nil {
		return err
	}
	// Check separately to avoid overflow when adding key and value sizes.
	if int64(len(value)) > m.options.MaxBytes || int64(len(key)) > m.options.MaxBytes-int64(len(value)) {
		return ErrValueTooLarge
	}
	cost := int64(len(key)) + int64(len(value))
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	now := m.now()
	if element := m.entries[key]; element != nil {
		m.remove(element)
	}
	if len(m.entries) >= m.options.MaxEntries || m.bytes > m.options.MaxBytes-cost {
		// Expired entries may be newer in the LRU than live entries. Reclaim
		// them before evicting useful values when either capacity is reached.
		for element := m.lru.Back(); element != nil; {
			previous := element.Prev()
			if !now.Before(element.Value.(*memoryEntry).expiresAt) {
				m.remove(element)
			}
			element = previous
		}
	}
	for len(m.entries) >= m.options.MaxEntries || m.bytes > m.options.MaxBytes-cost {
		m.remove(m.lru.Back())
	}
	// Clone even short keys: a substring must not retain an arbitrarily large
	// caller-owned backing string. Values are copied for the same reason.
	entry := &memoryEntry{key: strings.Clone(key), value: bytes.Clone(value), expiresAt: now.Add(ttl)}
	m.entries[entry.key] = m.lru.PushFront(entry)
	m.bytes += cost
	return nil
}

func (m *Memory) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateKey(key); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if element := m.entries[key]; element != nil {
		m.remove(element)
	}
	return nil
}

// remove requires m.mu. Entries and payloads become collectable immediately.
func (m *Memory) remove(element *list.Element) {
	entry := element.Value.(*memoryEntry)
	delete(m.entries, entry.key)
	m.bytes -= int64(len(entry.key)) + int64(len(entry.value))
	m.lru.Remove(element)
}
