package identityplex

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/golang-lru/v2/simplelru"
)

// VersionedSessionSecretStore opts into broker-local access-token refresh.
// GetSessionVersion must perform the same authoritative lookup as Get, returning
// an immutable nonempty version that changes on every write (including identical
// reauthorization). With forRefresh=true, it must also run any pre-exchange
// cleanup checks. Stores without this contract persist every refresh.
type VersionedSessionSecretStore interface {
	SessionSecretStore
	GetSessionVersion(ctx context.Context, tenant, key string, forRefresh bool) (sealed []byte, version string, err error)
}

// A snapshot lives only for one broker operation. The digest binds a flight and
// its reusable access token to the exact grant, version and normalized profile.
// Fixed-size hashes avoid retaining session or profile bytes in either key.
type grantSnapshot struct {
	OAuthSession
	key     string
	binding [sha256.Size]byte
}

func grantBinding(raw []byte, version string, profile OAuthProfile) [sha256.Size]byte {
	config, _ := json.Marshal(profile)
	var parts [3 * sha256.Size]byte
	grant, revision, settings := sha256.Sum256(raw), sha256.Sum256([]byte(version)), sha256.Sum256(config)
	copy(parts[:], grant[:])
	copy(parts[sha256.Size:], revision[:])
	copy(parts[2*sha256.Size:], settings[:])
	return sha256.Sum256(parts[:])
}

const (
	maxLocalAccessTokens = 4096
	maxLocalAccessBytes  = 8 << 20
)

// Keep at most one short-lived token per session. In particular, never retain
// the refresh token, ID token, sealed bytes or a pointer to the snapshot.
type localAccessToken struct {
	binding  [sha256.Size]byte
	token    string
	issued   time.Time
	expires  time.Time
	deadline time.Time // monotonic limit, independent of the OAuth wall clock
}

func (localAccessToken) String() string   { return "localAccessToken(redacted)" }
func (localAccessToken) GoString() string { return "localAccessToken(redacted)" }

type accessOverlay struct {
	mu      sync.Mutex
	entries *simplelru.LRU[string, localAccessToken]
	bytes   int
	closed  bool
}

func newAccessOverlay(store SessionSecretStore) *accessOverlay {
	if _, ok := store.(VersionedSessionSecretStore); !ok {
		return nil
	}
	o := &accessOverlay{}
	// Every operation, including callbacks on eviction and purge, runs
	// under the overlay lock. The LRU enforces the entry limit.
	entries, err := simplelru.NewLRU(maxLocalAccessTokens, func(_ string, entry localAccessToken) {
		o.bytes -= len(entry.token)
	})
	if err != nil {
		return nil // Fall back to the existing durable refresh path.
	}
	o.entries = entries
	return o
}

func (o *accessOverlay) forget(key string) {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.entries.Remove(key)
}

func (o *accessOverlay) close() {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.closed = true
	o.entries.Purge()
}

func (o *accessOverlay) remember(s grantSnapshot, deadline time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed || len(s.AccessToken) > maxLocalAccessBytes {
		return
	}
	// Updating a key via Add alone would skip the eviction callback.
	o.entries.Remove(s.key)
	for o.bytes+len(s.AccessToken) > maxLocalAccessBytes {
		o.entries.RemoveOldest()
	}
	o.entries.Add(s.key, localAccessToken{
		binding: s.binding, token: strings.Clone(s.AccessToken),
		issued: s.UpdatedAt, expires: s.ExpiresAt, deadline: deadline,
	})
	o.bytes += len(s.AccessToken)
}

// Apply only after a successful authoritative read. Discard mismatches rather
// than allowing a previous generation or profile to become reusable later.
func (o *accessOverlay) apply(s *grantSnapshot, now time.Time, lead time.Duration) {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	entry, ok := o.entries.Get(s.key)
	if !ok {
		return
	}
	if entry.binding != s.binding {
		o.entries.Remove(s.key)
		return
	}
	if entry.token == "" || now.Before(entry.issued) || !now.Add(lead).Before(entry.expires) || time.Until(entry.deadline) <= lead {
		// The next read in the same flight must not revive the older durable
		// token after a clock rewind. Retain just a bounded stale marker.
		if entry.token != "" {
			o.entries.Remove(s.key)
			o.entries.Add(s.key, localAccessToken{binding: s.binding})
		}
		s.ExpiresAt = time.Time{}
		return
	}
	s.AccessToken, s.ExpiresAt = entry.token, entry.expires
}

