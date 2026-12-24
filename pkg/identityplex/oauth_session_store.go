package identityplex

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"
)

// SharedSessionStore is a SessionSecretStore whose replicas agree on the
// version of each session. A broker may then keep access tokens in memory: it
// asks for the version before every use, so a sign-out, a new sign-in or a
// refused grant on one replica applies to the next call on every other one.
//
// Put stores the session of a new sign-in, Delete signs the user out and
// removes the grant. A version is never used again, not even for identical
// bytes. A method that takes one returns ErrSessionChanged when the session is
// no longer at it.
type SharedSessionStore interface {
	SessionSecretStore
	// SessionVersion returns the version that GetSessionVersion would return,
	// without reading the secret, or "" when only GetSessionVersion can tell.
	SessionVersion(ctx context.Context, tenant, key string) (string, error)
	GetSessionVersion(ctx context.Context, tenant, key string) (sealed []byte, version string, err error)

	// PrepareRefresh removes replaced versions that may still hold a grant. The
	// refresh token must not be exchanged when it fails.
	PrepareRefresh(ctx context.Context, tenant, key, version string) error
	// ClaimRefresh reserves the exchange of the refresh token for claim, a name
	// that the caller chooses and can repeat. It returns ErrRefreshClaimed while
	// another claim holds, or ErrNotStored when RenewClaim made that claim. A
	// claim ends with ReleaseRefresh, with the version unless the user signs out,
	// or after RefreshClaimLife.
	ClaimRefresh(ctx context.Context, tenant, key, version, claim string) error
	// RenewClaim is for a broker that has exchanged the refresh token and keeps
	// the new one, because ReplaceSession has failed. The claim is its own from
	// now, whoever had it. ErrSessionChanged means that ReplaceSession has no use
	// for the new grant any more.
	RenewClaim(ctx context.Context, tenant, key, version, claim string) error
	ReleaseRefresh(ctx context.Context, tenant, key, claim string) error
	// ReplaceSession stores a refreshed grant and returns its version. When the
	// user has signed out meanwhile, it keeps the grant for the revocation and
	// returns ErrSessionChanged. After any other error the broker keeps the grant
	// and repeats the call.
	ReplaceSession(ctx context.Context, tenant, key, version string, sealed []byte) (string, error)

	// EndSession keeps reason for later refusals until the next Put. Any error
	// other than ErrSessionChanged means that the end is not recorded.
	EndSession(ctx context.Context, tenant, key, version, reason string) error
	// SignOut ends the session. Its grant stays for the provider, until
	// RemoveGrant, Delete or the next Put.
	SignOut(ctx context.Context, tenant, key string) error
	// UnrevokedGrant returns the grant that the provider has to revoke since the
	// user signed out, or nil. It returns ErrRefreshClaimed while a refresh or a
	// sign-in may still replace the grant. It never ends a session, so a caller
	// can repeat it although the user may have signed in again.
	UnrevokedGrant(ctx context.Context, tenant, key string) (sealed []byte, version string, err error)
	// RemoveGrant removes the grant that UnrevokedGrant returned with version. It
	// does nothing after a new sign-in, and returns ErrGrantNotRevoked when a
	// refresh has replaced the grant or a broker keeps a newer one.
	RemoveGrant(ctx context.Context, tenant, key, version string) error
}

var (
	// ErrSessionChanged means that another write replaced the session. Load it again.
	ErrSessionChanged = errors.New("delegated OAuth session changed")
	// ErrRefreshClaimed means that another replica exchanges the refresh token.
	ErrRefreshClaimed = errors.New("another replica refreshes the delegated OAuth session")
	// ErrNotStored means that a replica has exchanged the refresh token and keeps
	// the new one until the store takes it. Nobody else can refresh the session.
	ErrNotStored = &SessionUnavailableError{Reason: OAuthReasonStorageUnavailable, Err: errors.New("the refreshed session is not stored yet")}

	// The user is signed out on every replica after these two, but the store
	// still holds the grant. A repeated sign-out continues. After any other
	// error of a sign-out the session may still be in use.
	ErrGrantNotRevoked = errors.New("signed out, but the provider has not revoked the grant yet")
	ErrGrantNotRemoved = errors.New("signed out, but the stored grant has not been removed yet")
)

// RefreshClaimLife covers what the holder of a claim can still do, the exchange
// and the write of its result, and clocks that differ between replicas.
const RefreshClaimLife = refreshTimeout + commitTimeout + 15*time.Second

