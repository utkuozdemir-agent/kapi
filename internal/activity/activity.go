package activity

import (
	"slices"
	"sync"
	"time"

	"github.com/utkuozdemir/kapi/internal/usage"
)

const (
	defaultCapacity   = 100
	defaultQueryLimit = 50
	maxQueryLimit     = 500
)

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
	KindImage     Kind = "image"
	KindAudio     Kind = "audio"
	KindRerank    Kind = "rerank"
	KindDecision  Kind = "decision"
)

// ResultFilter selects which request outcomes match a Query.
type ResultFilter string

const (
	ResultAll    ResultFilter = "all"
	ResultOK     ResultFilter = "ok"
	ResultDenied ResultFilter = "denied"
	ResultError  ResultFilter = "error"
)

// SortOrder selects how Query results are ordered.
type SortOrder string

const (
	SortNewest       SortOrder = "newest"
	SortOldest       SortOrder = "oldest"
	SortDurationDesc SortOrder = "duration_desc"
)

// Query describes filters, ordering, and cursor bounds for Store.Query.
type Query struct {
	User     string
	Client   string
	Model    string
	Kind     Kind
	Endpoint string
	Result   ResultFilter
	Reason   string
	Since    time.Time
	Until    time.Time
	Sort     SortOrder
	Before   uint64
	After    uint64
	Limit    int
}

// Page holds one filtered, sorted page of request records and retention metadata.
type Page struct {
	Total      int
	Denied     int
	Matched    int
	Capacity   int
	OldestAt   time.Time
	NextBefore uint64
	Events     []Record
}

// KindForEndpoint returns the workload Kind for an allowlisted inference endpoint.
func KindForEndpoint(endpoint usage.Endpoint) Kind {
	switch endpoint {
	case usage.EndpointEmbeddings:
		return KindEmbedding
	case usage.EndpointAudioTranscriptions, usage.EndpointAudioSpeech:
		return KindAudio
	case usage.EndpointRerank:
		return KindRerank
	case usage.EndpointSystemOne:
		return KindDecision
	case usage.EndpointImagesGenerations, usage.EndpointImagesEdits:
		return KindImage
	case usage.EndpointChatCompletions, usage.EndpointResponses, usage.EndpointCompletions, usage.EndpointMessages:
		return KindChat
	default:
		return KindChat
	}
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

// Query filters, sorts, and cursor-paginates retained records.
func (s *Store) Query(q Query) Page {
	limit := q.Limit
	if limit <= 0 {
		limit = defaultQueryLimit
	}

	limit = min(limit, maxQueryLimit)

	s.mu.RLock()
	defer s.mu.RUnlock()

	page := Page{
		Capacity: len(s.buf),
		Events:   []Record{},
	}
	if s.count > 0 {
		page.OldestAt = s.buf[s.head].At
	}

	matched := make([]Record, 0, s.count)
	for i := range s.count {
		rec := s.buf[(s.head+i)%len(s.buf)]
		if rec.Denied {
			page.Denied++
		}

		page.Total++

		if !matchesQuery(rec, q) {
			continue
		}

		page.Matched++

		if q.Before > 0 && rec.ID >= q.Before {
			continue
		}

		if q.After > 0 && rec.ID <= q.After {
			continue
		}

		matched = append(matched, rec)
	}

	sortOrder := q.Sort
	if sortOrder == "" {
		sortOrder = SortNewest
	}

	slices.SortFunc(matched, func(a, b Record) int {
		switch sortOrder {
		case SortOldest:
			return cmpUint64(a.ID, b.ID)
		case SortDurationDesc:
			if a.Duration != b.Duration {
				if a.Duration > b.Duration {
					return -1
				}

				return 1
			}

			return cmpUint64(b.ID, a.ID)
		case SortNewest:
			return cmpUint64(b.ID, a.ID)
		default:
			return cmpUint64(b.ID, a.ID)
		}
	})

	if len(matched) > limit {
		page.Events = matched[:limit]
		if sortOrder == SortNewest {
			page.NextBefore = page.Events[len(page.Events)-1].ID
		}
	} else if len(matched) > 0 {
		page.Events = matched
	}

	return page
}

func matchesQuery(rec Record, q Query) bool {
	if q.User != "" && rec.UserID != q.User {
		return false
	}

	if q.Client != "" && rec.ClientID != q.Client {
		return false
	}

	if q.Model != "" && rec.Model != q.Model {
		return false
	}

	if q.Kind != "" && rec.Kind != q.Kind {
		return false
	}

	if q.Endpoint != "" && rec.Endpoint != q.Endpoint {
		return false
	}

	if q.Reason != "" && rec.Reason != q.Reason {
		return false
	}

	if !q.Since.IsZero() && rec.At.Before(q.Since) {
		return false
	}

	if !q.Until.IsZero() && rec.At.After(q.Until) {
		return false
	}

	switch q.Result {
	case "", ResultAll:
		return true
	case ResultOK:
		return !rec.Denied && rec.Status >= 200 && rec.Status < 400
	case ResultDenied:
		return rec.Denied
	case ResultError:
		return !rec.Denied && (rec.Status < 200 || rec.Status >= 400)
	default:
		return true
	}
}

func cmpUint64(a, b uint64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}
