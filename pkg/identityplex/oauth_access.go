package identityplex

import (
	"crypto/sha256"
	"encoding/json"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/golang-lru/v2/simplelru"
)

// A snapshot lives only for one broker operation. Its version and the digest
// name the exact grant and the profile that it is used with.
type grantSnapshot struct {
	OAuthSession
	key     string
	version string
	digest  [sha256.Size]byte // of the profile
	claim   string            // of this replica for the exchange of the refresh token, or ""
}

// usable reports whether the access token of a refresh can still be used.
func (s grantSnapshot) usable(now, deadline time.Time) bool {
	return !now.Before(s.UpdatedAt) && now.Before(s.ExpiresAt) && time.Until(deadline) > 0
}

func profileDigest(profile OAuthProfile) [sha256.Size]byte {
	config, _ := json.Marshal(profile)
	return sha256.Sum256(config)
}

const (
	maxLocalAccessTokens = 4096
	maxLocalAccessBytes  = 8 << 20
)

// tokenOwner says whose token it is and how to refresh it.
type tokenOwner struct {
	tenant, principal string
	profile           OAuthProfile
}

// owns also compares the issuer: the profile may name another one by now, and
// the grant must not be sent there.
func (o tokenOwner) owns(s OAuthSession) bool {
	return s.TenantID == o.tenant && s.PrincipalID == o.principal && s.ProfileID == o.profile.ID && s.Issuer == o.profile.Issuer
}

// heldToken is the access token that this replica keeps for one session, without
// the rest of the grant.
type heldToken struct {
	tenant, principal, profileID string

	digest   [sha256.Size]byte // of the profile
	version  string
	token    string // empty once expired or refused: the session needs a refresh
	issued   time.Time
	expires  time.Time
	deadline time.Time // monotonic limit, independent of the OAuth wall clock
	checked  time.Time // monotonic time of the last secret read or write
	used     bool      // by a call since the token was issued
	overdue  bool      // its renewal was due before a call used it
	forced   bool      // replaced a token that an upstream refused
	renewal  *time.Timer
}

func (heldToken) String() string   { return "heldToken(redacted)" }
func (heldToken) GoString() string { return "heldToken(redacted)" }

// of reports whether e belongs to the grant and the profile of s.
func (e *heldToken) of(s grantSnapshot) bool { return e.version == s.version && e.digest == s.digest }

func (e *heldToken) fresh(now time.Time, lead time.Duration) bool {
	return e.token != "" && !now.Before(e.issued) && now.Add(lead).Before(e.expires) && time.Until(e.deadline) > lead
}

type accessTokens struct {
	mu      sync.Mutex
	entries *simplelru.LRU[string, *heldToken]
	bytes   int
	closed  bool
	lead    time.Duration
	renew   func(key, version string) // nil without refresh ahead of expiry
}

func newAccessTokens(lead time.Duration) *accessTokens {
	t := &accessTokens{lead: lead}
	// Every operation, including this callback, runs under the lock.
	t.entries, _ = simplelru.NewLRU(maxLocalAccessTokens, func(_ string, e *heldToken) {
		t.bytes -= len(e.token)
		e.stop()
	})
	return t
}

func (e *heldToken) stop() {
	if e.renewal != nil {
		e.renewal.Stop()
	}
}

// take returns a token whose session was read from storage at most ttl ago.
// The caller must still confirm its version.
func (t *accessTokens) take(key string, digest [sha256.Size]byte, now time.Time, ttl time.Duration) (token, version string, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, found := t.entries.Get(key)
	if !found || e.digest != digest || time.Since(e.checked) >= ttl || !e.fresh(now, t.lead) {
		return "", "", false
	}
	t.use(key, e)
	return e.token, e.version, true
}

// use counts a call. If the renewal was due while no call used the token, it
// starts now: the user is back and would wait when the token runs out.
func (t *accessTokens) use(key string, e *heldToken) {
	e.used = true
	if e.overdue {
		e.overdue = false
		t.arm(key, e, 0)
	}
}