// Reasons why a user has to sign in again. A provider's refusal adds
// OAuthReasonInvalidGrant and OAuthReasonSessionPolicy.
const (
	OAuthReasonNoSession     = "session_required"
	OAuthReasonSignedOut     = "signed_out"
	OAuthReasonStoragePolicy = "session_storage_policy_mismatch"
	// OAuthReasonNoPrincipal means that the request has no verified user whose
	// session could be used. Signing in does not change that.
	OAuthReasonNoPrincipal = "principal_required"
)

// Reasons why a session cannot be used for now. Nothing is lost.
const (
	OAuthReasonStorageUnavailable = "session_storage_unavailable"
	OAuthReasonStorageRateLimited = "session_storage_rate_limited"
	OAuthReasonCleanupPending     = "session_cleanup_pending"
	OAuthReasonRefreshFailed      = "token_refresh_failed"
)

// SessionEndedError means that the user has to sign in again.
type SessionEndedError struct{ Reason string }

func (e *SessionEndedError) Error() string {
	return ErrDelegatedOAuthRequired.Error() + ": " + e.Reason
}

func (e *SessionEndedError) Is(target error) bool {
	return target == ErrDelegatedOAuthRequired || target == ErrSessionNotFound
}

// SessionUnavailableError means that the session cannot be used for now. Err
// adds detail for logs and never holds token material.
type SessionUnavailableError struct {
	Reason string
	// RetryAfter is 0 when nobody can say for how long.
	RetryAfter time.Duration
	Err        error
}

func (e *SessionUnavailableError) Error() string {
	text := "delegated OAuth session temporarily unavailable: " + e.Reason
	if e.Err != nil {
		text += ": " + e.Err.Error()
	}
	return text
}

func (e *SessionUnavailableError) Unwrap() error { return e.Err }

// plainSessions adapts a store without shared versions. Only the stored bytes
// show a change, so the broker reads them on every call and stores every
// refresh. The check before a write is atomic in one broker only.
type plainSessions struct {
	SessionSecretStore
	mu    sync.Mutex
	locks map[string]*keyedMutex
}

type keyedMutex struct {
	mu   sync.Mutex
	refs int
}

func (p *plainSessions) lock(key string) func() {
	p.mu.Lock()
	l := p.locks[key]
	if l == nil {
		l = &keyedMutex{}
		p.locks[key] = l
	}
	l.refs++
	p.mu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		p.mu.Lock()
		defer p.mu.Unlock()
		if l.refs--; l.refs == 0 {
			delete(p.locks, key)
		}
	}
}

func (p *plainSessions) Put(ctx context.Context, tenant, key string, sealed []byte) error {
	defer p.lock(key)()
	return p.SessionSecretStore.Put(ctx, tenant, key, sealed)
}

func (p *plainSessions) Delete(ctx context.Context, tenant, key string) error {
	defer p.lock(key)()
	return p.SessionSecretStore.Delete(ctx, tenant, key)
}

func sessionDigest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// signedOutPrefix marks the stored bytes of a user who signed out and whose
// grant is not revoked yet. A sealed session is JSON and never begins with it.
var signedOutPrefix = []byte("signed-out:")

func (*plainSessions) SessionVersion(context.Context, string, string) (string, error) {
	return "", nil
}

func (p *plainSessions) GetSessionVersion(ctx context.Context, tenant, key string) ([]byte, string, error) {
	raw, err := p.Get(ctx, tenant, key)
	if err != nil {
		return nil, "", err
	}
	if bytes.HasPrefix(raw, signedOutPrefix) {
		return nil, "", &SessionEndedError{Reason: OAuthReasonSignedOut}
	}
	return raw, sessionDigest(raw), nil
}

func (p *plainSessions) unchanged(ctx context.Context, tenant, key, version string) error {
	_, current, err := p.GetSessionVersion(ctx, tenant, key)
	if errors.Is(err, ErrSessionNotFound) || (err == nil && current != version) {
		return ErrSessionChanged
	}
	return err
}

// PrepareRefresh finds nothing to remove: the store keeps one value per session.
func (p *plainSessions) PrepareRefresh(ctx context.Context, tenant, key, version string) error {
	return p.unchanged(ctx, tenant, key, version)
}

