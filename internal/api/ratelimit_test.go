package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
)

func TestAnonymousRateLimitIsPerAddressNotPerConnection(t *testing.T) {
	h := RateLimit(5)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	limited := false
	for i := 0; i < 10; i++ {
		r := httptest.NewRequest("GET", "/healthz", nil)
		r.RemoteAddr = "192.0.2.7:" + strconv.Itoa(40000+i)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		limited = limited || w.Code == http.StatusTooManyRequests
	}
	if !limited {
		t.Fatal("a new source port bypassed the anonymous rate limit")
	}
}

func TestRateLimitClassesExemptProbesAndNativeAP429(t *testing.T) {
	h := RateLimitWithConfig(RateLimitConfig{
		GatewayRPM:   1,
		AdminRPM:     3,
		ExemptProbes: true,
	})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	send := func(path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, path, nil)
		r.RemoteAddr = "192.0.2.9:12345"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	// Probes are never limited.
	for range 5 {
		if w := send("/healthz"); w.Code != http.StatusOK {
			t.Fatalf("probe /healthz limited: %d", w.Code)
		}
	}

	// Gateway bucket exhausts at 1 RPM and returns Google-shaped 429 on BAIC /ap.
	if w := send("/ap/team/v1internal:streamGenerateContent"); w.Code != http.StatusOK {
		t.Fatalf("first gateway request = %d, want 200", w.Code)
	}
	w := send("/ap/team/v1internal:streamGenerateContent")
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "60" {
		t.Fatalf("second gateway request = %d headers=%v", w.Code, w.Header())
	}
	var gErr struct {
		Error struct {
			Code    int    `json:"code"`
			Status  string `json:"status"`
			Details []struct {
				Reason   string            `json:"reason"`
				Metadata map[string]string `json:"metadata"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &gErr); err != nil || gErr.Error.Status != "RESOURCE_EXHAUSTED" ||
		len(gErr.Error.Details) != 1 || gErr.Error.Details[0].Reason != "RATE_LIMITED" || gErr.Error.Details[0].Metadata["retryable"] != "true" {
		t.Fatalf("unexpected Google /ap 429 body: %s", w.Body.String())
	}

	// Admin/control class has its own independent 3 RPM bucket.
	for i := range 3 {
		if aw := send("/api/v1/usage/records"); aw.Code != http.StatusOK {
			t.Fatalf("admin request %d = %d, want 200 while gateway bucket exhausted", i+1, aw.Code)
		}
	}
	if aw := send("/api/v1/usage/records"); aw.Code != http.StatusTooManyRequests {
		t.Fatalf("4th admin request = %d, want 429", aw.Code)
	}
}

func TestRateLimitLeavesOutCallbacksSettlementsAndSignIn(t *testing.T) {
	p := newRateReplica(nil, rateLimitTestTime, 1, 1)
	for path, limited := range map[string]bool{
		"/healthz": false, "/readyz": false, "/metrics": false,
		// Hydra calls it for each token of every client.
		"/auth/token-hook":      false,
		"/internal/tape/events": false, EnvoyAuthorizationPath + "/ap/team/v1/messages": false,
		EgressSettlePath: false, "/api/v1/egress/evaluate": true,
		// What a client reads before it signs in.
		"/auth/login": false, "/join": false, "/join/ide": false,
		"/.well-known/oauth-protected-resource/ap/team":    false,
		"/ap/team/.well-known/oauth-protected-resource":    false,
		"/mcp/client-metadata/slack.json":                  false,
		"/.well-known/aiplex-auth":                         true,
		"/ap/team/v1/.well-known/oauth-protected-resource": true,
	} {
		p.send("", path)
		if code := p.send("", path).Code; (code == http.StatusTooManyRequests) != limited {
			t.Errorf("second request to %s = %d, limited %t", path, code, limited)
		}
	}
}

// Without TRUSTED_PROXY_HOPS everybody behind a load balancer has its address.
// Whatever one of them sends, the others can still find out how to sign in.
func TestAFloodFromAnAddressLeavesItsSignIn(t *testing.T) {
	p := newRateReplica(nil, rateLimitTestTime, 1, 1)
	for _, path := range []string{"/nope", "/ap/team/v1/messages"} {
		p.send("", path)
		if code := p.send("", path).Code; code != http.StatusTooManyRequests {
			t.Fatalf("second request to %s = %d", path, code)
		}
	}
	if code := p.send("", "/.well-known/aiplex-auth").Code; code != http.StatusOK {
		t.Errorf("sign-in methods = %d", code)
	}
}

func TestAnonymousRateLimitIsPerClientBehindAProxy(t *testing.T) {
	SetTrustedProxyHops(1)
	defer SetTrustedProxyHops(0)
	h := RateLimit(1)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	send := func(client string) int {
		r := httptest.NewRequest("GET", "/nope", nil)
		r.RemoteAddr = "192.0.2.7:40000"
		r.Header.Set("X-Forwarded-For", "203.0.113.1, "+client) // the proxy adds the last one
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	for _, step := range []struct {
		client string
		want   int
	}{
		{"198.51.100.1", 200}, {"198.51.100.1", 429}, {"198.51.100.2", 200},
		// The same clients as some proxies write them, and a new one.
		{"::ffff:198.51.100.1", 429}, {"::ffff:198.51.100.3", 200},
		// A host can use every address of its IPv6 network.
		{"2001:db8:1:2::1", 200}, {"2001:db8:1:2:9::1", 429}, {"2001:db8:1:3::1", 200},
	} {
		if got := send(step.client); got != step.want {
			t.Errorf("request from %s = %d, want %d", step.client, got, step.want)
		}
	}
}

// sharedCounterFake is a shared counter in memory with the window rule of the
// SQL one. fail, when set, is returned instead of a count; hang makes a count
// wait for its deadline.
type sharedCounterFake struct {
	windows map[string]rateWindow
	calls   int
	fail    error
	hang    bool
}

func (c *sharedCounterFake) CountRequest(ctx context.Context, key string, now time.Time, window time.Duration) (int64, time.Time, error) {
	c.calls++
	if c.hang {
		<-ctx.Done()
	}
	if err := ctx.Err(); err != nil {
		return 0, time.Time{}, err
	}
	if c.fail != nil {
		return 0, time.Time{}, c.fail
	}
	if c.windows == nil {
		c.windows = map[string]rateWindow{}
	}
	w, ok := c.windows[key]
	if age := now.Sub(w.opened); !ok || age <= -window || age >= window {
		w = rateWindow{opened: now}
	}
	w.requests++
	c.windows[key] = w
	return w.requests, w.opened, nil
}

type rateReplica struct {
	limit *callerRateLimit
	at    time.Time
	h     http.Handler
	logs  bytes.Buffer // of its requests
}

func newRateReplica(shared SharedRequestCounter, at time.Time, gateway, admin int) *rateReplica {
	p := &rateReplica{at: at}
	p.limit = newCallerRateLimit(RateLimitConfig{GatewayRPM: gateway, AdminRPM: admin, ExemptProbes: true, Shared: shared}, func() time.Time { return p.at })
	p.h = p.limit.middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	return p
}

const rateLimitTestPath = "/ap/team/v1/chat/completions"

var rateLimitTestTime = time.Date(2026, 1, 2, 3, 4, 30, 0, time.UTC)

func (p *rateReplica) send(principal, path string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, nil)
	r.RemoteAddr = "192.0.2.55:9000"
	r = r.WithContext(zerolog.New(&p.logs).WithContext(r.Context()))
	if principal != "" {
		r = r.WithContext(context.WithValue(r.Context(), keyWIFIdentity, &models.WIFIdentity{PrincipalID: principal}))
	}
	w := httptest.NewRecorder()
	p.h.ServeHTTP(w, r)
	return w
}

func (p *rateReplica) codes(principal string, n int) map[int]int {
	out := map[int]int{}
	for range n {
		out[p.send(principal, rateLimitTestPath).Code]++
	}
	return out
}

// Callers get the same decision, Retry-After and body from both backends.
func TestRateLimitWindowAndRetryAfterMatchAcrossBackends(t *testing.T) {
	type answer struct {
		code       int
		retryAfter string
		body       string
	}
	run := func(shared SharedRequestCounter) []answer {
		p := newRateReplica(shared, rateLimitTestTime, 2, 0)
		var out []answer
		for _, wait := range []time.Duration{0, 10 * time.Second, 5 * time.Second, 44500 * time.Millisecond, 400 * time.Millisecond, 100 * time.Millisecond, time.Second, 0} {
			p.at = p.at.Add(wait)
			w := p.send("alice", rateLimitTestPath)
			out = append(out, answer{w.Code, w.Header().Get("Retry-After"), w.Body.String()})
		}
		return out
	}
	local, shared := run(nil), run(&sharedCounterFake{})
	if !reflect.DeepEqual(local, shared) {
		t.Fatalf("the backends answer differently:\nmemory %+v\nstore  %+v", local, shared)
	}
	// Two pass in the window that opens at 0s. At 15s, 59.5s and 59.9s the
	// caller must wait 45s, 0.5s and 0.1s; at 60s a new window opens.
	want := []answer{{code: 200}, {code: 200}, {429, "45", ""}, {429, "1", ""}, {429, "1", ""}, {code: 200}, {code: 200}, {429, "59", ""}}
	for i, a := range local {
		if a.code != want[i].code || a.retryAfter != want[i].retryAfter {
			t.Errorf("request %d = %d with Retry-After %q, want %d and %q", i+1, a.code, a.retryAfter, want[i].code, want[i].retryAfter)
		}
	}
}

func TestRateLimitHoldsAcrossReplicas(t *testing.T) {
	shared := &sharedCounterFake{}
	a, b := newRateReplica(shared, rateLimitTestTime, 2, 3), newRateReplica(shared, rateLimitTestTime, 2, 3)
	if a.send("alice", rateLimitTestPath).Code != 200 || b.send("alice", rateLimitTestPath).Code != 200 {
		t.Fatal("a request within the limit was refused")
	}
	if a.send("alice", rateLimitTestPath).Code != 429 || b.send("alice", rateLimitTestPath).Code != 429 {
		t.Fatal("the replicas do not share the limit")
	}
	if a.send("bob", rateLimitTestPath).Code != 200 || a.send("alice", "/api/v1/usage/records").Code != 200 {
		t.Fatal("another caller or route class shares the window")
	}
	calls := shared.calls
	if a.codes("alice", 50)[429] != 50 || b.codes("alice", 50)[429] != 50 {
		t.Fatal("a caller over the limit was let through")
	}
	if shared.calls != calls {
		t.Fatalf("%d refused requests reached the shared counter", shared.calls-calls)
	}
	const line = `{"level":"info","principal_id":"alice","rate_limit_class":"gateway","limit":2,"message":"caller reached its rate limit"}` + "\n"
	if a.logs.String() != line || b.logs.String() != line {
		t.Fatalf("want one line from each replica for 51 refusals, got\n%s%s", &a.logs, &b.logs)
	}
	if a.send("", rateLimitTestPath); shared.calls != calls {
		t.Fatal("a request without a verified identity reached the shared counter")
	}
}

// The limit is never lifted: a replica that cannot reach the counter goes on
// from the highest count it knows, and says so once a minute.
func TestRateLimitHoldsWithoutTheSharedCounter(t *testing.T) {
	var logs bytes.Buffer
	previous := log.Logger
	log.Logger = zerolog.New(&logs)
	t.Cleanup(func() { log.Logger = previous })
	shared := &sharedCounterFake{}
	a, b := newRateReplica(shared, rateLimitTestTime, 5, 0), newRateReplica(shared, rateLimitTestTime, 5, 0)
	a.codes("alice", 3)
	b.codes("alice", 1) // b learns that four requests were counted
	shared.fail = errors.New("connection refused")
	calls := shared.calls
	if got := b.codes("alice", 4); got[200] != 1 || got[429] != 3 {
		t.Fatalf("replica on its own answered %v", got)
	}
	if got := b.codes("bob", 9); got[200] != 5 {
		t.Fatalf("replica on its own answered %v", got)
	}
	if shared.calls != calls+1 {
		t.Fatalf("%d attempts within the pause, want 1", shared.calls-calls)
	}
	// One attempt after each pause until the counter answers again.
	b.at = b.at.Add(sharedCountPause)
	if b.codes("carol", 3); shared.calls != calls+2 {
		t.Fatalf("%d attempts after one pause, want 2", shared.calls-calls)
	}
	shared.fail = nil
	b.at = b.at.Add(sharedCountPause)
	if b.codes("dave", 3); shared.calls != calls+5 {
		t.Fatalf("%d attempts after recovery, want 5", shared.calls-calls)
	}
	var line struct{ Level, Error, Reason string }
	if err := json.Unmarshal(logs.Bytes(), &line); err != nil {
		t.Fatalf("want one warning, got %v: %s", err, logs.String())
	}
	if line.Level != "warn" || line.Error != "connection refused" || line.Reason != "store_error" {
		t.Fatalf("warning %s", logs.String())
	}
}

func TestRateLimitSharedCounterCannotLoosenTheLimit(t *testing.T) {
	shared := &sharedCounterFake{}
	// Clocks an hour apart keep resetting the shared window.
	a, b := newRateReplica(shared, rateLimitTestTime, 5, 0), newRateReplica(shared, rateLimitTestTime.Add(time.Hour), 5, 0)
	passed := 0
	for range 20 {
		for _, p := range []*rateReplica{a, b} {
			if p.send("alice", rateLimitTestPath).Code == 200 {
				passed++
			}
		}
	}
	if passed != 10 {
		t.Fatalf("%d requests passed two replicas that count alone, want 10", passed)
	}
	// An answer for the window before the current one arrives late.
	l := newRateReplica(nil, rateLimitTestTime, 5, 0).limit
	l.add("alice", rateLimitTestTime)
	l.raise("alice", rateWindow{opened: rateLimitTestTime.Add(-rateLimitWindow), requests: 4})
	if w := l.add("alice", rateLimitTestTime); w.requests != 2 || w.opened != rateLimitTestTime {
		t.Fatalf("window after a late answer: %+v", w)
	}
}

func TestRateLimitSharedCounterHoldsARequestForItsDeadlineOnly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newRateReplica(&sharedCounterFake{hang: true}, rateLimitTestTime, 5, 0)
		start := time.Since(rateLimitTestTime)
		if w := p.send("alice", rateLimitTestPath); w.Code != http.StatusOK {
			t.Fatal(w.Code)
		}
		if held := time.Since(rateLimitTestTime) - start; held != sharedCountTimeout {
			t.Fatalf("a request was held for %s, want %s", held, sharedCountTimeout)
		}
		if pause := p.limit.paused.Load(); pause == nil || pause.reason != "timeout" {
			t.Fatalf("pause after a deadline: %+v", pause)
		}
	})
}

// Closing connections must neither escape the count nor pass for an outage.
func TestRateLimitCountsRequestsOfClientsThatHangUp(t *testing.T) {
	shared := &sharedCounterFake{}
	p := newRateReplica(shared, rateLimitTestTime, 5, 0)
	ctx, cancel := context.WithCancel(context.WithValue(t.Context(), keyWIFIdentity, &models.WIFIdentity{PrincipalID: "alice"}))
	cancel()
	p.h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, rateLimitTestPath, nil).WithContext(ctx))
	if len(shared.windows) != 1 || p.limit.paused.Load() != nil {
		t.Fatalf("%d windows, pause %+v", len(shared.windows), p.limit.paused.Load())
	}
}

func TestRateLimitKeyIsDistinctPortableText(t *testing.T) {
	seen := map[string]string{}
	for _, class := range []string{"gateway", "admin"} {
		for _, id := range []string{"", "a", "b", "a\x00b", "192.0.2.1", "principal-\xff", strings.Repeat("x", 4096)} {
			for _, verified := range []bool{true, false} {
				r := httptest.NewRequest(http.MethodGet, "/", nil)
				r.RemoteAddr = id
				if verified {
					r = r.WithContext(context.WithValue(r.Context(), keyWIFIdentity, &models.WIFIdentity{PrincipalID: id}))
				}
				key, _ := rateLimitKey(r, class)
				if !regexp.MustCompile("^[0-9a-f]{64}$").MatchString(key) {
					t.Fatalf("key %q", key)
				}
				name := fmt.Sprintf("%s/%v/%q", class, verified, id)
				if other, dup := seen[key]; dup {
					t.Fatalf("%s and %s share a key", name, other)
				}
				seen[key] = name
			}
		}
	}
}

func TestRateLimitTracksABoundedNumberOfCallers(t *testing.T) {
	l := newRateReplica(nil, rateLimitTestTime, 1, 0).limit
	for i := range rateLimitCallers + 1000 {
		l.add(strconv.Itoa(i), rateLimitTestTime)
	}
	if n := l.windows.Len(); n != rateLimitCallers {
		t.Fatalf("tracking %d callers", n)
	}
}
