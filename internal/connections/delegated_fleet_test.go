package connections

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/secrets"
	"github.com/vamsiramakrishnan/aiplex/internal/testutil/bubble"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// fleet runs replicas of one user's session on virtual time with random delays.
// Every sign-in gets a grant of its own, so a token tells which session it is of.
// A seed does not fix the order of the goroutines, so what fleet checks has to
// hold in every run.
type fleet struct {
	fleetCase
	errorf  func(format string, args ...any)
	mu      sync.Mutex
	dbAway  time.Time // until when no request reaches the database
	healed  bool      // no request fails any more
	rng     *rand.Rand
	vault   *versionedFakeSecretStore
	records resources.Store
	grants  map[string]*fleetGrant
	stable  int // odd while the user is signed in and nothing changes that
}

type fleetCase struct {
	name        string
	life        time.Duration // of an access token
	rotating    bool          // the provider accepts each refresh token once
	overlapping bool          // sign-ins and sign-outs of the user overlap

	// Chances of what goes wrong.
	vaultFails, dbFails float64 // per request
	writesFail          float64 // per new secret version
	slow                float64 // per request to the database or Secret Manager
	throttled           float64 // per refresh that the provider gets
	outages             float64 // of the database, before a change by the user
	restarts, crashes   float64 // of a replica, instead of a change by the user
}

type fleetGrant struct {
	uses    int                         // number of the only refresh token that is good
	by      *fleetReplica               // that got it
	wait    map[*fleetReplica]time.Time // until when the provider wants no request
	revoked bool                        // at the provider
	ended   time.Time                   // when an operation returned that ended the session
}

// orphaned says that nobody has the refresh token that is good.
func (g *fleetGrant) orphaned() bool { return g.by != nil && g.by.stopped && g.by.f.crashes > 0 }

type fleetReplica struct {
	*identityplex.OAuthBroker
	f       *fleet
	stopped bool
}

func (f *fleet) roll(p float64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.rng.Float64() < p
}

// unsettled says that the user may have to sign in again from now on.
func (f *fleet) unsettled() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stable += f.stable % 2
}

func (f *fleet) heal() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.healed = true
}

func (f *fleet) wait(most time.Duration) {
	f.mu.Lock()
	d := time.Duration(f.rng.Int64N(int64(most)))
	f.mu.Unlock()
	bubble.Pass(d)
}

// step runs one request. A failed one may have been applied all the same, also
// after the caller has given up. A replica that has stopped changes nothing any
// more.
func step[T any](ctx context.Context, r *fleetReplica, delay time.Duration, fails float64, apply func() (T, error)) (T, error) {
	type answer struct {
		out T
		err error
	}
	answers := make(chan answer, 1)
	go func() {
		r.f.wait(delay)
		r.f.mu.Lock()
		stopped := r.stopped
		if r.f.healed {
			fails = 0
		}
		r.f.mu.Unlock()
		lost := r.f.roll(fails)
		if stopped || (lost && r.f.roll(0.5)) {
			answers <- answer{err: status.Error(codes.Unavailable, "not applied")}
			return
		}
		out, err := apply()
		r.f.wait(delay)
		if lost {
			answers <- answer{err: status.Error(codes.Unavailable, "applied, but the answer is lost")}
			return
		}
		answers <- answer{out, err}
	}()
	select {
	case a := <-answers:
		return a.out, a.err
	case <-ctx.Done():
		return *new(T), status.FromContextError(ctx.Err()).Err()
	}
}

// storageStep is a step that can be slow.
func storageStep[T any](ctx context.Context, r *fleetReplica, delay time.Duration, fails float64, apply func() (T, error)) (T, error) {
	r.f.mu.Lock()
	healed := r.f.healed
	r.f.mu.Unlock()
	if !healed && r.f.roll(r.f.slow) {
		delay = 5 * time.Second
	}
	return step(ctx, r, delay, fails, apply)
}

type fleetVault struct {
	*versionedFakeSecretStore
	r *fleetReplica
}

const vaultDelay = 120 * time.Millisecond

// AppendVersion can write twice, like secrets.Manager after a lost answer.
func (v fleetVault) AppendVersion(ctx context.Context, id string, data []byte) (out secrets.StoredVersion, err error) {
	for range 3 {
		out, err = storageStep(ctx, v.r, vaultDelay, max(v.r.f.vaultFails, v.r.f.writesFail), func() (secrets.StoredVersion, error) {
			return v.versionedFakeSecretStore.AppendVersion(ctx, id, data)
		})
		if err == nil || ctx.Err() != nil || v.r.f.roll(0.5) {
			break
		}
	}
	return out, err
}

