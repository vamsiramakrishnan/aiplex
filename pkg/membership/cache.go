package membership

import (
	"context"
	"fmt"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

type cacheEntry struct {
	snapshot Snapshot
	until    time.Time
	used     uint64
}

// flightResult is what one coalesced authority read hands to every caller
// waiting on it: the snapshot and the invalidation generation it was read in.
type flightResult struct {
	snapshot   Snapshot
	generation uint64
}

// Cache coalesces reads without extending authority freshness. Its TTL is a
// revocation-latency bound, not a synthetic directory-observation timestamp.
// Directory event consumers can Invalidate with a minimum observation time;
// in-flight results acquired before that invalidation cannot repopulate it.
type Cache struct {
	source   Authority
	ttl      time.Duration
	capacity int
	digest   string
	mu       sync.Mutex
	entries  map[string]cacheEntry
	flights  singleflight.Group
	// holds counts, per key, the callers waiting on a read plus the read
	// itself. Its size is bounded by capacity, so abandoned reads still count.
	holds      map[string]int
	generation map[string]uint64
	notBefore  map[string]time.Time
	sequence   uint64
}

func NewCache(source Authority, ttl time.Duration, capacity int) (*Cache, error) {
	if !ValidAuthority(source) || ttl < 0 || ttl > 5*time.Minute || capacity < 1 || capacity > 100000 {
		return nil, fmt.Errorf("bounded membership cache configuration required")
	}
	return &Cache{source: source, ttl: ttl, capacity: capacity, digest: Digest(struct {
		Source   string
		TTL      time.Duration
		Capacity int
	}{source.ConfigurationDigest(), ttl, capacity}), entries: map[string]cacheEntry{}, holds: map[string]int{}, generation: map[string]uint64{}, notBefore: map[string]time.Time{}}, nil
}
func (c *Cache) ConfigurationDigest() string { return c.digest }
func (c *Cache) Invalidate(q Query, notBefore time.Time) error {
	if q.Validate() != nil || notBefore.IsZero() {
		return ErrInvalidEvidence
	}
	key := Digest(q)
	c.mu.Lock()
	defer c.mu.Unlock()
	// Revocation watermarks are retained. Bound their storage as strictly as
	// normal entries instead of forgetting a revoked subject under pressure.
	if _, ok := c.notBefore[key]; !ok && len(c.notBefore) >= c.capacity {
		return ErrUnavailable
	}
	if notBefore.After(c.notBefore[key]) {
		c.notBefore[key] = notBefore
	}
	c.generation[key]++
	delete(c.entries, key)
	return nil
}
func (c *Cache) Resolve(ctx context.Context, q Query, now time.Time) (Snapshot, error) {
	if q.Validate() != nil || now.IsZero() {
		return Snapshot{}, ErrInvalidEvidence
	}
	key := Digest(q)
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	c.mu.Lock()
	if e, ok := c.entries[key]; ok && now.Before(e.until) && now.Before(e.snapshot.ExpiresAt) && !e.snapshot.IssuedAt.Before(c.notBefore[key]) {
		c.sequence++
		e.used = c.sequence
		c.entries[key] = e
		c.mu.Unlock()
		return Clone(e.snapshot), nil
	}
	if _, held := c.holds[key]; !held && len(c.holds) >= c.capacity {
		c.mu.Unlock()
		return Snapshot{}, ErrUnavailable
	}
	c.holds[key]++
	c.mu.Unlock()
	// Concurrent callers for one query share a single authority read, made
	// with the first caller's context and clock.
	ch := c.flights.DoChan(key, func() (any, error) { return c.read(ctx, key, q, now) })
	select {
	case res := <-ch:
		c.mu.Lock()
		c.releaseLocked(key)
		result, _ := res.Val.(flightResult)
		err := res.Err
		// An invalidation after the read began fences its result. An
		// authority error is kept as is: it is already a failure, and its
		// reason helps operators.
		if err == nil && (c.generation[key] != result.generation || result.snapshot.IssuedAt.Before(c.notBefore[key])) {
			err = ErrUnavailable
		}
		snapshot := Clone(result.snapshot)
		c.mu.Unlock()
		if err != nil {
			return Snapshot{}, err
		}
		return snapshot, nil
	case <-ctx.Done():
		c.mu.Lock()
		c.releaseLocked(key)
		c.mu.Unlock()
		return Snapshot{}, ctx.Err()
	}
}

func (c *Cache) releaseLocked(key string) {
	if c.holds[key]--; c.holds[key] <= 0 {
		delete(c.holds, key)
	}
}

// read is one coalesced authority read. A panic in the authority is reported
// as unavailable to every waiting caller instead of crashing the process.
func (c *Cache) read(ctx context.Context, key string, q Query, now time.Time) (result any, err error) {
	c.mu.Lock()
	c.holds[key]++ // the read's own hold; a caller's hold already counts the key
	generation := c.generation[key]
	// A caller that missed the cache just before an earlier read stored its
	// result starts a new flight; it is answered from that entry instead of
	// asking the authority again.
	if e, ok := c.entries[key]; ok && now.Before(e.until) && now.Before(e.snapshot.ExpiresAt) && !e.snapshot.IssuedAt.Before(c.notBefore[key]) {
		c.releaseLocked(key)
		c.mu.Unlock()
		return flightResult{snapshot: Clone(e.snapshot), generation: generation}, nil
	}
	c.mu.Unlock()
	defer func() {
		if recover() != nil {
			result, err = flightResult{generation: generation}, ErrUnavailable
		}
		c.mu.Lock()
		c.releaseLocked(key)
		c.mu.Unlock()
	}()
	snapshot, err := c.source.Resolve(ctx, q, now)
	c.mu.Lock()
	defer c.mu.Unlock()
	// A fenced result is discarded; an authority error is kept as is (it is
	// already a failure, and its reason helps operators).
	if err == nil && (c.generation[key] != generation || snapshot.IssuedAt.Before(c.notBefore[key])) {
		err = ErrUnavailable
	}
	if err == nil {
		if len(c.entries) >= c.capacity {
			var oldest string
			var age uint64
			for k, e := range c.entries {
				if oldest == "" || e.used < age {
					oldest, age = k, e.used
				}
			}
			delete(c.entries, oldest)
		}
		until := now.Add(c.ttl)
		if snapshot.ExpiresAt.Before(until) {
			until = snapshot.ExpiresAt
		}
		c.sequence++
		c.entries[key] = cacheEntry{Clone(snapshot), until, c.sequence}
	}
	return flightResult{snapshot: Clone(snapshot), generation: generation}, err
}
