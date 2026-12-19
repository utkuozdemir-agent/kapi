package activity

import (
	"sync"
	"time"

	"github.com/utkuozdemir/kapi/internal/usage"
)

const defaultCapacity = 100

// Listener identifies which proxy listener received an inference request.
type Listener string

const (
	ListenerProxy        Listener = "proxy"
	ListenerTrustedProxy Listener = "trusted_proxy"
)

// Kind identifies the workload kind of an inference request.
type Kind string

const (
	KindChat      Kind = "chat"
	KindEmbedding Kind = "embedding"
)

// KindForEndpoint returns the workload Kind for an allowlisted inference endpoint.
func KindForEndpoint(endpoint usage.Endpoint) Kind {
	if endpoint == usage.EndpointEmbeddings {
		return KindEmbedding
	}

	return KindChat
}

// Record holds the normalized metadata and usage of one completed or denied inference request.
// Prompts, responses, and raw API keys are never stored.
type Record struct {
	ID              uint64
	At              time.Time
	Upstream        string
	Listener        Listener
	UserID          string
	UserName        string
	ClientID        string
	Model           string
	Endpoint        string
	Kind            Kind
	Stream          bool
	Status          int
	Denied          bool
	Reason          string
	Duration        time.Duration
	TTFT            time.Duration
	DecodeSeconds   float64
	HasUsage        bool
	InputTokens     int64
	CacheReadTokens int64
	OutputTokens    int64
}

// Store keeps a bounded in-memory ring buffer of recent request records outside policy.Engine.
type Store struct {
	mu     sync.RWMutex
	buf    []Record
	head   int
	count  int
	nextID uint64
	now    func() time.Time
}

// NewStore creates a bounded in-memory Store with the given capacity.
func NewStore(capacity int, now func() time.Time) *Store {
	if capacity <= 0 {
		capacity = defaultCapacity
	}

	if now == nil {
		now = time.Now
	}

	return &Store{
		buf: make([]Record, capacity),
		now: now,
	}
}

// Record assigns a monotonically increasing ID and timestamp (when unset) and stores rec.
func (s *Store) Record(rec Record) Record {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.nextID++
	rec.ID = s.nextID

	if rec.At.IsZero() {
		rec.At = s.now()
	}

	if s.count < len(s.buf) {
		idx := (s.head + s.count) % len(s.buf)
		s.buf[idx] = rec
		s.count++
	} else {
		s.buf[s.head] = rec
		s.head = (s.head + 1) % len(s.buf)
	}

	return rec
}

// Recent returns all retained records ordered newest first.
func (s *Store) Recent() []Record {
	s.mu.RLock()
	defer s.mu.RUnlock()

	out := make([]Record, s.count)
	for i := range s.count {
		idx := (s.head + s.count - 1 - i) % len(s.buf)
		out[i] = s.buf[idx]
	}

	return out
}

// Get returns the retained record with the given ID.
func (s *Store) Get(id uint64) (Record, bool) {
	if id == 0 {
		return Record{}, false
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	for i := range s.count {
		idx := (s.head + i) % len(s.buf)
		if s.buf[idx].ID == id {
			return s.buf[idx], true
		}
	}

	return Record{}, false
}

// Count returns the number of retained records.
func (s *Store) Count() int {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.count
}

// Capacity returns the maximum number of retained records.
func (s *Store) Capacity() int {
	return len(s.buf)
}