// grantOf returns the grant in a stored session, or "".
func grantOf(data []byte) string {
	env, _ := decodeDelegatedSessionEnvelope(data, "acme", fleetKey)
	sess, err := identityplex.UnmarshalSealedSession(env.Sealed)
	if err != nil {
		return ""
	}
	return strings.Split(sess.RefreshToken, "|")[1]
}

// recorded returns the grant of the session, also when it only waits for its
// revocation, or "".
func (f *fleet) recorded(ctx context.Context) string {
	r, _ := newSessionStore(f.vault, f.records).readRecord(ctx, "acme", fleetKey)
	data, _ := f.vault.GetVersion(ctx, r.holder())
	return grantOf(data)
}

func (v fleetVault) DescribeVersion(ctx context.Context, id, name string) (secrets.StoredVersion, error) {
	return storageStep(ctx, v.r, vaultDelay, v.r.f.vaultFails, func() (secrets.StoredVersion, error) {
		return v.versionedFakeSecretStore.DescribeVersion(ctx, id, name)
	})
}

func (v fleetVault) GetLatestVersion(ctx context.Context, id string) ([]byte, string, error) {
	latest, err := storageStep(ctx, v.r, vaultDelay, v.r.f.vaultFails, func() (latest secretRecordVersion, err error) {
		latest.data, latest.name, err = v.versionedFakeSecretStore.GetLatestVersion(ctx, id)
		return latest, err
	})
	return latest.data, latest.name, err
}

func (v fleetVault) GetVersion(ctx context.Context, name string) ([]byte, error) {
	return storageStep(ctx, v.r, vaultDelay, v.r.f.vaultFails, func() ([]byte, error) {
		return v.versionedFakeSecretStore.GetVersion(ctx, name)
	})
}

func (v fleetVault) DestroyVersion(ctx context.Context, name string) error {
	_, err := storageStep(ctx, v.r, vaultDelay, v.r.f.vaultFails, func() (struct{}, error) {
		return struct{}{}, v.versionedFakeSecretStore.DestroyVersion(ctx, name)
	})
	return err
}

type fleetRecords struct {
	resources.Store
	r *fleetReplica
}

func (s fleetRecords) Get(ctx context.Context, tenant, kind, id string) (resources.Record, error) {
	return s.ask(ctx, func(db resources.Store) (resources.Record, error) {
		return db.Get(context.WithoutCancel(ctx), tenant, kind, id)
	})
}

func (s fleetRecords) Put(ctx context.Context, rec resources.Record, expected uint64) (resources.Record, error) {
	return s.ask(ctx, func(db resources.Store) (resources.Record, error) {
		return db.Put(context.WithoutCancel(ctx), rec, expected)
	})
}

func (s fleetRecords) ask(ctx context.Context, request func(resources.Store) (resources.Record, error)) (resources.Record, error) {
	return storageStep(ctx, s.r, 3*time.Millisecond, s.r.f.dbFails, func() (resources.Record, error) {
		s.r.f.mu.Lock()
		away := bubble.Now().Before(s.r.f.dbAway)
		s.r.f.mu.Unlock()
		if away {
			return request(failingRecords{})
		}
		return request(s.Store)
	})
}

// RoundTrip is the provider. A token is "access|grant|n" or "refresh|grant|n".
func (r *fleetReplica) RoundTrip(req *http.Request) (*http.Response, error) {
	raw, _ := io.ReadAll(req.Body)
	form, _ := url.ParseQuery(string(raw))
	answer, fails := r.issue, 0.0
	if req.URL.Path == "/revoke" {
		answer, fails = r.revoke, 0.2
	}
	delay := 700 * time.Millisecond
	if r.f.overlapping {
		delay = 20 * time.Millisecond // or the sign-ins would drift apart here
	}
	return step(req.Context(), r, delay, fails, func() (*http.Response, error) {
		r.f.mu.Lock()
		defer r.f.mu.Unlock()
		out := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: http.NoBody}
		if wait := r.throttle(form); wait > 0 {
			out.StatusCode = http.StatusTooManyRequests
			out.Header.Set("Retry-After", strconv.Itoa(int(wait.Seconds())))
			return out, nil
		}
		body := answer(form)
		if strings.Contains(body, "error") {
			out.StatusCode = http.StatusBadRequest
		}
		out.Body = io.NopCloser(strings.NewReader(body))
		return out, nil
	})
}