// ClaimRefresh has no place for a claim that another broker would see. Within
// one broker all callers share the exchange anyway. A sign-out therefore does
// not wait for it and can miss the refresh token that the provider issues at
// that moment.
func (*plainSessions) ClaimRefresh(context.Context, string, string, string, string) error { return nil }
func (*plainSessions) RenewClaim(context.Context, string, string, string, string) error   { return nil }
func (*plainSessions) ReleaseRefresh(context.Context, string, string, string) error       { return nil }

func (p *plainSessions) ReplaceSession(ctx context.Context, tenant, key, version string, sealed []byte) (string, error) {
	defer p.lock(key)()
	if err := p.unchanged(ctx, tenant, key, version); err != nil {
		return "", err
	}
	if err := p.SessionSecretStore.Put(ctx, tenant, key, sealed); err != nil {
		return "", err
	}
	return sessionDigest(sealed), nil
}

func (p *plainSessions) EndSession(ctx context.Context, tenant, key, version, _ string) error {
	defer p.lock(key)()
	if err := p.unchanged(ctx, tenant, key, version); err != nil {
		return err
	}
	return p.SessionSecretStore.Delete(ctx, tenant, key)
}

func (p *plainSessions) SignOut(ctx context.Context, tenant, key string) error {
	defer p.lock(key)()
	raw, err := p.Get(ctx, tenant, key)
	switch {
	case errors.Is(storeError(err), ErrSessionNotFound), bytes.HasPrefix(raw, signedOutPrefix):
		return nil
	case err != nil:
		return err
	}
	return p.SessionSecretStore.Put(ctx, tenant, key, slices.Concat(signedOutPrefix, raw))
}

func (p *plainSessions) UnrevokedGrant(ctx context.Context, tenant, key string) ([]byte, string, error) {
	raw, err := p.Get(ctx, tenant, key)
	if errors.Is(storeError(err), ErrSessionNotFound) {
		return nil, "", nil
	}
	sealed, ended := bytes.CutPrefix(raw, signedOutPrefix)
	if err != nil || !ended {
		return nil, "", err
	}
	return sealed, sessionDigest(sealed), nil
}

func (p *plainSessions) RemoveGrant(ctx context.Context, tenant, key, version string) error {
	defer p.lock(key)()
	raw, err := p.Get(ctx, tenant, key)
	if err == nil {
		if sealed, ended := bytes.CutPrefix(raw, signedOutPrefix); !ended || sessionDigest(sealed) != version {
			return nil
		}
		err = p.SessionSecretStore.Delete(ctx, tenant, key)
	}
	if err != nil && errors.Is(storeError(err), ErrSessionNotFound) {
		return nil
	}
	return err
}

// The memory store follows the shared contract, so development mode and tests
// take the same path as production.
type memorySession struct {
	sealed       []byte // after ended is set: a grant that is not revoked yet, or nil
	generation   uint64
	ended        string
	claim        string
	claimedUntil time.Time
	unstored     bool // the holder of the claim keeps the refreshed session
}

func (s memorySession) version() string { return strconv.FormatUint(s.generation, 10) }

func (s memorySession) live() bool { return s.sealed != nil && s.ended == "" }

// needs reports whether the result of a refresh of version still has a use: for
// calls, or after a sign-out for the provider.
func (s memorySession) needs(version string) bool {
	if s.ended == OAuthReasonSignedOut {
		s.generation--
	}
	return s.sealed != nil && s.version() == version
}

// next returns what follows s. Nothing but the count of changes stays.
func (s memorySession) next(sealed []byte, ended string) memorySession {
	return memorySession{sealed: bytes.Clone(sealed), generation: s.generation + 1, ended: ended}
}

func (m *MemorySessionSecretStore) SessionVersion(ctx context.Context, tenant, key string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	s := m.records[memoryStoreKey{tenant, key}]
	if !s.live() {
		return "", nil
	}
	return s.version(), nil
}

