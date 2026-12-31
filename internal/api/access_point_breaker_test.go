package api

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/testutil/wait"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// breakerFixture is a route fixture with a breaker clock that the test moves.
type breakerFixture struct {
	*routeFixture
	mu  sync.Mutex
	now time.Time
}

func newBreakerFixture(t *testing.T, failures int) *breakerFixture {
	t.Helper()
	return newBreakerFixtureWithPrimary(t, failures, nil)
}

func newBreakerFixtureWithPrimary(t *testing.T, failures int, wrap func(http.Handler) http.Handler) *breakerFixture {
	t.Helper()
	f := &breakerFixture{routeFixture: newRouteFixtureWithPrimary(t, wrap), now: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	f.h.Breakers = routing.NewBreakers(f.clock)
	f.h.AccessPoint.UpstreamBreaker = UpstreamBreakerOptions{Failures: failures, Cooldown: 30 * time.Second, MaxCooldown: 5 * time.Minute}
	return f
}

func (f *breakerFixture) clock() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *breakerFixture) advance(d time.Duration) {
	f.mu.Lock()
	f.now = f.now.Add(d)
	f.mu.Unlock()
}

const helloStream = `{"model":"m","stream":true,"messages":[{"role":"user","content":"hello routing"}]}`

// expectRefused checks the answer of an open breaker: 503 NO_BACKEND_AVAILABLE
// with the time it stays open, and nothing sent.
func (f *breakerFixture) expectRefused(t *testing.T, retryAfter string, sent int) {
	t.Helper()
	w := f.chat(hello)
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("X-Aiplex-Error-Code") != "NO_BACKEND_AVAILABLE" || w.Header().Get("Retry-After") != retryAfter {
		t.Fatalf("open breaker: %d code=%q Retry-After=%q %s", w.Code, w.Header().Get("X-Aiplex-Error-Code"), w.Header().Get("Retry-After"), w.Body)
	}
	if !strings.Contains(w.Body.String(), "not sent") {
		t.Fatalf("the refusal says that the request was not sent: %s", w.Body)
	}
	if got := len(f.a.Requests()); got != sent {
		t.Fatalf("the provider got %d requests, want %d", got, sent)
	}
}

func TestOneBackendBreakerOpensRefusesAndCloses(t *testing.T) {
	f := newBreakerFixture(t, 5)
	// The provider fails six times with 503, then answers.
	f.model(AccessPointModel{Name: "m", SurfaceRef: "a", NativeModel: "m-fault-s503-n6"})
	for i := range 5 {
		if w := f.chat(hello); w.Code != http.StatusServiceUnavailable || w.Header().Get("X-Aiplex-Error-Code") != "" {
			t.Fatalf("call %d: the provider's 503 is relayed: %d %q", i+1, w.Code, w.Header().Get("X-Aiplex-Error-Code"))
		}
	}
	f.expectRefused(t, "30", 5)
	f.advance(12 * time.Second)
	f.expectRefused(t, "18", 5)

	recs := f.records()
	refused := recs[len(recs)-1]
	if refused.HTTPStatus != http.StatusServiceUnavailable || refused.ErrorClass != "breaker_open" || !refused.NotSent ||
		refused.QuotaAttemptID != "" || refused.ResourceID != "a" || refused.AccessPointID != "r" || refused.Cost.Basis != usageledger.BasisUnknown {
		t.Fatalf("refusal record %+v", refused)
	}

	// The probe fails: the breaker opens again for twice as long.
	f.advance(18 * time.Second)
	if w := f.chat(hello); w.Code != http.StatusServiceUnavailable || w.Header().Get("X-Aiplex-Error-Code") != "" || len(f.a.Requests()) != 6 {
		t.Fatalf("probe reaches the provider: %d a=%d", w.Code, len(f.a.Requests()))
	}
	f.expectRefused(t, "60", 6)

	// The next probe succeeds and closes it.
	f.advance(time.Minute)
	for i := range 3 {
		if w := f.chat(hello); w.Code != http.StatusOK {
			t.Fatalf("call %d after the provider recovered: %d %s", i+1, w.Code, w.Body)
		}
	}
	if got := len(f.a.Requests()); got != 9 {
		t.Fatalf("the provider got %d requests, want 9", got)
	}
	if s := f.h.routeBreakers().State(routing.BreakerKey("tenant", "r", "m", routing.Backend{SurfaceRef: "a", NativeModel: "m-fault-s503-n6"})); s.State != routing.StateClosed || s.ConsecutiveFailures != 0 {
		t.Fatalf("closed after the good probe: %+v", s)
	}
}

