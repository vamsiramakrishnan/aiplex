package apiserver

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/internal/testutil/wait"
	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
)

// gatewayRoutes are the routes outside /ap/ that run in the gateway lane. The
// lane of every other route follows its access class, so a new route needs an
// entry here only when it carries callers' traffic or holds a stream open.
var gatewayRoutes = map[string]bool{
	"/api/v1/a2a/connections/{id}/invoke":    true,
	"/api/v1/a2a/shared/{id}/invoke":         true,
	"/api/v1/egress/evaluate":                true,
	"/api/v1/egress/settle":                  true,
	"/api/v1/iam/native/bindings/{id}/read":  true,
	"/api/v1/llm/gateway/{id}/*":             true,
	"/api/v1/llm/native/{id}/*":              true,
	"/api/v1/mcp/connections/{id}/invoke":    true,
	"/events/stream":                         true,
	"/internal/envoy/authorize":              true,
	"/internal/envoy/authorize/*":            true,
	"/internal/policy-denials":               true,
	"/internal/projections/rebuild/{run_id}": true,
	"/internal/tape/events":                  true,
	"/otlp/v1/logs":                          true,
	"/otlp/v1/metrics":                       true,
	"/otlp/v1/traces":                        true,
}

func TestEveryRouteRunsInItsLane(t *testing.T) {
	s := newAuthzServer(t)
	policy := routePolicy(s.cfg)
	seen := map[string]bool{}
	for _, route := range walkRoutes(t, s.handler) {
		rule := policy.Lookup(route.Method, route.Pattern)
		want := telemetry.LaneAdmin
		switch {
		case strings.HasPrefix(route.Pattern, "/ap/"), gatewayRoutes[route.Pattern]:
			want = telemetry.LaneGateway
		case rule.Access == api.RoutePublic, rule.Access == api.RouteAuthenticated:
			want = telemetry.LaneSelfService
		}
		if got := rule.Lane(); got != want {
			t.Errorf("%s (%s) runs in the %s lane, want %s", route.key(), rule.Access, got, want)
		}
		seen[route.Pattern] = true
	}
	for pattern := range gatewayRoutes {
		if !seen[pattern] {
			t.Errorf("gatewayRoutes names %s, which is not mounted", pattern)
		}
	}
	for route, want := range map[[2]string]string{
		{"POST", "/api/v1/me/top-up-requests"}:          telemetry.LaneSelfService,
		{"POST", "/api/v1/top-up-requests/{id}/decide"}: telemetry.LaneSelfService,
		{"GET", "/api/v1/iam/whoami"}:                   telemetry.LaneSelfService,
		{"POST", "/api/v1/budgets/{id}/top-ups"}:        telemetry.LaneAdmin,
		{"POST", "/auth/token-hook"}:                    telemetry.LaneAdmin,
		{"POST", "/api/v1/a-route-without-a-rule"}:      telemetry.LaneAdmin,
	} {
		if got := policy.Lookup(route[0], route[1]).Lane(); got != want {
			t.Errorf("%s %s runs in the %s lane, want %s", route[0], route[1], got, want)
		}
	}
}

// listenAPI serves h with the product's connection limits.
func listenAPI(t *testing.T, cfg *config.Config, h http.Handler) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := newHTTPServer(cfg, h)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return ln.Addr().String()
}

// sendUnfinished sends a request that promises a body and never sends all of it.
func sendUnfinished(t *testing.T, addr, method, path, token string) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	_, err = fmt.Fprintf(c, "%s %s HTTP/1.1\r\nHost: api\r\nAuthorization: Bearer %s\r\nContent-Type: application/json\r\nContent-Length: 64\r\n\r\n{", method, path, token)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// answerTo reads the answer to a request of sendUnfinished.
func answerTo(c net.Conn) (*http.Response, error) {
	giveUp := time.AfterFunc(10*time.Second, func() { _ = c.Close() })
	defer giveUp.Stop()
	return http.ReadResponse(bufio.NewReader(c), nil)
}

