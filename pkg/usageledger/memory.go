package usageledger

import (
	"context"
	"iter"
	"sort"
	"sync"
	"time"
)

// DefaultMemoryRecordsPerTenant bounds the in-memory store per tenant.
const DefaultMemoryRecordsPerTenant = 100_000

// MemoryStore keeps records in process per tenant, bounded by age and count.
// It is intended for development and tests.
type MemoryStore struct {
	mu        sync.RWMutex
	tenants   map[string]*tenantRecords
	ids       map[string]map[string]bool
	retention time.Duration
	maxPer    int
	maxTokens int64
	now       func() time.Time
}

type MemoryOption func(*MemoryStore)

// WithRetention bounds record age; zero keeps DefaultRetention.
func WithRetention(d time.Duration) MemoryOption {
	return func(s *MemoryStore) {
		if d > 0 {
			s.retention = d
		}
	}
}

// WithMaxRecordsPerTenant bounds the number of records kept per tenant.
func WithMaxRecordsPerTenant(n int) MemoryOption {
	return func(s *MemoryStore) {
		if n > 0 {
			s.maxPer = n
		}
	}
}

// WithMaxTokens overrides MaxRecordTokens for records appended to this store.
func WithMaxTokens(maxTokens int64) MemoryOption {
	return func(s *MemoryStore) {
		if maxTokens > 0 {
			s.maxTokens = maxTokens
		}
	}
}

// WithClock replaces the retention clock (tests).
func WithClock(now func() time.Time) MemoryOption {
	return func(s *MemoryStore) {
		if now != nil {
			s.now = now
		}
	}
}