func TestOneBackendBreakerCountsBrokenConnectionsAndStreams(t *testing.T) {
	for _, tc := range []struct{ native, body string }{
		{"m-fault-dropbefore", hello},      // connection lost before the response head
		{"m-fault-dropafter", helloStream}, // stream ended early after a 200
		{"m-fault-s500", hello},
	} {
		t.Run(tc.native, func(t *testing.T) {
			f := newBreakerFixture(t, 2)
			f.model(AccessPointModel{Name: "m", SurfaceRef: "a", NativeModel: tc.native})
			for range 2 {
				f.chat(tc.body)
			}
			f.expectRefused(t, "30", 2)
		})
	}
}

func TestOneBackendBreakerIgnoresWhatIsNoProviderFailure(t *testing.T) {
	f := newBreakerFixture(t, 2)
	// 429 is the provider's answer about the caller's traffic, with its own
	// Retry-After; the caller gets it.
	f.model(AccessPointModel{Name: "m", SurfaceRef: "a", NativeModel: "m-fault-s429-ra9"})
	for i := range 4 {
		if w := f.chat(hello); w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "9" {
			t.Fatalf("call %d: %d Retry-After=%q", i+1, w.Code, w.Header().Get("Retry-After"))
		}
	}
	// A caller without the grant is refused by AIPlex before anything is sent.
	f.model(AccessPointModel{Name: "m", SurfaceRef: "a", NativeModel: "m-fault-s503"})
	f.as(apUser("bob"))
	for range 4 {
		if w := f.chat(hello); w.Code != http.StatusForbidden {
			t.Fatalf("ungranted: %d", w.Code)
		}
	}
	if got := len(f.a.Requests()); got != 4 {
		t.Fatalf("the provider got %d requests, want 4", got)
	}
	f.as(apUser("alice"), "llm:surface:a:*", "llm:model:*")
	f.chat(hello)
	if w := f.chat(hello); w.Code != http.StatusServiceUnavailable || w.Header().Get("X-Aiplex-Error-Code") != "" {
		t.Fatalf("two provider failures in a row are needed: %d %q", w.Code, w.Header().Get("X-Aiplex-Error-Code"))
	}
	f.expectRefused(t, "30", 6)
}

func TestOneBackendBreakerOff(t *testing.T) {
	f := newBreakerFixture(t, 0)
	f.model(AccessPointModel{Name: "m", SurfaceRef: "a", NativeModel: "m-fault-s503"})
	for range 8 {
		if w := f.chat(hello); w.Code != http.StatusServiceUnavailable || w.Header().Get("X-Aiplex-Error-Code") != "" {
			t.Fatalf("without a breaker every call is sent: %d %q", w.Code, w.Header().Get("X-Aiplex-Error-Code"))
		}
	}
	if got := len(f.a.Requests()); got != 8 {
		t.Fatalf("the provider got %d requests, want 8", got)
	}
}