// throttle returns for how long the provider wants no refresh of the grant from
// this replica, or 0 if it answers this one.
func (r *fleetReplica) throttle(form url.Values) time.Duration {
	name, _, _ := strings.Cut(strings.TrimPrefix(form.Get("refresh_token"), "refresh|"), "|")
	g := r.f.grants[name]
	if g == nil {
		return 0 // not a refresh
	}
	if early := g.wait[r].Sub(bubble.Now()); early > 0 {
		r.f.errorf("a replica asked for %s again %s before the provider wanted it", name, early)
	}
	if r.f.healed || r.f.rng.Float64() >= r.f.throttled {
		return 0
	}
	wait := time.Duration(1+r.f.rng.IntN(60)) * time.Second
	g.wait[r] = bubble.Now().Add(wait)
	return wait
}

// issue ends the whole grant when it sees a used refresh token again (RFC 9700,
// section 4.14.2).
func (r *fleetReplica) issue(form url.Values) string {
	name := form.Get("code")
	if token := form.Get("refresh_token"); token != "" {
		var n string
		name, n, _ = strings.Cut(strings.TrimPrefix(token, "refresh|"), "|")
		g := r.f.grants[name]
		if !g.revoked && n != strconv.Itoa(g.uses) {
			if !g.orphaned() {
				r.f.errorf("refresh token %s of %s was used twice", n, name)
			}
			g.revoked = true
			r.f.stable += r.f.stable % 2 // The user has to sign in again.
		}
		if g.revoked {
			return `{"error":"invalid_grant"}`
		}
		if r.f.rotating {
			g.uses++
			g.by = r
		}
	}
	return fmt.Sprintf(`{"token_type":"Bearer","access_token":"access|%[1]s|%[2]d","refresh_token":"refresh|%[1]s|%[2]d","expires_in":%[3]d}`, name, r.f.grants[name].uses, int(r.f.life.Seconds()))
}

// revoke does nothing for a used refresh token, which is not valid any more.
func (r *fleetReplica) revoke(form url.Values) string {
	name, n, _ := strings.Cut(strings.TrimPrefix(form.Get("token"), "refresh|"), "|")
	if g := r.f.grants[name]; !g.revoked && n == strconv.Itoa(g.uses) {
		g.revoked = true
		return ""
	}
	return `{"error":"invalid_token"}`
}

var fleetProfile = identityplex.OAuthProfile{
	ID: "google-ws", Issuer: "https://idp.example.com", AuthorizationEndpoint: "https://idp.example.com/authorize", TokenEndpoint: "https://idp.example.com/token",
	RevocationEndpoint: "https://idp.example.com/revoke", ClientID: "client", RedirectURIs: []string{"https://app.example.com/cb"}, PKCERequired: true,
}

var fleetKey = identityplex.SessionStoreKey("acme", "alice", fleetProfile.ID)