func (m *MemorySessionSecretStore) GetSessionVersion(ctx context.Context, tenant, key string) ([]byte, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	if tenant == "" || key == "" {
		return nil, "", fmt.Errorf("tenant and key are required")
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	s := m.records[memoryStoreKey{tenant, key}]
	switch {
	case s.live():
		return bytes.Clone(s.sealed), s.version(), nil
	case s.ended != "":
		return nil, "", &SessionEndedError{Reason: s.ended}
	}
	return nil, "", ErrSessionNotFound
}

// PrepareRefresh finds nothing to remove: a replaced session is gone at once.
func (m *MemorySessionSecretStore) PrepareRefresh(ctx context.Context, tenant, key, version string) error {
	return m.changeAt(ctx, tenant, key, version, func(*memorySession) error { return nil })
}

func (m *MemorySessionSecretStore) ClaimRefresh(ctx context.Context, tenant, key, version, claim string) error {
	return m.changeAt(ctx, tenant, key, version, func(s *memorySession) error {
		switch held := time.Now().Before(s.claimedUntil) && s.claim != claim; {
		case held && s.unstored:
			return ErrNotStored
		case held:
			return ErrRefreshClaimed
		}
		s.claim, s.claimedUntil, s.unstored = claim, time.Now().Add(RefreshClaimLife), false
		return nil
	})
}

func (m *MemorySessionSecretStore) RenewClaim(ctx context.Context, tenant, key, version, claim string) error {
	return m.change(ctx, tenant, key, func(s *memorySession) error {
		if !s.needs(version) {
			return ErrSessionChanged
		}
		s.claim, s.claimedUntil, s.unstored = claim, time.Now().Add(RefreshClaimLife), true
		return nil
	})
}

func (m *MemorySessionSecretStore) ReleaseRefresh(ctx context.Context, tenant, key, claim string) error {
	return m.change(ctx, tenant, key, func(s *memorySession) error {
		if s.claim == claim {
			s.claim, s.claimedUntil = "", time.Time{}
		}
		return nil
	})
}

func (m *MemorySessionSecretStore) ReplaceSession(ctx context.Context, tenant, key, version string, sealed []byte) (replaced string, err error) {
	if len(sealed) == 0 {
		return "", fmt.Errorf("non-empty value is required")
	}
	err = m.change(ctx, tenant, key, func(s *memorySession) error {
		if s.needs(version) {
			*s = s.next(sealed, s.ended)
			if s.live() {
				replaced = s.version()
			}
		}
		return nil
	})
	if err == nil && replaced == "" {
		err = ErrSessionChanged
	}
	return replaced, err
}

func (m *MemorySessionSecretStore) EndSession(ctx context.Context, tenant, key, version, reason string) error {
	return m.changeAt(ctx, tenant, key, version, func(s *memorySession) error {
		*s = s.next(nil, reason)
		return nil
	})
}

func (m *MemorySessionSecretStore) SignOut(ctx context.Context, tenant, key string) error {
	return m.change(ctx, tenant, key, func(s *memorySession) error {
		if s.ended != OAuthReasonSignedOut {
			s.generation, s.ended = s.generation+1, OAuthReasonSignedOut
		}
		return nil
	})
}

func (m *MemorySessionSecretStore) UnrevokedGrant(ctx context.Context, tenant, key string) (sealed []byte, version string, err error) {
	err = m.change(ctx, tenant, key, func(s *memorySession) error {
		switch {
		case s.ended != OAuthReasonSignedOut:
			return nil
		case time.Now().Before(s.claimedUntil):
			return ErrRefreshClaimed
		}
		sealed, version = bytes.Clone(s.sealed), s.version()
		return nil
	})
	return sealed, version, err
}

func (m *MemorySessionSecretStore) RemoveGrant(ctx context.Context, tenant, key, version string) error {
	return m.change(ctx, tenant, key, func(s *memorySession) error {
		switch {
		case s.ended == "" || s.sealed == nil:
		case s.version() != version || time.Now().Before(s.claimedUntil):
			return ErrGrantNotRevoked
		default:
			s.sealed = nil
		}
		return nil
	})
}

func (m *MemorySessionSecretStore) changeAt(ctx context.Context, tenant, key, version string, apply func(*memorySession) error) error {
	return m.change(ctx, tenant, key, func(s *memorySession) error {
		if !s.live() || s.version() != version {
			return ErrSessionChanged
		}
		return apply(s)
	})
}

// change keeps what apply makes of the session, unless apply fails.
func (m *MemorySessionSecretStore) change(ctx context.Context, tenant, key string, apply func(*memorySession) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if tenant == "" || key == "" {
		return fmt.Errorf("tenant and key are required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.records[memoryStoreKey{tenant, key}]
	if err := apply(&s); err != nil {
		return err
	}
	if m.records == nil {
		m.records = make(map[memoryStoreKey]memorySession)
	}
	m.records[memoryStoreKey{tenant, key}] = s
	return nil
}