// A routed model moves past an open backend to the next one; when all are open
// the refusal says how long the first of them stays open.
func TestRoutedBreakerSkipsOpenBackendAndSaysWhenToRetry(t *testing.T) {
	f := newBreakerFixture(t, 5)
	open := &routing.Routing{Breaker: &routing.Breaker{FailureThreshold: 1, OpenMS: 20_000}}
	f.model(AccessPointModel{Name: "m", Backends: backends("a/m-fault-s503", "b/m-b"), Routing: open})
	if w := f.chat(hello); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "[b]") {
		t.Fatalf("falls over to b: %d %s", w.Code, w.Body)
	}
	if w := f.chat(hello); w.Code != http.StatusOK || len(f.a.Requests()) != 1 {
		t.Fatalf("a is skipped while open: %d a=%d", w.Code, len(f.a.Requests()))
	}
	if got := outcomes(f.records()[1]); got != "a:breaker_open,b:ok" {
		t.Fatalf("attempts %s", got)
	}

	f.model(AccessPointModel{Name: "m", Backends: backends("a/m-fault-s503", "b/m-fault-s503"), Routing: open})
	f.chat(hello) // b fails and opens as well
	f.advance(5 * time.Second)
	w := f.chat(hello)
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("X-Aiplex-Error-Code") != "NO_BACKEND_AVAILABLE" || w.Header().Get("Retry-After") != "15" {
		t.Fatalf("all open: %d %q Retry-After=%q", w.Code, w.Header().Get("X-Aiplex-Error-Code"), w.Header().Get("Retry-After"))
	}
	// After a's interval it is probed; it fails again.
	f.advance(15 * time.Second)
	if w := f.chat(hello); w.Code != http.StatusServiceUnavailable || len(f.a.Requests()) != 2 {
		t.Fatalf("a is probed: %d a=%d", w.Code, len(f.a.Requests()))
	}
}