func (f *fleet) start(t *testing.T) *fleetReplica {
	r := &fleetReplica{f: f}
	var err error
	r.OAuthBroker, err = identityplex.NewOAuthBroker(identityplex.OAuthBrokerConfig{
		HTTP: &http.Client{Transport: r}, SessionCacheTTL: 5 * time.Minute,
		Sessions:       newSessionStore(fleetVault{f.vault, r}, fleetRecords{f.records, r}),
		CurrentProfile: func(context.Context, string, string) (identityplex.OAuthProfile, error) { return fleetProfile, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *fleetReplica) signIn(ctx context.Context, grant string) error {
	r.f.mu.Lock()
	r.f.grants[grant] = &fleetGrant{wait: map[*fleetReplica]time.Time{}}
	r.f.mu.Unlock()
	start, err := r.StartAuthorization(ctx, "acme", "alice", fleetProfile, fleetProfile.RedirectURIs[0])
	if err == nil {
		_, err = r.CompleteAuthorization(ctx, "acme", "alice", fleetProfile, grant, start.State)
	}
	return err
}

// over notes that every session but the one of grant has ended.
func (f *fleet) over(grant string) {
	for name, g := range f.grants {
		if name != grant && g.ended.IsZero() {
			g.ended = bubble.Now()
		}
	}
}

// signOut repeats the request while the answer says that something is left to
// do. When nothing overlaps with it, the user is signed out as of the first
// answer, and the provider has revoked the grant as of the last one.
func (f *fleet) signOut(ctx context.Context, alone bool, pick func() *fleetReplica) (err error) {
	grant := ""
	if alone {
		grant = f.recorded(ctx)
	}
	for range 50 {
		err = pick().Revoke(ctx, "acme", "alice", fleetProfile)
		again := errors.Is(err, identityplex.ErrGrantNotRevoked) || errors.Is(err, identityplex.ErrGrantNotRemoved)
		f.mu.Lock()
		if alone && (err == nil || again) {
			f.over("")
		}
		if g := f.grants[grant]; err == nil && g != nil && !g.revoked && !g.orphaned() {
			f.errorf("the provider still accepts %s after the sign-out", grant)
		}
		f.mu.Unlock()
		if !again {
			return err
		}
		f.wait(5 * time.Second)
	}
	f.errorf("a sign-out does not come to an end: %v", err)
	return err
}

// call returns the grant of the token, or "" when the user has to sign in.
func (r *fleetReplica) call(ctx context.Context) (string, error) {
	token, err := r.AccessToken(ctx, "acme", "alice", fleetProfile)
	if errors.Is(err, identityplex.ErrDelegatedOAuthRequired) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return strings.Split(token, "|")[1], nil
}

// fleetSchedules returns how many schedules each case runs. `make simulate`
// asks for more than the few that fit into every test run.
func fleetSchedules(t *testing.T) uint64 {
	raw := os.Getenv("AIPLEX_SIMULATE_SCHEDULES")
	if raw == "" {
		return 4
	}
	n, err := strconv.ParseUint(raw, 10, 32)
	if err != nil || n == 0 {
		t.Fatalf("AIPLEX_SIMULATE_SCHEDULES must be a number above 0, not %q", raw)
	}
	return n
}

func TestDelegatedSessionFleet(t *testing.T) {
	schedules := fleetSchedules(t)
	for _, tc := range []fleetCase{
		{name: "stable refresh token", life: time.Hour},
		{name: "rotating refresh token", life: 63 * time.Second, rotating: true},
		{name: "storage failures", life: 5 * time.Minute, rotating: true, vaultFails: 0.1},
		{name: "failing writes", life: 63 * time.Second, rotating: true, writesFail: 0.8},
		{name: "database failures", life: 5 * time.Minute, rotating: true, dbFails: 0.05},
		{name: "database outages", life: 63 * time.Second, rotating: true, outages: 0.4},
		{name: "throttling provider", life: 63 * time.Second, rotating: true, throttled: 0.7},
		{name: "restarts", life: 63 * time.Second, rotating: true, restarts: 0.8},
		{name: "crashes", life: 5 * time.Minute, rotating: true, crashes: 0.3},
		{name: "overlapping changes", life: time.Hour, overlapping: true},
		{name: "overlapping changes and refreshes", life: 63 * time.Second, rotating: true, overlapping: true},
		{name: "overlapping changes, refreshes and crashes", life: 63 * time.Second, rotating: true, crashes: 0.3, overlapping: true},
		{name: "slow requests", life: 63 * time.Second, rotating: true, slow: 0.02},
		{name: "slow requests and overlapping changes", life: 63 * time.Second, rotating: true, slow: 0.02, overlapping: true},
		{name: "everything at once", life: 63 * time.Second, rotating: true, vaultFails: 0.05, dbFails: 0.02, writesFail: 0.2, slow: 0.01, throttled: 0.1, crashes: 0.1},
		{name: "everything at once and overlapping changes", life: 63 * time.Second, rotating: true, vaultFails: 0.05, dbFails: 0.02, writesFail: 0.2, slow: 0.01, throttled: 0.1, crashes: 0.1, overlapping: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for seed := range schedules {
				synctest.Test(t, func(t *testing.T) {
					f := &fleet{
						fleetCase: tc, rng: rand.New(rand.NewPCG(seed, 1)), vault: newVersionedFakeSecretStore(), records: resources.NewMemoryStore(),
						errorf: func(format string, args ...any) { t.Errorf(fmt.Sprintf("seed %d: ", seed)+format, args...) },
						grants: map[string]*fleetGrant{},
					}
					f.run(t)
				})
				if t.Failed() {
					return
				}
			}
		})
	}
}

// overlap changes the session on every replica at once and returns the grant
// that won. The user must be signed in then, unless a sign-out took part: it
// can end a sign-in that it overlaps with, also a moment later.
func (f *fleet) overlap(ctx context.Context, n int, replicas []*fleetReplica) (grant string, signedOut bool, err error) {
	var changes sync.WaitGroup
	var signOut atomic.Bool
	errs := make([]error, len(replicas))
	for i, r := range replicas {
		changes.Go(func() {
			f.wait(50 * time.Millisecond)
			if f.roll(0.1) {
				signOut.Store(true)
				errs[i] = f.signOut(ctx, false, func() *fleetReplica { return r })
				return
			}
			errs[i] = r.signIn(ctx, fmt.Sprintf("grant-%d.%d", n, i))
		})
	}
	changes.Wait()
	if err := errors.Join(errs...); err != nil {
		return "", false, err
	}
	grant, err = replicas[0].call(ctx)
	if err == nil && !signOut.Load() && !strings.HasPrefix(grant, fmt.Sprintf("grant-%d.", n)) {
		f.errorf("after sign-ins that overlapped the user has %q", grant)
	}
	return grant, signOut.Load(), err
}

func (f *fleet) run(t *testing.T) {
	ctx := t.Context()
	replicas := []*fleetReplica{f.start(t), f.start(t), f.start(t)}
	all := slices.Clone(replicas)
	pick := func() *fleetReplica {
		f.mu.Lock()
		defer f.mu.Unlock()
		return replicas[f.rng.IntN(len(replicas))]
	}
	current := ""
	stop := make(chan struct{})
	var callers sync.WaitGroup
	for range 4 {
		callers.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					f.wait(time.Second)
				}
				r := pick()
				f.mu.Lock()
				start, stable := bubble.Now(), f.stable
				f.mu.Unlock()
				grant, err := r.call(ctx)
				f.mu.Lock()
				if g := f.grants[grant]; g != nil && !g.ended.IsZero() && g.ended.Before(start) {
					f.errorf("a call used %s, which ended %s before it began", grant, start.Sub(g.ended))
				}
				if err == nil && grant == "" && stable%2 == 1 && stable == f.stable {
					f.errorf("a call was refused although the user is signed in")
				}
				f.mu.Unlock()
			}
		})
	}
	known := true // false after an operation that failed and may have been applied
	for n := range 12 {
		f.wait(20 * time.Second)
		r := pick()
		if n > 0 && f.roll(f.restarts+f.crashes) {
			next := f.start(t)
			all = append(all, next)
			f.mu.Lock()
			replicas[slices.Index(replicas, r)] = next
			f.mu.Unlock()
			if f.restarts > 0 {
				r.Close()
			}
			f.mu.Lock()
			r.stopped = true
			f.mu.Unlock()
			continue
		}
		if f.roll(f.outages) {
			f.mu.Lock()
			f.dbAway = bubble.Now().Add(time.Duration(f.rng.Int64N(int64(5 * time.Minute))))
			f.mu.Unlock()
		}
		grant, signedOut, err := "", false, error(nil)
		if f.overlapping {
			f.unsettled()
			grant, signedOut, err = f.overlap(ctx, n, replicas)
		} else if f.roll(0.6) { // A user who signs in again stays signed in.
			grant = fmt.Sprint("grant-", n)
			err = r.signIn(ctx, grant)
		} else {
			f.unsettled()
			err = f.signOut(ctx, true, pick)
		}
		f.mu.Lock()
		if err != nil && f.vaultFails+f.dbFails+f.writesFail+f.slow+f.outages+f.crashes+f.restarts == 0 {
			f.errorf("a sign-in or sign-out failed, but no request did: %v", err)
		}
		if known = err == nil; known {
			f.over(grant)
			if current = grant; grant != "" && !signedOut {
				f.stable |= 1
			}
		}
		f.mu.Unlock()
	}
	bubble.Pass(3 * time.Minute)
	close(stop)
	callers.Wait()
	f.heal()
	bubble.Pass(6 * time.Minute) // longer than a token stays in memory unchecked
	seen := map[string]bool{}
	for _, r := range replicas {
		grant, err := r.call(ctx)
		if err != nil {
			f.errorf("%v", err)
		}
		seen[grant] = true
	}
	if len(seen) != 1 || (known && !seen[current] && (f.stable%2 == 1 || !seen[""])) {
		f.errorf("the replicas use %v, the last operation left %q", seen, current)
	}
	if err := f.signOut(ctx, true, pick); err != nil {
		f.errorf("the last sign-out: %v", err)
	}
	// More versions in a row than the store looks back can stay unrecorded when
	// requests fail at random.
	if n := liveSessions(f.vault); n > 0 && f.vaultFails+f.writesFail+f.dbFails == 0 {
		f.errorf("%d grants are left in the store", n)
	}
	for _, r := range all {
		r.Close()
	}
}