func NewMemoryStore(opts ...MemoryOption) *MemoryStore {
	s := &MemoryStore{tenants: map[string]*tenantRecords{}, ids: map[string]map[string]bool{}, retention: DefaultRetention, maxPer: DefaultMemoryRecordsPerTenant, now: time.Now}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

func (s *MemoryStore) Append(ctx context.Context, r Record) error {
	if err := r.ValidateWith(ValidationOptions{MaxTokens: s.maxTokens}); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ids[r.TenantID] == nil {
		s.ids[r.TenantID] = map[string]bool{}
	}
	if s.ids[r.TenantID][r.ID] {
		return ErrConflict
	}
	t := s.tenants[r.TenantID]
	if t == nil {
		t = &tenantRecords{}
		s.tenants[r.TenantID] = t
	}
	class := &t.reported
	if IsAuthoritativeManagedSource(r.Source) {
		class = &t.managed
	}
	class.insert(r.Clone(), s.maxPer)
	s.ids[r.TenantID][r.ID] = true
	cutoff := s.now().Add(-s.retention)
	s.prune(r.TenantID, &t.managed, cutoff)
	s.prune(r.TenantID, &t.reported, cutoff)
	return nil
}

// tenantRecords holds one tenant's history. Authoritative managed sources
// (SourceManaged and SourceEgressCallout) and the rest each have an independent
// maxPer quota, so unverified reported floods can never evict managed history.
type tenantRecords struct{ managed, reported recordRing }

// newestFirst yields every stored record of both classes in List order. The
// pointer is the stored slot and is valid only under the store lock.
func (t *tenantRecords) newestFirst() iter.Seq[*Record] {
	return func(yield func(*Record) bool) {
		if t == nil {
			return
		}
		m, r := t.managed.n-1, t.reported.n-1
		for m >= 0 || r >= 0 {
			var next *Record
			if r < 0 || (m >= 0 && newer(t.managed.at(m), t.reported.at(r))) {
				next, m = t.managed.at(m), m-1
			} else {
				next, r = t.reported.at(r), r-1
			}
			if !yield(next) {
				return
			}
		}
	}
}

// newer is Less without copying the records.
func newer(a, b *Record) bool {
	if a.StartedAt.Equal(b.StartedAt) {
		return a.ID > b.ID
	}
	return a.StartedAt.After(b.StartedAt)
}

// recordRing is a circular buffer of records, oldest first in Less order. Both
// appending the newest record and dropping the oldest leave the others in
// place. It holds at most maxPer+1 slots.
type recordRing struct {
	buf     []Record
	head, n int
}

// at returns the slot of the i-th oldest record. The buffer is filled from its
// end, so a newest-first scan walks memory forwards.
func (q *recordRing) at(i int) *Record { return &q.buf[len(q.buf)-1-(q.head+i)%len(q.buf)] }

// insert stores r in order. It moves only the records newer than r, so a record
// that finishes slightly out of order stays cheap.
func (q *recordRing) insert(r Record, maxPer int) {
	if q.n == len(q.buf) {
		q.grow(maxPer)
	}
	i := sort.Search(q.n, func(i int) bool { return newer(q.at(i), &r) })
	for j := q.n; j > i; j-- {
		*q.at(j) = *q.at(j - 1)
	}
	*q.at(i) = r
	q.n++
}

// grow doubles a full buffer, up to the one slot past maxPer that an insert
// needs before the oldest record is dropped.
func (q *recordRing) grow(maxPer int) {
	size := max(2*len(q.buf), 8)
	if size > maxPer {
		size = maxPer + 1
	}
	grown := recordRing{buf: make([]Record, size), n: q.n}
	for i := range q.n {
		*grown.at(i) = *q.at(i)
	}
	*q = grown
}

// prune drops the records of one class that are older than the cutoff or beyond
// maxPer. Both are at the old end, so the cost is proportional to what is
// dropped. Callers hold the write lock.
func (s *MemoryStore) prune(tenant string, q *recordRing, cutoff time.Time) {
	for q.n > 0 && (q.n > s.maxPer || q.at(0).StartedAt.Before(cutoff)) {
		oldest := q.at(0)
		delete(s.ids[tenant], oldest.ID)
		*oldest = Record{} // release what the slot referenced
		q.head = (q.head + 1) % len(q.buf)
		q.n--
	}
}

func (s *MemoryStore) expired(r Record) bool {
	return r.StartedAt.Before(s.now().Add(-s.retention))
}

func (s *MemoryStore) Get(ctx context.Context, tenant, id string) (Record, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for r := range s.tenants[tenant].newestFirst() {
		if r.ID == id && r.TenantID == tenant {
			if s.expired(*r) {
				return Record{}, ErrNotFound
			}
			return r.Clone(), nil
		}
	}
	return Record{}, ErrNotFound
}

func (s *MemoryStore) List(ctx context.Context, tenant string, q Query) (Page, error) {
	limit, err := NormalizeLimit(q.Limit)
	if err != nil {
		return Page{}, err
	}
	var position *Position
	if q.Cursor != "" {
		p, err := DecodeCursor(q.Cursor)
		if err != nil {
			return Page{}, err
		}
		position = &p
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	page := Page{Records: []Record{}}
	for r := range s.tenants[tenant].newestFirst() {
		if err := ctx.Err(); err != nil {
			return Page{}, err
		}
		if position != nil && !position.After(*r) {
			continue
		}
		page.Scanned++
		if r.TenantID != tenant || s.expired(*r) || !q.Filter.Matches(*r) {
			continue
		}
		if len(page.Records) == limit {
			page.NextCursor = EncodeCursor(page.Records[limit-1])
			break
		}
		page.Records = append(page.Records, r.Clone())
	}
	return page, nil
}

// BackfillCost sets the cost of a record whose cost is still unknown (see
// CostBackfiller). It never replaces a settled or estimated cost.
func (s *MemoryStore) BackfillCost(ctx context.Context, tenant, id string, cost Cost) (bool, error) {
	if err := cost.Validate(); err != nil || cost.Basis == BasisUnknown {
		return false, invalid("backfilled cost must be a valid known cost")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for r := range s.tenants[tenant].newestFirst() {
		if r.ID == id && r.TenantID == tenant && !s.expired(*r) {
			if r.Cost.Basis != BasisUnknown {
				return false, nil
			}
			updated := r.Clone()
			updated.Cost = cost
			*r = updated
			return true, nil
		}
	}
	return false, ErrNotFound
}

var (
	_ Store          = (*MemoryStore)(nil)
	_ CostBackfiller = (*MemoryStore)(nil)
)