// A call refused by the breaker takes no quota attempt, no reservation and no
// concurrency place.
func TestOneBackendBreakerRefusesBeforeQuota(t *testing.T) {
	f := newBreakerFixture(t, 2)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	f.h.clock, f.h.authorizationClock = clock, clock
	alice := apUser("alice", "devs")
	alice.VerifiedEvidence = &models.IdentityEvidence{
		Issuer: apIssuer, PoolID: "people", Subject: "alice",
		IssuedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour),
		LifetimeValid: true, GroupsPresent: true, GroupsValid: true, Groups: []string{"devs"},
	}
	f.as(alice, "llm:surface:a:*", "llm:model:*")
	f.h.ResolveAccess = func(context.Context, *models.WIFIdentity) (*models.ResolvedAccess, error) {
		return &models.ResolvedAccess{Identity: *alice, Scopes: f.scopes, Roles: []models.IAMRole{models.RoleAdmin}}, nil
	}
	store := quotaplex.NewMemoryStore()
	period := quotaplex.Period{Kind: "fixed", Start: now.Add(-time.Hour), End: now.Add(time.Hour)}
	qHost, err := NewQuotaHost(context.Background(), QuotaHostConfig{
		Tenants: []QuotaTenantConfig{{Activate: true, Policy: quotaplex.Policy{
			Version: quotaplex.Version, TenantID: "tenant", ID: "p-breaker", Revision: 1, EffectiveAt: now.Add(-time.Hour),
			Meters:      map[string]quotaplex.Meter{"requests": {ID: "requests", Unit: "requests"}},
			Accounts:    []quotaplex.Account{{ID: "corp", TenantWide: true}},
			Budgets:     []quotaplex.BudgetRule{{ID: "limit-a", Scope: quotaplex.Scope{Kind: "tenant"}, Match: quotaplex.Match{Plane: "llmplex", ResourceID: "a"}, MeterID: "requests", Period: period, Limit: 100}},
			Concurrency: []quotaplex.ConcurrencyRule{{ID: "c1", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 1}},
		}}},
		Bindings: []QuotaBinding{{ID: "ba", TenantID: "tenant", Plane: "llmplex", ResourceID: "a", OperationID: "compat.chat-completions", Provider: modelapi.ProviderOpenAICompatible, Model: "m-fault-s503", ModelVersion: "m-fault-s503", Profile: quotaProfileRequests, FundingAccountID: "corp", Meters: map[string]string{"requests": "requests"}}},
	}, store, clock, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.h.Quota = qHost
	f.model(AccessPointModel{Name: "m", SurfaceRef: "a", NativeModel: "m-fault-s503"})
	attempts := func() int {
		t.Helper()
		var n int
		if err := store.View(context.Background(), "tenant", func(tx quotaplex.Tx) error {
			records, err := tx.List("attempt")
			n = len(records)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for i := range 2 {
		if w := f.chat(hello); w.Code != http.StatusServiceUnavailable || w.Header().Get("X-Aiplex-Error-Code") != "" {
			t.Fatalf("call %d under quota: %d %q %s", i+1, w.Code, w.Header().Get("X-Aiplex-Error-Code"), w.Body)
		}
	}
	before := attempts()
	if before != 2 {
		t.Fatalf("%d quota attempts for two calls", before)
	}
	for range 3 {
		f.expectRefused(t, "30", 2)
	}
	if got := attempts(); got != before {
		t.Fatalf("refused calls made %d quota attempts", got-before)
	}
	recs := f.records()
	if refused := recs[len(recs)-1]; refused.QuotaAttemptID != "" || len(refused.BudgetIDs) != 0 {
		t.Fatalf("the refusal drew on quota: %+v", refused)
	}
}

func TestUpstreamWatchOutcome(t *testing.T) {
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	broken := &execution.UpstreamError{Phase: execution.PhaseHeaders}
	for _, tc := range []struct {
		name    string
		watch   *upstreamWatch
		ctx     context.Context
		outcome string
	}{
		{"not sent", &upstreamWatch{}, context.Background(), ""},
		{"caller left", &upstreamWatch{dispatched: true, dispatch: modelapi.DispatchOutcome{Status: 503}}, gone, routing.OutcomeClientDisconnected},
		{"no connection", &upstreamWatch{dispatched: true, dispatch: modelapi.DispatchOutcome{Err: broken, NotSent: true}}, context.Background(), routing.OutcomeConnectError},
		{"connection lost", &upstreamWatch{dispatched: true, dispatch: modelapi.DispatchOutcome{Err: broken}}, context.Background(), routing.OutcomeTransportError},
		{"overloaded", &upstreamWatch{dispatched: true, dispatch: modelapi.DispatchOutcome{Status: 529}}, context.Background(), routing.OutcomeOverloaded},
		{"no valid handshake", &upstreamWatch{dispatched: true, broke: true, dispatch: modelapi.DispatchOutcome{Status: 101}}, context.Background(), routing.OutcomeUpstreamError},
		{"stream broke", &upstreamWatch{dispatched: true, broke: true, dispatch: modelapi.DispatchOutcome{Status: 200}}, context.Background(), routing.OutcomeStreamAborted},
		{"error status", &upstreamWatch{dispatched: true, broke: true, dispatch: modelapi.DispatchOutcome{Status: 400}}, context.Background(), routing.OutcomeUpstreamError},
	} {
		if got, _ := tc.watch.outcome(tc.ctx); got != tc.outcome {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.outcome)
		}
	}
}

// TestBreakerLogShowsBothChanges: a probe can close and fail within a minute. A log that
// only said "closed" would be wrong for the rest of the outage.
func TestBreakerLogShowsBothChanges(t *testing.T) {
	var out bytes.Buffer
	previous := log.Logger
	log.Logger = zerolog.New(&out)
	defer func() { log.Logger = previous }()
	l, b := newBreakerLog(), routing.NewBreakers(nil)
	key := routing.BreakerKey("tenant", "r", "m", routing.Backend{SurfaceRef: "a", NativeModel: "m"})
	for _, state := range []string{routing.StateHalfOpen, routing.StateClosed, routing.StateOpen, routing.StateHalfOpen, routing.StateClosed, routing.StateOpen} {
		l.changed(b, key, state)
	}
	if got := out.String(); strings.Count(got, "\n") != 2 || strings.Count(got, "breaker closed") != 1 || strings.Count(got, "breaker opened") != 1 {
		t.Fatalf("log:\n%s", got)
	}
}

func TestBreakerLogIsRateLimited(t *testing.T) {
	now := time.Unix(1000, 0)
	l := newBreakerLog()
	l.now = func() time.Time { return now }
	if ok, left := l.allow("k"); !ok || left != 0 {
		t.Fatal("first line")
	}
	for range 3 {
		if ok, _ := l.allow("k"); ok {
			t.Fatal("a second line within the interval")
		}
	}
	if ok, _ := l.allow("other"); !ok {
		t.Fatal("another breaker has its own interval")
	}
	now = now.Add(breakerLogInterval)
	if ok, left := l.allow("k"); !ok || left != 3 {
		t.Fatalf("the next line counts the ones left out: %v %d", ok, left)
	}
	for wait, want := range map[time.Duration]string{0: "1", time.Millisecond: "1", 1500 * time.Millisecond: "2", 30 * time.Second: "30"} {
		if got := retryAfterSeconds(wait); got != want {
			t.Errorf("retryAfterSeconds(%s) = %s, want %s", wait, got, want)
		}
	}
}

// TestOneBackendBreakerProbeStreams: the answer of a probe takes long. From its
// response head on, the other calls go through and the shared row is gone.
func TestOneBackendBreakerProbeStreams(t *testing.T) {
	const event = "data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"},\"finish_reason\":%s}]%s}\n\n"
	for _, tc := range []struct {
		name          string
		other, breaks bool   // another call succeeds meanwhile; the answer breaks off
		retryAfter    string // of the next call, "" when it goes through
	}{
		{"ends well", true, false, ""},
		{"breaks off", false, true, "60"},
		{"breaks off after another call has succeeded", true, true, "30"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stream atomic.Bool
			head, end := make(chan struct{}), make(chan bool)
			defer close(end) // whatever fails here, the provider must not wait for ever
			f := newBreakerFixtureWithPrimary(t, 1, func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if !stream.Swap(false) {
						next.ServeHTTP(w, r)
						return
					}
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = fmt.Fprintf(w, event, "null", "")
					w.(http.Flusher).Flush()
					close(head)
					if !<-end {
						panic(http.ErrAbortHandler)
					}
					_, _ = fmt.Fprintf(w, event+"data: [DONE]\n\n", `"stop"`, `,"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}`)
				})
			})
			store := &sharedBreakerFake{}
			f.h.AccessPoint.SharedBreakers = store
			// The provider fails once, then answers.
			backend := routing.Backend{SurfaceRef: "a", NativeModel: "m-fault-s503-n1"}
			f.model(AccessPointModel{Name: "m", SurfaceRef: backend.SurfaceRef, NativeModel: backend.NativeModel})
			f.open(t, 1)
			f.advance(30 * time.Second)

			stream.Store(true)
			probe := make(chan *httptest.ResponseRecorder, 1)
			go func() { probe <- f.chat(helloStream) }()
			select {
			case <-head:
			case w := <-probe:
				t.Fatalf("the probe did not reach the provider: %d %s", w.Code, w.Body)
			}
			breakers, key := f.h.routeBreakers(), routing.BreakerKey("tenant", "r", "m", backend)
			wait.Until(t, 5*time.Second, "closed breaker and no shared row", func() bool {
				return breakers.State(key).State == routing.StateClosed && store.rows() == 0
			})
			sent := 1 // what the mock provider got; the probe is answered before it
			if tc.other {
				sent++
				if w := f.chat(hello); w.Code != http.StatusOK {
					t.Fatalf("a call while the probe streams: %d %s", w.Code, w.Body)
				}
			}
			end <- !tc.breaks
			if w := <-probe; w.Code != http.StatusOK || strings.Contains(w.Body.String(), "[DONE]") == tc.breaks {
				t.Fatalf("probe: %d %s", w.Code, w.Body)
			}
			if got := len(breakers.State(key).Recent); got != sent+1 {
				t.Fatalf("%d outcomes for %d calls", got, sent+1)
			}
			if tc.retryAfter == "" {
				if w := f.chat(hello); w.Code != http.StatusOK {
					t.Fatalf("a call after the probe: %d %s", w.Code, w.Body)
				}
				return
			}
			f.expectRefused(t, tc.retryAfter, sent)
			if store.rows() != 1 {
				t.Fatal("the other replicas do not learn that the breaker is open again")
			}
		})
	}
}