// adopt runs after every successful read of the session from storage. A token
// renewed by this replica for the same grant replaces the older stored one.
func (t *accessTokens) adopt(owner tokenOwner, s *grantSnapshot, now, readAt time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, found := t.entries.Get(s.key)
	if found && e.of(*s) {
		if e.fresh(now, t.lead) {
			e.checked = readAt
			s.AccessToken, s.ExpiresAt = e.token, e.expires
			return
		}
		// Keep the entry as a marker: the stored token is older still, and a
		// clock that steps back must not revive it.
		if e.token != "" {
			t.bytes -= len(e.token)
			e.token, e.forced = "", false
		}
		s.ExpiresAt = time.Time{}
		return
	}
	t.entries.Remove(s.key)
	if s.RefreshToken == "" || now.Add(t.lead).Before(s.ExpiresAt) {
		t.hold(owner, *s, now, time.Now().Add(s.ExpiresAt.Sub(now)), readAt, false)
	}
}

// put stores the token of a refresh.
func (t *accessTokens) put(owner tokenOwner, s grantSnapshot, now, deadline time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	forced := false
	if e, ok := t.entries.Peek(s.key); ok {
		forced = e.token == "" && e.forced
	}
	t.entries.Remove(s.key)
	t.hold(owner, s, now, deadline, time.Now(), forced)
}

func (t *accessTokens) hold(owner tokenOwner, s grantSnapshot, now, deadline, checked time.Time, forced bool) {
	if t.closed || len(s.AccessToken) > maxLocalAccessBytes {
		return
	}
	for t.bytes+len(s.AccessToken) > maxLocalAccessBytes {
		t.entries.RemoveOldest()
	}
	issued := s.UpdatedAt
	if now.Before(issued) {
		issued = now // The clock of the replica that stored it is ahead.
	}
	e := &heldToken{
		tenant: owner.tenant, principal: owner.principal, profileID: owner.profile.ID,
		digest: s.digest, version: s.version,
		token: strings.Clone(s.AccessToken), issued: issued, expires: s.ExpiresAt, deadline: deadline,
		checked: checked, forced: forced,
	}
	t.entries.Add(s.key, e)
	t.bytes += len(e.token)
	if t.renew == nil || s.RefreshToken == "" {
		return
	}
	left := time.Until(deadline)
	ahead := min(maxRenewAhead, left/4)
	if wait := left - t.lead - time.Duration((0.5+rand.Float64()/2)*float64(ahead)); wait > 0 {
		t.arm(s.key, e, wait)
	}
}

const (
	maxRenewAhead    = 10 * time.Minute
	minRenewalWait   = 15 * time.Second
	maxTokenRenewals = 16
)

func (t *accessTokens) arm(key string, e *heldToken, wait time.Duration) {
	version := e.version
	e.renewal = time.AfterFunc(wait, func() { t.renew(key, version) })
}

// due returns the token when it should be renewed now: it still belongs to
// version and a call used it since it was issued. If none did, the renewal waits
// for the next call.
func (t *accessTokens) due(key, version string) (heldToken, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, ok := t.entries.Peek(key)
	if !ok || t.closed || e.version != version || e.token == "" {
		return heldToken{}, false
	}
	e.overdue = !e.used
	return *e, e.used
}

// later tries a renewal again while enough of the token's life is left.
func (t *accessTokens) later(key, version string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, ok := t.entries.Peek(key)
	if !ok || t.closed || e.version != version || e.token == "" {
		return
	}
	left := time.Until(e.deadline) - t.lead
	if wait := max(minRenewalWait, left/3); wait < left {
		t.arm(key, e, wait)
	}
}

// touch counts a token as used. take does the same for the fast path.
func (t *accessTokens) touch(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if e, ok := t.entries.Get(key); ok {
		t.use(key, e)
	}
}

// refuse marks a token that an upstream answered with 401. The next use
// refreshes it, once: a second 401 does not come from the token.
func (t *accessTokens) refuse(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, ok := t.entries.Peek(key)
	if !ok || e.forced || e.token == "" {
		return
	}
	t.bytes -= len(e.token)
	e.token, e.forced = "", true
	e.stop()
}

// expiry returns when the token held for the same grant expires.
func (t *accessTokens) expiry(s grantSnapshot, now time.Time) (time.Time, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, ok := t.entries.Peek(s.key)
	if !ok || !e.of(s) || !e.fresh(now, 0) {
		return time.Time{}, false
	}
	return e.expires, true
}

func (t *accessTokens) forget(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.entries.Remove(key)
}

func (t *accessTokens) close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closed = true
	t.entries.Purge()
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
