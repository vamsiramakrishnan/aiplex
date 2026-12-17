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