// TestOneBackendBreakerSessionHead: a provider that refuses a WebSocket handshake with
// a 200 has not recovered.
func TestOneBackendBreakerSessionHead(t *testing.T) {
	for _, tc := range []struct {
		protocol, method string
		want             bool
	}{
		{WireOpenAIResponses, http.MethodGet, true},
		{WireOpenAIResponses, http.MethodPost, false},
		{WireOpenAIRealtime, http.MethodGet, true},
		{WireGeminiLive, http.MethodGet, true},
		{WireGenAI, http.MethodPost, false},
	} {
		if got := opensSession(tc.protocol, tc.method); got != tc.want {
			t.Errorf("opensSession(%s, %s) = %v", tc.protocol, tc.method, got)
		}
	}

	f := newBreakerFixtureWithPrimary(t, 1, func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "no session") })
	})
	c := providerConnection(t, f.aURL, modelapi.Provider{ID: modelapi.ProviderOpenAI}, modelapi.ProtocolOpenAIResponses, bearerRef, "openai.v1.responses", "openai.v1.responses-websocket")
	c.Surface.ID, c.Surface.Models = "ws", []string{"m"}
	c.Surface.WebSocket = &modelapi.WebSocketSessions{Metering: modelapi.SessionMeteringToken}
	putProviderSurface(t, f.store, c)
	f.model(AccessPointModel{Name: "m", SurfaceRef: "ws", NativeModel: "m"})
	f.as(apUser("alice"), "llm:surface:ws:*", "llm:model:*")
	var changes []string
	f.h.Breakers.OnTransition = func(state string) { changes = append(changes, state) }
	breakers, policy := f.h.routeBreakers(), f.h.AccessPoint.UpstreamBreaker.policy()
	key := routing.BreakerKey("tenant", "r", "m", routing.Backend{SurfaceRef: "ws", NativeModel: "m"})
	breakers.Record(key, policy, breakers.Allow(key, policy), routing.OutcomeUnavailable, http.StatusServiceUnavailable)
	f.advance(30 * time.Second)

	served := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(served)
		f.router.ServeHTTP(w, r)
	}))
	defer srv.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/ap/r/v1/responses?model=m", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	<-served
	if got := strings.Join(changes, ","); got != "open,half_open,open" {
		t.Fatalf("changes %s", got)
	}
	if s := breakers.State(key); s.RetryAt == nil || s.RetryAt.Sub(f.clock()) != time.Minute {
		t.Fatalf("a failed probe doubles the interval: %+v", s)
	}
}