// One signed-in developer sends more unfinished requests than a lane holds.
// Operators, connectors and other developers keep working, the stalled
// requests end, and the log names the lane, the reason and the caller.
func TestUnfinishedBodiesOfOneCallerBlockNobodyElse(t *testing.T) {
	logs := &syncLogBuffer{}
	previous := log.Logger
	log.Logger = zerolog.New(logs).Level(zerolog.WarnLevel)
	t.Cleanup(func() { log.Logger = previous })
	const lane, unfinished, grace = 16, 48, 3 * time.Second
	s := newAuthzServer(t, func(c *config.Config) {
		c.ReadHeaderTimeout, c.QueueTimeout = grace, 500*time.Millisecond
		c.AdminMaxInFlight, c.AdminMaxQueued = lane, 64
	})
	addr := listenAPI(t, s.cfg, s.handler)
	stalledEnd := time.After(grace)
	stalled := make([]net.Conn, unfinished)
	for i := range stalled {
		stalled[i] = sendUnfinished(t, addr, "POST", "/api/v1/me/top-up-requests", "no-role")
	}

	call := func(method, path, token, body string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(method, "http://"+addr+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(raw)
	}
	// The caller holds its share once one more request of its own is refused.
	for {
		code, body := call("GET", "/api/v1/iam/whoami", "no-role", "")
		if code == http.StatusTooManyRequests {
			if !strings.Contains(body, `"RATE_LIMITED"`) || !strings.Contains(body, `"reason":"caller_share"`) {
				t.Fatalf("share refusal = %s", body)
			}
			break
		}
		select {
		case <-stalledEnd:
			t.Fatalf("the caller was never refused; last answer %d %s", code, body)
		default:
		}
	}
	if code, body := call("GET", "/api/v1/budgets", "admin", ""); code != http.StatusOK {
		t.Errorf("admin: %d %s", code, body)
	}
	if code, body := call("POST", "/api/v1/budgets/id-1/top-ups", "budget-adjuster", `{"amount":"1"}`); code != http.StatusNotFound {
		t.Errorf("connector top-up did not reach its handler: %d %s", code, body)
	}
	for _, token := range []string{"viewer", "admin"} {
		if code, body := call("GET", "/api/v1/iam/whoami", token, ""); code != http.StatusOK {
			t.Errorf("%s self-service: %d %s", token, code, body)
		}
	}
	select {
	case <-stalledEnd:
		t.Fatal("the other callers were answered only after the stalled requests had ended")
	default:
	}

	codes := map[int]int{}
	for _, c := range stalled {
		res, err := answerTo(c)
		if err != nil {
			t.Fatalf("a stalled request got no answer: %v", err)
		}
		codes[res.StatusCode]++
	}
	if codes[http.StatusRequestTimeout] == 0 || codes[http.StatusRequestTimeout] > lane*3/4 ||
		codes[http.StatusRequestTimeout]+codes[http.StatusTooManyRequests] != unfinished {
		t.Errorf("stalled requests were answered %v", codes)
	}

	var line struct {
		Lane     string `json:"lane"`
		Reason   string `json:"reason"`
		Refused  int    `json:"refused_since_last_line"`
		Busiest  string `json:"busiest_caller"`
		InFlight int    `json:"busiest_caller_in_flight"`
	}
	lines := 0
	for _, raw := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		if !strings.Contains(raw, "load shedding") {
			continue
		}
		lines++
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			t.Fatal(err)
		}
	}
	if lines != 1 || line.Lane != telemetry.LaneSelfService || line.Reason != telemetry.ShedCallerShare ||
		line.Refused < 1 || !strings.HasPrefix(line.Busiest, "principal-") || line.InFlight < 1 || line.InFlight > lane*3/4 {
		t.Errorf("%d log lines, last %+v\n%s", lines, line, logs.String())
	}
}

