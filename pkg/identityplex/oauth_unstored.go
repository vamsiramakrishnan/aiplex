package identityplex

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	mathrand "math/rand/v2"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
	"golang.org/x/sync/errgroup"
	"golang.org/x/time/rate"
)

const (
	// storeRetryWait lets a replica renew its claim several times before it runs
	// out. A sign-out waits longer than this for the new refresh token.
	storeRetryWait  = 10 * time.Second
	maxStoreRetries = 16
)

// unstoredSession is a refreshed session that the store has not taken. The
// provider has replaced the refresh token, so this replica has the only copy of
// the new one. The session stays at the version that it replaces.
type unstoredSession struct {
	grantSnapshot
	owner    tokenOwner
	deadline time.Time // monotonic limit of the access token
	retry    *time.Timer
}

func (s *unstoredSession) size() int {
	return len(s.AccessToken) + len(s.RefreshToken) + len(s.IDToken)
}

// unstoredSessions evicts nothing. While it is full, the broker exchanges no
// refresh token that the provider may replace.
type unstoredSessions struct {
	mu      sync.Mutex
	entries map[string]*unstoredSession // by session key
	bytes   int
	warn    rate.Sometimes
}

func (u *unstoredSessions) full() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.entries) >= maxLocalAccessTokens || u.bytes >= maxLocalAccessBytes
}

func (u *unstoredSessions) get(key, version string) (unstoredSession, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if s := u.entries[key]; s != nil && s.version == version {
		return *s, true
	}
	return unstoredSession{}, false
}

func (u *unstoredSessions) all() []unstoredSession {
	u.mu.Lock()
	defer u.mu.Unlock()
	all := make([]unstoredSession, 0, len(u.entries))
	for _, s := range u.entries {
		all = append(all, *s)
	}
	return all
}

func (u *unstoredSessions) add(s unstoredSession, retry func()) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if known := u.entries[s.key]; known != nil {
		u.remove(known)
	}
	s.retry = time.AfterFunc(0, retry)
	u.entries[s.key] = &s
	u.bytes += s.size()
	telemetry.Metrics().AddOAuthSessionsNotStored(context.Background(), 1)
}

// again restarts the timer unless the session was dropped. Sessions that were
// refreshed together must not come back together: storeAgain takes only a few at
// a time, and the others would wait for another round.
func (u *unstoredSessions) again(key, version string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if s := u.entries[key]; s != nil && s.version == version {
		s.retry.Reset(storeRetryWait + mathrand.N(time.Second))
	}
}

func (u *unstoredSessions) drop(key, version string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if s := u.entries[key]; s != nil && s.version == version {
		u.remove(s)
	}
}

func (u *unstoredSessions) remove(s *unstoredSession) {
	s.retry.Stop()
	delete(u.entries, s.key)
	u.bytes -= s.size()
	telemetry.Metrics().AddOAuthSessionsNotStored(context.Background(), -1)
}

// store writes the refreshed session s and returns it with its new version. After
// ErrNotStored only this replica has it. Any other error means that the session
// has changed or ended meanwhile.
func (b *OAuthBroker) store(ctx context.Context, s unstoredSession) (grantSnapshot, error) {
	sealed, err := MarshalSealedSession(s.OAuthSession)
	if err != nil {
		return grantSnapshot{}, err
	}
	version, err := b.sessions.ReplaceSession(ctx, s.owner.tenant, s.key, s.version, sealed)
	err = storeError(err)
	if err != nil && !errors.Is(err, ErrSessionChanged) && !errors.Is(err, ErrDelegatedOAuthRequired) {
		return grantSnapshot{}, ErrNotStored
	}
	b.unstored.drop(s.key, s.version)
	s.version = version
	return s.grantSnapshot, err
}

func (b *OAuthBroker) keep(s unstoredSession) {
	s.claim = cmp.Or(s.claim, rand.Text())
	b.unstored.add(s, func() { b.storeAgain(s.key, s.version) })
}

// storeAgain runs at once and then every storeRetryWait while the replica keeps
// the session. The claim stops the other replicas from sending the used refresh
// token meanwhile, and from waiting for the new one.
func (b *OAuthBroker) storeAgain(key, version string) {
	if !b.begin() {
		return
	}
	defer b.running.Done()
	s, ok := b.unstored.get(key, version)
	if !ok {
		return
	}
	defer b.unstored.again(key, version)
	b.unstored.warn.Do(func() {
		log.Warn().Str("event", "oauth_sessions_not_stored").Int("sessions", len(b.unstored.all())).
			Msg("refreshed delegated OAuth sessions are not stored yet; they are lost when this replica stops")
	})
	ctx, cancel := context.WithTimeout(context.Background(), commitTimeout)
	defer cancel()
	err := b.sessions.RenewClaim(ctx, s.owner.tenant, key, version, s.claim)
	if errors.Is(err, ErrSessionChanged) {
		b.unstored.drop(key, version)
	}
	if err != nil {
		return // The store could not record the session either.
	}
	select {
	case b.storing <- struct{}{}:
	default:
		return
	}
	if _, err := b.store(ctx, s); errors.Is(err, ErrNotStored) {
		// A failed attempt keeps its slot for one round. An outage would
		// otherwise cost the quota one attempt per session and round.
		time.AfterFunc(storeRetryWait, func() { <-b.storing })
		return
	}
	<-b.storing
}

// storeAll tries once more to store every session that the replica keeps.
func (b *OAuthBroker) storeAll(ctx context.Context) {
	var attempts errgroup.Group
	attempts.SetLimit(maxStoreRetries)
	for _, s := range b.unstored.all() {
		attempts.Go(func() error {
			_, _ = b.store(ctx, s)
			return nil
		})
	}
	_ = attempts.Wait()
}