// TestBreakerCountsAnOpenedSession: a WebSocket session tells the breaker whether the
// provider opens it. As the probe it closes the breaker, so nobody waits until it ends.
// Otherwise it makes up for sessions that did not open, but not for calls that failed.
// How it ends says nothing, and neither does a session that AIPlex refuses.
func TestBreakerCountsAnOpenedSession(t *testing.T) {
	openAI := &modelapi.Provider{ID: modelapi.ProviderOpenAI}
	for _, tc := range []struct {
		name, path, protocol, operation string
		provider                        *modelapi.Provider
	}{
		{"Realtime", "/v1/realtime", modelapi.ProtocolOpenAIRealtime, "openai.v1.realtime", openAI},
		{"Responses", "/v1/responses", modelapi.ProtocolOpenAIResponses, "openai.v1.responses-websocket", openAI},
		{"Live", geminiLivePath, clientplex.GenAI, "live.connect", nil},
	} {
		for _, routed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/routed=%t", tc.name, routed), func(t *testing.T) {
				f := newAPFixture(t)
				var down atomic.Bool
				f.upstream.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if down.Load() {
						http.Error(w, "down", http.StatusServiceUnavailable)
						return
					}
					conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
					if err != nil {
						t.Error(err)
						return
					}
					defer conn.Close()
					_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"session.created"}`))
					for err == nil {
						_, _, err = conn.ReadMessage()
					}
				})
				surface := modelapi.Surface{ID: "s", Protocol: tc.protocol, Origin: f.upstream.URL, Models: []string{"m"}, Provider: tc.provider}
				var err error
				if tc.provider != nil {
					surface.Operations, err = modelapi.SelectProviderOperations(tc.provider.ID, tc.operation)
				} else {
					surface.APIVersion, surface.Project, surface.Location, surface.Publisher = "v1", "project", "global", "google"
					surface.Operations, err = modelapi.SelectOperations(tc.operation)
				}
				if err != nil {
					t.Fatal(err)
				}
				f.put("model-surface", "s", ModelConnection{Surface: surface, IdentityRef: "host"})
				backend := routing.Backend{SurfaceRef: "s", NativeModel: "m"}
				entry := AccessPointModel{Name: "m", SurfaceRef: "s", NativeModel: "m"}
				f.h.AccessPoint.UpstreamBreaker = UpstreamBreakerOptions{Failures: 4, Cooldown: 30 * time.Second, MaxCooldown: time.Minute}
				policy := f.h.AccessPoint.UpstreamBreaker.policy()
				if routed {
					entry = AccessPointModel{Name: "m", Backends: []routing.Backend{backend}, Routing: &routing.Routing{Breaker: &routing.Breaker{FailureThreshold: 4, OpenMS: 30000}}}
					policy = entry.Routing.Effective()
				}
				if err = f.h.validateAccessPointModels(context.Background(), "tenant", []AccessPointModel{entry}); err != nil {
					t.Fatal(err)
				}
				f.put(AccessPointKind, "ws", AccessPoint{ID: "ws", CallerKinds: []string{CallerUser}, Models: []AccessPointModel{entry}})
				f.as(apUser("alice"), "llm:surface:s:*", "llm:model:*")
				records := attachLedger(t, f.h)
				var seconds atomic.Int64
				f.h.Breakers = routing.NewBreakers(func() time.Time { return time.Unix(seconds.Load(), 0) })
				breakers, key := f.h.routeBreakers(), routing.BreakerKey("tenant", "ws", "m", backend)

				expect := func(when, state string, failures int) {
					t.Helper()
					if s := breakers.State(key); s.State != state || s.ConsecutiveFailures != failures {
						t.Errorf("%s: %s with %d failures, want %s with %d", when, s.State, s.ConsecutiveFailures, state, failures)
					}
				}
				failedCall := func() {
					breakers.Record(key, policy, breakers.Allow(key, policy), routing.OutcomeUnavailable, http.StatusServiceUnavailable)
				}
				session := func(opens bool) (end func()) {
					t.Helper()
					served := make(chan struct{})
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						defer close(served)
						f.router.ServeHTTP(w, r)
					}))
					conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/ap/ws"+tc.path+"?model=m", nil)
					if err != nil {
						t.Fatal(err)
					}
					if tc.provider == nil {
						_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"setup":{"model":"m"}}`))
					}
					if _, _, err = conn.ReadMessage(); (err == nil) != opens {
						t.Fatalf("the session has opened: %t, %v", err == nil, err)
					}
					return func() {
						conn.Close()
						<-served
						server.Close()
					}
				}
				failedSession := func() {
					t.Helper()
					down.Store(true)
					session(false)()
					down.Store(false)
				}
				refusedSession := func() {
					t.Helper()
					t.Setenv("COHESION_HOST_CREDENTIAL", "")
					session(false)()
					t.Setenv("COHESION_HOST_CREDENTIAL", "operator-upstream-token")
				}

				failedCall()
				failedSession()
				expect("a call has failed and a session has not opened", routing.StateClosed, 2)
				end := session(true)
				expect("a session has opened", routing.StateClosed, 1)
				failedCall()
				failedSession()
				end()
				expect("it has ended", routing.StateClosed, 3)
				refusedSession()
				expect("AIPlex has refused a session", routing.StateClosed, 3)
				failedCall()
				seconds.Add(30)
				refusedSession()
				expect("AIPlex has refused the probe", routing.StateHalfOpen, 4)
				end = session(true)
				expect("the probe has opened a session", routing.StateClosed, 0)
				end()
				expect("the probe has ended", routing.StateClosed, 0)

				var recorded []string
				for _, record := range records() {
					recorded = append(recorded, outcomes(record))
				}
				slices.Sort(recorded)
				want := "s:ok s:ok s:refused s:refused s:unavailable s:unavailable"
				if !routed || tc.name == "Responses" { // no attempts
					want = "     "
				}
				if got := strings.Join(recorded, " "); got != want {
					t.Errorf("recorded %q, want %q", got, want)
				}
			})
		}
	}
}