// The calls that a caller has running do not keep those it has finished from
// being booked: the egress processor reports each of them once.
func TestRunningCallsLeaveRoomForTheirSettlements(t *testing.T) {
	const lane = 16
	s := newAuthzServer(t, func(c *config.Config) { c.MaxInFlight, c.MaxQueued = lane, 64 })
	addr := listenAPI(t, s.cfg, s.handler)
	post := func(path, body string) (int, string) {
		t.Helper()
		req, err := http.NewRequest("POST", "http://"+addr+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer no-role")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(raw)
	}
	for range lane {
		sendUnfinished(t, addr, "POST", "/api/v1/egress/evaluate", "no-role")
	}
	// The share counts the requests still being admitted as running, so some
	// of these may be refused while the others arrive, and the caller then
	// holds less than its share: send more until it holds all of it.
	wait.Until(t, 5*time.Second, "the caller to hold its share", func() bool {
		_, body := post("/api/v1/egress/evaluate", `{}`)
		if strings.Contains(body, `"reason":"caller_share"`) {
			return true
		}
		sendUnfinished(t, addr, "POST", "/api/v1/egress/evaluate", "no-role")
		return false
	})
	if code, body := post(api.EgressSettlePath, `{"reservation_id":"r","http_status":200}`); code != http.StatusNotFound || !strings.Contains(body, "RESERVATION_NOT_FOUND") {
		t.Errorf("a settlement was answered %d %s", code, body)
	}
}

// countedIdentities counts how often the grants of a caller are read.
type countedIdentities struct {
	*registry.MemoryStore
	reads atomic.Int64
}

func (s *countedIdentities) ReadIdentityAccess(ctx context.Context, principal string) ([]models.RoleBinding, []string, int64, error) {
	s.reads.Add(1)
	return s.MemoryStore.ReadIdentityAccess(ctx, principal)
}

// A caller that ignores its refusals costs the others nothing but the check of
// its token: no read of the store, and no event in the audit log.
func TestARequestOverTheRateLimitReachesNoStore(t *testing.T) {
	const limit, sent = 3, 10
	identities := &countedIdentities{MemoryStore: registry.NewMemoryStore()}
	authzRoleBindings(t, identities.MemoryStore)
	s := newAuthzServerWithOptions(t, resources.NewMemoryStore(), serverOptions{identity: authzIdentity(identities)},
		func(c *config.Config) { c.AdminRateLimitRPM = limit })
	codes := map[int]int{}
	for range sent {
		r := httptest.NewRequest("PUT", "/api/v1/budgets/id-1", strings.NewReader(`{}`))
		r.Header.Set("Authorization", "Bearer no-role")
		w := httptest.NewRecorder()
		s.handler.ServeHTTP(w, r)
		codes[w.Code]++
	}
	if codes[http.StatusForbidden] != limit || codes[http.StatusTooManyRequests] != sent-limit {
		t.Fatalf("answers %v", codes)
	}
	if n := identities.reads.Load(); n != limit {
		t.Errorf("the caller's grants were read %d times for %d requests within the limit", n, limit)
	}
	s.close()
	page, err := s.store.audit.List(t.Context(), authzHomeTenant, audit.Filter{})
	if err != nil || len(page.Events) != limit {
		t.Errorf("%d audit events, %v", len(page.Events), err)
	}
}

// The deadlines must reach the connection through every wrapper of the mounted
// server: a slow upload outlives ReadTimeout, and a request that is refused
// before any handler reads its body, or a probe, does not wait for the body.
func TestBodyDeadlinesReachTheConnection(t *testing.T) {
	s := newAuthzServer(t, func(c *config.Config) {
		c.ReadHeaderTimeout, c.QueueTimeout = time.Second, 100*time.Millisecond
	})
	addr := listenAPI(t, s.cfg, s.handler)

	// The upload takes 1.6 seconds, longer than ReadTimeout.
	pr, pw := io.Pipe()
	uploaded := make(chan struct{})
	go func() {
		next := time.NewTicker(200 * time.Millisecond)
		defer next.Stop()
		for range 8 {
			<-next.C
			_, _ = io.WriteString(pw, strings.Repeat(" ", 16<<10))
		}
		close(uploaded)
		_ = pw.Close()
	}()
	req, err := http.NewRequest("POST", "http://"+addr+"/api/v1/me/top-up-requests", pr)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer no-role")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	select {
	case <-uploaded:
	default:
		t.Error("a slow upload was answered before its end")
	}
	if res.StatusCode != http.StatusBadRequest {
		t.Errorf("a slow upload was answered %d, want 400 for its empty JSON", res.StatusCode)
	}

	want := map[string]int{
		"POST /api/v1/budgets/id-1/top-ups": http.StatusUnauthorized,
		"GET /healthz":                      http.StatusOK,
		"POST /no/such/route":               http.StatusNotFound,
	}
	unfinished := map[string]net.Conn{}
	for route := range want {
		method, path, _ := strings.Cut(route, " ")
		unfinished[route] = sendUnfinished(t, addr, method, path, "not-a-token")
	}
	for route, c := range unfinished {
		res, err := answerTo(c)
		if err != nil || res.StatusCode != want[route] {
			t.Errorf("%s with an unfinished body: %v %v, want %d", route, res, err, want[route])
		}
	}
}

// slots asks for one slot after the other for each caller in turn until every
// caller is refused, and returns what each holds.
func slots(size, callers int) map[holder]int64 {
	p := newLane(telemetry.LaneGateway, size, 1)
	for refused := 0; refused < callers; {
		refused = 0
		for c := range callers {
			if !p.sem.TryAcquire(1) {
				return p.held
			}
			p.inFlight.Add(1)
			if !p.take(holder{caller: fmt.Sprint(c)}, true) {
				p.inFlight.Add(-1)
				p.sem.Release(1)
				refused++
			}
		}
	}
	return p.held
}

func TestCallerShareLeavesRoomForOthers(t *testing.T) {
	for _, tc := range []struct{ size, callers, most, held int64 }{
		{1, 1, 1, 1},       // a caller's first request always runs
		{64, 1, 48, 48},    // a self-service lane, one greedy caller
		{512, 1, 384, 384}, // the gateway lane
		{512, 2, 219, 438},
		{512, 10, 50, 495},
	} {
		var most, held int64
		for _, n := range slots(int(tc.size), int(tc.callers)) {
			most, held = max(most, n), held+n
		}
		if most != tc.most || held != tc.held {
			t.Errorf("%d callers in %d slots hold %d (at most %d each), want %d (%d)", tc.callers, tc.size, held, most, tc.held, tc.most)
		}
	}
}

// Operators and connectors may use their whole lane; a slot taken comes back.
func TestAdminLaneHasNoCallerShare(t *testing.T) {
	p, connector := newLane(telemetry.LaneAdmin, 4, 1), holder{caller: "connector"}
	for i := range 4 {
		p.inFlight.Add(1)
		if !p.take(connector, false) {
			t.Fatalf("request %d refused", i+1)
		}
	}
	if caller, held := p.busiest(); caller != "connector" || held != 4 {
		t.Fatalf("busiest = %s %d", caller, held)
	}
	for range 4 {
		p.give(connector)
	}
	if len(p.held) != 0 {
		t.Fatalf("held after release = %v", p.held)
	}
}