// cachedAccessToken stores a short-lived per-replica copy of a validated
// delegated access token to avoid reading Secret Manager on every request.
// It never stores refresh tokens, ID tokens, or sealed session bytes.
type cachedAccessToken struct {
	profileDigest [sha256.Size]byte
	token         string
	issued        time.Time
	expires       time.Time
	cacheUntil    time.Time
	deadline      time.Time // monotonic cap: min(ttl, remaining token lifetime)
}

func (cachedAccessToken) String() string   { return "cachedAccessToken(redacted)" }
func (cachedAccessToken) GoString() string { return "cachedAccessToken(redacted)" }

type sessionReadCache struct {
	mu      sync.Mutex
	ttl     time.Duration
	entries *simplelru.LRU[string, cachedAccessToken]
	gens    map[string]uint64
	bytes   int
	closed  bool
}

func newSessionReadCache(ttl time.Duration) *sessionReadCache {
	if ttl <= 0 {
		return nil
	}
	c := &sessionReadCache{
		ttl:  ttl,
		gens: make(map[string]uint64),
	}
	entries, err := simplelru.NewLRU(maxLocalAccessTokens, func(_ string, entry cachedAccessToken) {
		c.bytes -= len(entry.token)
	})
	if err != nil {
		return nil
	}
	c.entries = entries
	return c
}

func profileDigest(profile OAuthProfile) [sha256.Size]byte {
	config, _ := json.Marshal(profile)
	return sha256.Sum256(config)
}

func (c *sessionReadCache) generation(key string) uint64 {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gens[key]
}

func (c *sessionReadCache) invalidate(key string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gens[key]++
	if len(c.gens) > maxLocalAccessTokens*2 {
		clear(c.gens)
		c.gens[key] = 1
	}
	c.entries.Remove(key)
}

func (c *sessionReadCache) close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	c.entries.Purge()
	clear(c.gens)
}

func (c *sessionReadCache) get(key string, digest [sha256.Size]byte, now time.Time, lead time.Duration) (string, bool) {
	if c == nil {
		return "", false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return "", false
	}
	entry, ok := c.entries.Get(key)
	if !ok {
		return "", false
	}
	if entry.profileDigest != digest || entry.token == "" ||
		now.Before(entry.issued) || !now.Before(entry.cacheUntil) ||
		!now.Before(entry.expires) || time.Until(entry.deadline) <= 0 {
		c.entries.Remove(key)
		return "", false
	}
	return entry.token, true
}

func (c *sessionReadCache) put(key string, digest [sha256.Size]byte, gen uint64, token string, issued, expires, now time.Time, lead time.Duration, refreshable bool) {
	if c == nil || token == "" || len(token) > maxLocalAccessBytes {
		return
	}
	effectiveLead := time.Duration(0)
	if refreshable {
		effectiveLead = lead
	}
	usableUntil := expires.Add(-effectiveLead)
	if !now.Before(usableUntil) || now.Before(issued) {
		return
	}
	cacheUntil := now.Add(c.ttl)
	if usableUntil.Before(cacheUntil) {
		cacheUntil = usableUntil
	}
	rem := cacheUntil.Sub(now)
	if rem <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.gens[key] != gen {
		return
	}
	c.entries.Remove(key)
	for c.bytes+len(token) > maxLocalAccessBytes {
		c.entries.RemoveOldest()
	}
	c.entries.Add(key, cachedAccessToken{
		profileDigest: digest,
		token:         strings.Clone(token),
		issued:        issued,
		expires:       expires,
		cacheUntil:    cacheUntil,
		deadline:      time.Now().Add(rem),
	})
	c.bytes += len(token)
}

func sameScopeSet(a, b []string) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	setA := make(map[string]struct{}, len(a))
	for _, s := range a {
		if s = strings.TrimSpace(s); s != "" {
			setA[s] = struct{}{}
		}
	}
	setB := make(map[string]struct{}, len(b))
	for _, s := range b {
		if s = strings.TrimSpace(s); s != "" {
			setB[s] = struct{}{}
		}
	}
	if len(setA) != len(setB) {
		return false
	}
	for s := range setA {
		if _, ok := setB[s]; !ok {
			return false
		}
	}
	return true
}
