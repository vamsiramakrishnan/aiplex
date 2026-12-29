package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/rs/zerolog"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/testutil/upstream"
	"github.com/vamsiramakrishnan/aiplex/internal/testutil/wait"
	"github.com/vamsiramakrishnan/aiplex/pkg/a2aprotocol"
	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// patience is how long these tests wait for the response headers of an upstream.
const patience = 20 * time.Millisecond

// refusingOrigin refuses connections. No test server ever gets this port, while the
// port of a closed one can belong to another test already.
const refusingOrigin = "http://127.0.0.1:1"

// limitHeaders returns the runtime of h with patience as its header limit.
func limitHeaders(t *testing.T, h *ConnectedHandler) *connections.Runtime {
	t.Helper()
	cfg := h.Runtime.Config
	cfg.Network.ResponseHeaderTimeout = patience
	runtime, err := connections.New(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	return runtime
}

// hang takes a request and never answers it.
func hang(_ http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	<-r.Context().Done()
}

func dropConnection(w http.ResponseWriter, _ *http.Request) { upstream.DropConnection(w) }

// whenAnswered runs do as soon as the response head of an upstream is there.
func whenAnswered(runtime *connections.Runtime, do func()) {
	client := *runtime.Streaming
	send := client.Transport.RoundTrip
	client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		response, err := send(r)
		do()
		return response, err
	})
	runtime.Streaming = &client
}

// cutAnswer ends before the length it announced.
func cutAnswer(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", "1000")
	_, _ = io.WriteString(w, `{"id":"half-an-answer"`)
}

// serveLogged serves r with a logger in its context, as the server does, and
// returns the lines about upstream calls and everything that was logged.
func serveLogged(t *testing.T, handler http.Handler, w http.ResponseWriter, r *http.Request) ([]map[string]any, string) {
	t.Helper()
	var logged bytes.Buffer
	handler.ServeHTTP(w, r.WithContext(zerolog.New(&logged).WithContext(r.Context())))
	all := logged.String()
	var lines []map[string]any
	for scanner := bufio.NewScanner(&logged); scanner.Scan(); {
		var line map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			t.Fatal(err)
		}
		if message, _ := line["message"].(string); strings.HasPrefix(message, "upstream ") {
			lines = append(lines, line)
		}
	}
	return lines, all
}

func (f *routeFixture) changeSurface(id string, change func(*modelapi.Surface)) {
	f.t.Helper()
	record, err := f.store.Get(f.t.Context(), "tenant", "model-surface", id)
	if err != nil {
		f.t.Fatal(err)
	}
	var connection ModelConnection
	if err := json.Unmarshal(record.Spec, &connection); err != nil {
		f.t.Fatal(err)
	}
	change(&connection.Surface)
	putProviderSurface(f.t, f.store, connection)
}

// refuse points the surfaces at an address on which nothing listens.
func (f *routeFixture) refuse(surfaces ...string) {
	f.t.Helper()
	for _, id := range surfaces {
		f.changeSurface(id, func(surface *modelapi.Surface) { surface.Origin = refusingOrigin })
	}
	cfg := f.h.Runtime.Config
	cfg.Network.AllowedOrigins = append(slices.Clone(cfg.Network.AllowedOrigins), refusingOrigin)
	runtime, err := connections.New(cfg, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	f.h.Runtime = runtime
	installProviderCredentials(f.t, f.h)
}

// withTokenQuota puts both surfaces under a profile that settles by the usage of a
// complete answer. The attempt of a call that failed at the provider stays unknown.
func (f *routeFixture) withTokenQuota(store quotaplex.Store) {
	f.t.Helper()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	f.h.clock, f.h.authorizationClock = clock, clock
	alice := apUser("alice")
	alice.VerifiedEvidence = &models.IdentityEvidence{
		Issuer: apIssuer, PoolID: "people", Subject: "alice",
		IssuedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour),
		LifetimeValid: true, GroupsPresent: true, GroupsValid: true,
	}
	f.as(alice, "llm:surface:a:*", "llm:surface:b:*", "llm:model:*")
	f.h.ResolveAccess = func(context.Context, *models.WIFIdentity) (*models.ResolvedAccess, error) {
		return &models.ResolvedAccess{Identity: *alice, Scopes: f.scopes, Roles: []models.IAMRole{models.RoleAdmin}}, nil
	}
	policy := quotaplex.Policy{
		Version: quotaplex.Version, TenantID: "tenant", ID: "tokens", Revision: 1, EffectiveAt: now.Add(-time.Hour),
		Meters: map[string]quotaplex.Meter{}, Accounts: []quotaplex.Account{{ID: "corp", TenantWide: true}},
	}
	meters := map[string]string{}
	for id, unit := range map[string]string{"requests": "requests", "uncached_input_tokens": "tokens", "cached_tokens": "tokens", "output_tokens": "tokens"} {
		meters[id], policy.Meters[id] = id, quotaplex.Meter{ID: id, Unit: unit}
		policy.Budgets = append(policy.Budgets, quotaplex.BudgetRule{
			ID: id, Scope: quotaplex.Scope{Kind: "tenant"}, MeterID: id, Limit: 1_000_000,
			Period: quotaplex.Period{Kind: "fixed", Start: now.Add(-time.Hour), End: now.Add(time.Hour)},
		})
	}
	var bindings []QuotaBinding
	for _, surface := range []string{"a", "b"} {
		for _, native := range routeModels {
			bindings = append(bindings, QuotaBinding{
				ID: surface + "-" + native, TenantID: "tenant", Plane: "llmplex", ResourceID: surface, OperationID: "compat.chat-completions",
				Provider: modelapi.ProviderOpenAICompatible, Model: native, ModelVersion: native, Profile: quotaProfileOpenAI, FundingAccountID: "corp", Meters: meters,
			})
		}
	}
	host, err := NewQuotaHost(context.Background(), QuotaHostConfig{Tenants: []QuotaTenantConfig{{Policy: policy, Activate: true}}, Bindings: bindings},
		store, clock, nil, &quotaHostTestBounds{input: 100, expiry: now.Add(time.Hour)})
	if err != nil {
		f.t.Fatal(err)
	}
	f.h.Quota = host
}

const boundedHello = `{"model":"m","messages":[{"role":"user","content":"hello routing"}],"max_completion_tokens":5}`

// expose lets alice call the endpoint as the agent name, through an access point of
// the same name.
func (fx *a2aTestFixture) expose(name, endpoint string) {
	fx.t.Helper()
	alice := auth.CanonicalPrincipalID(apIssuer, "people", "alice")
	fx.putAgentConn(name, cloudagents.ProviderA2A, endpoint, &AgentConnectionACL{Owner: sharing.Owner{PrincipalID: alice}, Visibility: sharing.VisibilityTenant})
	fx.putAP(AccessPoint{
		ID: name, CallerKinds: []string{CallerUser}, Subjects: AccessPointSubjects{Principals: []string{alice}},
		Agents: []AccessPointAgent{{Name: name, ConnectionRef: name}},
	})
	fx.asUser("alice", "", nil, nil, "a2a:agent:"+name+":*")
}

// upstreamPlane reaches one upstream through an access point.
type upstreamPlane struct {
	name    string
	handler http.Handler
	path    string
	body    string // holds plantedText
	runtime *connections.Runtime
	// limitHeaders makes the calls give up on response headers after patience.
	limitHeaders func()
	// ledger attaches a usage ledger and returns its reader.
	ledger func() func() []usageledger.Record
}

const (
	plantedText  = "planted-in-the-body"
	plantedToken = "planted-in-a-header"
	plantedQuery = "planted-in-the-query"
)

func (p upstreamPlane) request() *http.Request {
	r := httptest.NewRequest(http.MethodPost, p.path+"?note="+plantedQuery, strings.NewReader(p.body))
	for name, value := range map[string]string{
		"Content-Type": "application/json", "Accept": "application/json, text/event-stream",
		"MCP-Protocol-Version": "2025-06-18", "Authorization": "Bearer " + plantedToken,
	} {
		r.Header.Set(name, value)
	}
	return r
}

// eachPlane runs the test for a model, a tool and an agent behind an access point.
// Their upstream answers with answer.
func eachPlane(t *testing.T, answer http.HandlerFunc, test func(*testing.T, upstreamPlane)) {
	t.Helper()
	for name, call := range map[string]struct{ path, body string }{
		"model": {"/ap/ide/v1/chat/completions", `{"model":"chat-model","messages":[{"role":"user","content":"` + plantedText + `"}]}`},
		"tool":  {"/ap/ide/mcp", `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"github__search","arguments":{"q":"` + plantedText + `"}}}`},
	} {
		t.Run(name, func(t *testing.T) {
			f := newAPFixture(t)
			f.upstream.Config.Handler = answer
			test(t, upstreamPlane{
				name: name, handler: f.router, path: call.path, body: call.body, runtime: f.h.Runtime,
				limitHeaders: func() { f.h.Runtime = limitHeaders(t, f.h) },
				ledger:       func() func() []usageledger.Record { return attachLedger(t, f.h) },
			})
		})
	}
	for name, method := range map[string]string{"agent": "tasks/send", "agent stream": "tasks/sendSubscribe"} {
		t.Run(name, func(t *testing.T) {
			fx := newA2ATestFixture(t, answer)
			fx.expose("helper", fx.upstream.URL)
			test(t, upstreamPlane{
				name: name, handler: fx.router, path: "/ap/helper/a2a/helper", runtime: fx.gateway.deps.Runtime,
				body:         `{"jsonrpc":"2.0","id":"1","method":"` + method + `","params":{"id":"t","message":{"role":"user","parts":[{"text":"` + plantedText + `"}]}}}`,
				limitHeaders: func() { fx.gateway.deps.Runtime = limitHeaders(t, fx.connected) },
				ledger:       func() func() []usageledger.Record { return fx.records },
			})
		})
	}
}

func (fx *a2aTestFixture) records() []usageledger.Record {
	fx.t.Helper()
	fx.connected.Ledger.Flush()
	page, err := fx.ledger.List(context.Background(), "tenant-a", usageledger.Query{Limit: usageledger.MaxLimit})
	if err != nil {
		fx.t.Fatal(err)
	}
	return page.Records
}

// onlyLine checks the one line about a failed call and that the log holds nothing
// of the request or of a credential.
func onlyLine(t *testing.T, lines []map[string]any, logged string, want map[string]any) map[string]any {
	t.Helper()
	if len(lines) != 1 {
		t.Fatalf("want one line, got %d:\n%s", len(lines), logged)
	}
	for field, value := range want {
		if got := lines[0][field]; got != value {
			t.Errorf("%s = %v, want %v", field, got, value)
		}
	}
	for _, secret := range []string{plantedText, plantedToken, plantedQuery, "http://", "operator-upstream-token", "super-secret-a2a-token-value", providerTestSecret} {
		if strings.Contains(logged, secret) {
			t.Errorf("the log holds %q:\n%s", secret, logged)
		}
	}
	return lines[0]
}

func TestUpstreamFailureLogLine(t *testing.T) {
	where := map[string]map[string]any{
		"model":        {"tenant": "tenant", "plane": "llmplex", "access_point": "ide", "resource_id": "chat", "model": "chat-model", "operation": "openai.chat-completions"},
		"tool":         {"tenant": "tenant", "plane": "mcplex", "access_point": "ide", "resource_id": "github", "operation": "tools/call"},
		"agent":        {"tenant": "tenant-a", "plane": "a2aplex", "access_point": "helper", "resource_id": "helper", "operation": "send"},
		"agent stream": {"tenant": "tenant-a", "plane": "a2aplex", "access_point": "helper", "resource_id": "helper", "operation": "send-subscribe"},
	}
	limitMS := float64(patience.Milliseconds())
	timeout := map[string]any{
		"level": "warn", "kind": "timeout", "phase": "headers", "dispatch": "unknown",
		"limit": "response_header_timeout", "limit_ms": limitMS,
	}

	// Models and tools run without a usage ledger here.
	eachPlane(t, hang, func(t *testing.T, p upstreamPlane) {
		p.limitHeaders()
		lines, logged := serveLogged(t, p.handler, httptest.NewRecorder(), p.request())
		line := onlyLine(t, lines, logged, timeout)
		onlyLine(t, lines, logged, where[p.name])
		if elapsed, _ := line["elapsed_ms"].(float64); elapsed < limitMS {
			t.Errorf("elapsed_ms = %v", line["elapsed_ms"])
		}
	})

	t.Run("quota attempt", func(t *testing.T) {
		f := newRouteFixtureWithPrimary(t, func(http.Handler) http.Handler { return http.HandlerFunc(hang) })
		f.withTokenQuota(quotaplex.NewMemoryStore())
		f.h.Runtime = limitHeaders(t, f.h)
		f.model(AccessPointModel{Name: "m", Backends: backends("a/m")})
		lines, logged := serveLogged(t, f.router, httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/ap/r/v1/chat/completions", strings.NewReader(boundedHello)))
		onlyLine(t, lines, logged, timeout)
		if attempt := onlyRecord(t, f.records()).QuotaAttemptID; attempt == "" || lines[0]["attempt_id"] != attempt {
			t.Errorf("attempt_id = %v, want %q", lines[0]["attempt_id"], attempt)
		}
	})

	t.Run("routed attempts", func(t *testing.T) {
		f := newRouteFixture(t)
		f.refuse("a", "b")
		f.model(AccessPointModel{Name: "m", Backends: backends("a/m", "b/m")})
		lines, logged := serveLogged(t, f.router, httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/ap/r/v1/chat/completions", strings.NewReader(boundedHello)))
		if len(lines) != 2 || lines[0]["resource_id"] != "a" || lines[1]["resource_id"] != "b" || lines[1]["phase"] != "connect" || lines[1]["dispatch"] != "not_sent" {
			t.Fatalf("want one line for each attempt:\n%s", logged)
		}
	})

	// The transport quotes what it could not parse, here a request sent back.
	echo := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\n"+r.Header.Get("Authorization")+string(body)+"\r\n\r\n")
	}
	eachPlane(t, echo, func(t *testing.T, p upstreamPlane) {
		lines, logged := serveLogged(t, p.handler, httptest.NewRecorder(), p.request())
		onlyLine(t, lines, logged, map[string]any{"kind": "transport", "phase": "headers", "dispatch": "unknown", "limit": nil, "limit_ms": nil})
	})
}

// The line names a limit only if that limit ended the call.
func TestNamedLimit(t *testing.T) {
	runtime, err := connections.New(connections.Config{Network: endpointpolicy.Config{
		AllowedOrigins: []string{"https://models.example"}, ConnectTimeout: 10 * time.Second, ResponseHeaderTimeout: 300 * time.Second,
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	target := upstreamTarget{limitName: "max_stream_seconds", limit: 600 * time.Second}
	open := httptest.NewRequest(http.MethodPost, "/", nil)
	over, pass := wait.Deadline(open.Context())
	pass()
	for _, test := range []struct {
		name    string
		r       *http.Request
		failure execution.UpstreamError
		limit   string
		value   time.Duration
	}{
		{"connect", open, execution.UpstreamError{Phase: execution.PhaseConnect, Elapsed: 10 * time.Second}, "connect_timeout", 10 * time.Second},
		{"tls", open, execution.UpstreamError{Phase: execution.PhaseTLS, Elapsed: 20 * time.Second}, "tls_handshake_timeout", 10 * time.Second},
		{"headers", open, execution.UpstreamError{Phase: execution.PhaseHeaders, Elapsed: 301 * time.Second}, "response_header_timeout", 300 * time.Second},
		{"the operating system gave up first", open, execution.UpstreamError{Phase: execution.PhaseHeaders, Elapsed: 130 * time.Second}, "", 0},
		{"whole call", open, execution.UpstreamError{Phase: execution.PhaseHeaders, CallLimit: true, Elapsed: 600 * time.Second}, "max_stream_seconds", 600 * time.Second},
		{"deadline of the caller", open.WithContext(over), execution.UpstreamError{Phase: execution.PhaseBody, CallLimit: true, Elapsed: 600 * time.Second}, "", 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			if limit, value := target.reached(test.r, runtime, &test.failure); limit != test.limit || value != test.value {
				t.Fatalf("%q %s, want %q %s", limit, value, test.limit, test.value)
			}
		})
	}
}

const boundedStream = `{"model":"m","stream":true,"messages":[{"role":"user","content":"hello routing"}],"max_completion_tokens":5}`

// The limit of a whole call can end a stream after its first event, when the
// status is 200 already. Caller, log and ledger still tell it from a broken
// connection.
func TestStreamOverItsTimeLimit(t *testing.T) {
	for _, quota := range []bool{false, true} {
		t.Run(fmt.Sprintf("quota %t", quota), func(t *testing.T) {
			f := newRouteFixtureWithPrimary(t, func(http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_, _ = io.Copy(io.Discard, r.Body)
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, "data: {\"id\":\"1\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial\"}}]}\n\n")
					upstream.Flush(w)
					<-r.Context().Done()
				})
			})
			f.changeSurface("a", func(surface *modelapi.Surface) {
				surface.Limits = &modelapi.SurfaceLimits{MaxStreamSeconds: modelapi.MinMaxStreamSeconds}
			})
			if quota {
				f.withTokenQuota(quotaplex.NewMemoryStore())
			}
			f.model(AccessPointModel{Name: "m", Backends: backends("a/m")})

			w := httptest.NewRecorder()
			lines, logged := serveLogged(t, f.router, w, httptest.NewRequest(http.MethodPost, "/ap/r/v1/chat/completions", strings.NewReader(boundedStream)))
			if w.Code != 200 || !strings.Contains(w.Body.String(), "partial") || !strings.Contains(w.Body.String(), "upstream_timeout") {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			onlyLine(t, lines, logged, map[string]any{
				"message": "upstream call failed", "kind": "timeout", "phase": "body", "dispatch": "responded", "provider_status": float64(200),
				"limit": "max_stream_seconds", "limit_ms": float64(1000),
			})
			if record := onlyRecord(t, f.records()); record.ErrorClass != "timeout" || outcomes(record) != "a:stream_aborted" {
				t.Fatalf("ledger class %q, attempts %s", record.ErrorClass, outcomes(record))
			}
		})
	}
}

func TestLedgerClassesForUpstreamFailures(t *testing.T) {
	for class, answer := range map[string]http.HandlerFunc{"timeout": hang, "upstream_error": dropConnection} {
		t.Run(class, func(t *testing.T) {
			eachPlane(t, answer, func(t *testing.T, p upstreamPlane) {
				p.limitHeaders()
				records := p.ledger()
				p.handler.ServeHTTP(httptest.NewRecorder(), p.request())
				if record := onlyRecord(t, records()); record.ErrorClass != class {
					t.Fatalf("ledger class %q", record.ErrorClass)
				}
			})
		})
	}

	// A stream has the status 200 before anything can go wrong with it. Class, route
	// outcome and log line are all that tell its endings apart.
	const (
		part  = `data: {"id":"1","model":"m","choices":[{"index":0,"delta":{"content":"partial"}}]}` + "\n\n"
		stop  = `data: {"id":"1","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n"
		usage = `data: {"id":"1","model":"m","choices":[],"usage":{"prompt_tokens":3,"prompt_tokens_details":{"cached_tokens":1},"completion_tokens":2,"total_tokens":5}}` + "\n\n"
		less  = `data: {"id":"1","model":"m","choices":[],"usage":{"prompt_tokens":3,"prompt_tokens_details":{"cached_tokens":1},"completion_tokens":1,"total_tokens":4}}` + "\n\n"
		done  = "data: [DONE]\n\n"
	)
	type ending struct{ class, outcome, kind string }
	complete := ending{"", routing.OutcomeOK, ""}
	for _, test := range []struct {
		name        string
		rest        string // of the stream, after part
		drop        bool   // the connection, at the end
		quota, open ending
	}{
		{name: "complete", rest: stop + usage + done, quota: complete, open: complete},
		{name: "without usage", rest: stop + done,
			quota: ending{"usage_missing", routing.OutcomeOK, "usage_missing"}, open: ending{"usage_missing", routing.OutcomeOK, ""}},
		{name: "events after the end", rest: stop + usage + done + part,
			quota: ending{"stream_aborted", routing.OutcomeOK, "unacknowledged"}, open: ending{"stream_aborted", routing.OutcomeOK, ""}},
		// The lease refuses this one itself. Its code is the class, and that is enough.
		{name: "usage that falls", rest: stop + usage + less + done,
			quota: ending{"quota_usage_regressed", routing.OutcomeOK, ""}, open: complete},
		{name: "early end", // which a server that nobody meters may mean as its end
			quota: ending{"stream_aborted", routing.OutcomeStreamAborted, "incomplete"}, open: ending{"stream_aborted", routing.OutcomeOK, ""}},
		{name: "connection lost", drop: true,
			quota: ending{"stream_aborted", routing.OutcomeStreamAborted, "incomplete"}, open: ending{"stream_aborted", routing.OutcomeStreamAborted, "incomplete"}},
		{name: "provider error", rest: `data: {"error":{"code":"overloaded","message":"` + plantedText + `"}}` + "\n\n",
			quota: ending{"upstream_error", routing.OutcomeStreamAborted, "provider_error"}, open: ending{"upstream_error", routing.OutcomeStreamAborted, "provider_error"}},
	} {
		for lease, want := range map[string]ending{"quota": test.quota, "no quota": test.open} {
			t.Run("stream, "+test.name+", "+lease, func(t *testing.T) {
				f := newRouteFixtureWithPrimary(t, func(http.Handler) http.Handler {
					return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						_, _ = io.Copy(io.Discard, r.Body)
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = io.WriteString(w, part+test.rest)
						upstream.Flush(w)
						if test.drop {
							upstream.DropConnection(w)
						}
					})
				})
				if lease == "quota" {
					f.withTokenQuota(quotaplex.NewMemoryStore())
				}
				f.model(AccessPointModel{Name: "m", Backends: backends("a/m")})

				w := httptest.NewRecorder()
				lines, logged := serveLogged(t, f.router, w, httptest.NewRequest(http.MethodPost, "/ap/r/v1/chat/completions", strings.NewReader(boundedStream)))
				if w.Code != 200 || !strings.Contains(w.Body.String(), "partial") {
					t.Fatalf("%d %s", w.Code, w.Body)
				}
				record := onlyRecord(t, f.records())
				if record.ErrorClass != want.class || (record.Status == usageledger.StatusOK) != (want.class == "") || outcomes(record) != "a:"+want.outcome {
					t.Errorf("ledger: %s %q, attempts %s", record.Status, record.ErrorClass, outcomes(record))
				}
				if want.kind == "" {
					if len(lines) != 0 {
						t.Errorf("logged %s", logged)
					}
					return
				}
				message := "upstream call failed"
				if want.kind == "usage_missing" {
					message = "upstream usage missing"
				}
				line := onlyLine(t, lines, logged, map[string]any{"level": "warn", "message": message, "kind": want.kind, "provider_status": float64(200)})
				if attempt, _ := line["attempt_id"].(string); attempt != record.QuotaAttemptID || (attempt == "") != (lease == "no quota") {
					t.Errorf("attempt_id %q, ledger %q", attempt, record.QuotaAttemptID)
				}
			})
		}
	}
}

// A caller that has left ended the call itself: it gets no answer, and neither the
// log nor the ledger blames the upstream.
func TestGoneCallerIsNoUpstreamFailure(t *testing.T) {
	for when, answered := range map[string]bool{"before the answer": false, "during the answer": true} {
		t.Run(when, func(t *testing.T) {
			var leave context.CancelFunc
			eachPlane(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				if answered {
					w.Header().Set("Content-Type", "application/json")
					w.(http.Flusher).Flush()
				} else {
					leave()
				}
				<-r.Context().Done()
			}, func(t *testing.T, p upstreamPlane) {
				records := p.ledger()
				r := p.request()
				ctx, cancel := context.WithCancel(r.Context())
				defer cancel()
				leave = cancel
				whenAnswered(p.runtime, cancel)
				w := httptest.NewRecorder()
				lines, logged := serveLogged(t, p.handler, w, r.WithContext(ctx))
				if w.Body.Len() != 0 || len(lines) != 0 {
					t.Fatalf("%d %s\n%s", w.Code, w.Body, logged)
				}
				if record := onlyRecord(t, records()); record.Status != usageledger.StatusUnknown || record.ErrorClass != "client_disconnected" || record.HTTPStatus != 0 {
					t.Fatalf("ledger: %s %q, HTTP status %d", record.Status, record.ErrorClass, record.HTTPStatus)
				}
			})
		})
	}
}

// Code, message and X-Should-Retry reach a client in the shape of its own protocol.
func TestUpstreamErrorBodiesPerWire(t *testing.T) {
	const mayRun = "can run and be billed twice"
	failures := []struct {
		name    string
		arrange func(*testing.T, *apFixture)
		status  int
		code    string
		retry   string
		message string
		google  string // google.rpc status
	}{
		{"no response headers", func(t *testing.T, f *apFixture) {
			f.upstream.Config.Handler = http.HandlerFunc(hang)
			f.h.Runtime = limitHeaders(t, f.h)
		}, 504, "UPSTREAM_TIMEOUT", "false", mayRun, "DEADLINE_EXCEEDED"},
		{"connection lost", func(_ *testing.T, f *apFixture) {
			f.upstream.Config.Handler = http.HandlerFunc(dropConnection)
		}, 502, "UPSTREAM_UNAVAILABLE", "false", mayRun, "INTERNAL"},
		{"no connection", func(_ *testing.T, f *apFixture) {
			f.upstream.Close()
		}, 502, "UPSTREAM_UNAVAILABLE", "true", "the request was not sent", "INTERNAL"},
	}
	type object = map[string]any
	for _, failure := range failures {
		t.Run(failure.name, func(t *testing.T) {
			f := newAPFixture(t)
			addProviderAccessPointSurfaces(t, f)
			failure.arrange(t, f)
			for _, wire := range []struct {
				name, path, body string
				want             func(message any) object
			}{
				{"openai", "/ap/prov/v1/chat/completions", `{"model":"chat-model","messages":[{"role":"user","content":"x"}]}`, func(message any) object {
					return object{"error": object{"message": message, "type": "server_error", "param": nil, "code": strings.ToLower(failure.code)}}
				}},
				{"anthropic", "/ap/prov/v1/messages", `{"model":"claude","max_tokens":5,"messages":[{"role":"user","content":"x"}]}`, func(message any) object {
					return object{"type": "error", "error": object{"type": "api_error", "message": message, "code": strings.ToLower(failure.code)}}
				}},
				{"gemini", "/ap/prov/v1beta/models/gemini-pro:generateContent", `{"contents":[{"role":"user","parts":[{"text":"x"}]}]}`, func(message any) object {
					return object{"error": object{"code": float64(failure.status), "message": message, "status": failure.google, "details": []any{object{
						"@type": "type.googleapis.com/google.rpc.ErrorInfo", "reason": failure.code, "domain": "aiplex", "metadata": object{"retryable": failure.retry},
					}}}}
				}},
				{"bedrock", "/ap/prov/model/claude-bedrock/converse", `{"messages":[{"role":"user","content":[{"text":"x"}]}]}`, func(message any) object {
					return object{"message": message, "code": strings.ToLower(failure.code)}
				}},
			} {
				t.Run(wire.name, func(t *testing.T) {
					w := f.do(http.MethodPost, wire.path, wire.body, "Content-Type", "application/json")
					if w.Code != failure.status || w.Header().Get("X-Aiplex-Error-Code") != failure.code || w.Header().Get("X-Should-Retry") != failure.retry || w.Header().Get("Retry-After") != "" {
						t.Fatalf("%d %v %s", w.Code, w.Header(), w.Body)
					}
					got := decodeJSON(t, w)
					message, ok := got["message"]
					if !ok {
						message = got["error"].(object)["message"]
					}
					if !strings.Contains(message.(string), failure.message) {
						t.Errorf("message %q does not say that %s", message, failure.message)
					}
					if !reflect.DeepEqual(got, wire.want(message)) {
						t.Errorf("body %s", w.Body)
					}
				})
			}
		})
	}
}

// A Google client reads from the body what X-Should-Retry says, whoever refused.
func TestGoogleBodySaysWhetherToRetry(t *testing.T) {
	w := httptest.NewRecorder()
	wire := &nativeErrorWriter{ResponseWriter: w, protocol: WireGenAI}
	wire.Header().Set("X-Should-Retry", "false")
	errorcode.Refuse(wire, http.StatusServiceUnavailable, "QUOTA_UNKNOWN_UNACKNOWLEDGED", "unknown usage could not be persisted")
	wire.finish()
	details, _ := decodeJSON(t, w)["error"].(map[string]any)["details"].([]any)
	if len(details) != 1 || !reflect.DeepEqual(details[0].(map[string]any)["metadata"], map[string]any{"retryable": "false"}) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

// Under quota the attempt of a failed call stays unknown and keeps its hold. The
// caller gets the failure and not that, the ledger names the failure, and the
// router counts it. The same holds if not even the unknown state can be recorded.
func TestFailedCallUnderQuota(t *testing.T) {
	answer := func(status int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			upstream.WriteJSON(w, status, map[string]any{"error": map[string]any{"message": "the provider's own words"}})
		}
	}
	for _, test := range []struct {
		name     string
		provider http.HandlerFunc
		status   int
		code     string
		class    string
		outcome  string
		answered int // the provider's status
	}{
		{"no response headers", hang, 504, "UPSTREAM_TIMEOUT", "timeout", routing.OutcomeTransportError, 0},
		{"connection lost", dropConnection, 502, "UPSTREAM_UNAVAILABLE", "upstream_error", routing.OutcomeTransportError, 0},
		{"answer cut", cutAnswer, 502, "UPSTREAM_RESPONSE_INCOMPLETE", "upstream_error", routing.OutcomeStreamAborted, 200},
		{"provider 500", answer(500), 500, "", "server_error", routing.OutcomeServerError, 500},
		{"provider 503", answer(503), 503, "", "unavailable", routing.OutcomeUnavailable, 503},
		{"provider 504", answer(504), 504, "", "timeout", routing.OutcomeGatewayTimeout, 504},
	} {
		for _, settlement := range []string{"unknown", "failed"} {
			t.Run(test.name+", settlement "+settlement, func(t *testing.T) {
				store := &busyQuotaStore{Store: quotaplex.NewMemoryStore()}
				f := newRouteFixtureWithPrimary(t, func(http.Handler) http.Handler {
					return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						store.busy.Store(settlement == "failed")
						test.provider(w, r)
					})
				})
				f.withTokenQuota(store)
				f.h.Runtime = limitHeaders(t, f.h)
				f.model(AccessPointModel{Name: "m", Backends: backends("a/m"), Routing: &routing.Routing{Breaker: &routing.Breaker{FailureThreshold: 1, OpenMS: 60_000}}})
				failures := LeaseFinishFailures()

				w := f.chat(boundedHello)
				if w.Code != test.status || w.Header().Get("X-Aiplex-Error-Code") != test.code {
					t.Fatalf("%d %v %s", w.Code, w.Header(), w.Body)
				}
				if own := strings.Contains(w.Body.String(), "the provider's own words"); own != (test.code == "") {
					t.Fatalf("body %s", w.Body)
				}
				record := onlyRecord(t, f.records())
				if record.ErrorClass != test.class || outcomes(record) != "a:"+test.outcome || record.Attempts[0].UpstreamStatus != test.answered {
					t.Fatalf("ledger class %q, attempts %+v", record.ErrorClass, record.Attempts)
				}
				if breaker := f.h.Breakers.State(routing.BreakerKey("tenant", "r", "m", backends("a/m")[0])); breaker.State != routing.StateOpen {
					t.Fatalf("breaker %+v", breaker)
				}
				want := failures
				if settlement == "failed" {
					want++
				}
				if got := LeaseFinishFailures(); got != want {
					t.Fatalf("%d settlements counted as failed, want %d", got-failures, want-failures)
				}
			})
		}
	}
}

func TestProviderErrorUnderQuotaFallsOver(t *testing.T) {
	const answer = `{"id":"1","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":3,"total_tokens":10,"prompt_tokens_details":{"cached_tokens":2}}}`
	f := newRouteFixtureWithPrimary(t, func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, answer)
		})
	})
	f.withTokenQuota(quotaplex.NewMemoryStore())
	f.model(AccessPointModel{Name: "m", Backends: backends("b/m-fault-s500", "a/m"), Routing: &routing.Routing{Fallback: &routing.Fallback{On: []string{"server_error"}}}})
	if w := f.chat(boundedHello); w.Code != 200 || w.Body.String() != answer {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if got := outcomes(onlyRecord(t, f.records())); got != "b:server_error,a:ok" {
		t.Fatalf("attempts %s", got)
	}
}

// The caller of a session is upgraded before the provider is dialed, and sees only that
// the session closes. Log, ledger and breaker say what the provider did.
func TestRefusedSession(t *testing.T) {
	for _, test := range []struct {
		name     string
		provider http.HandlerFunc
		line     map[string]any
		outcome  string
		breaker  string
	}{
		{"no connection", nil, map[string]any{"kind": "transport", "phase": "connect", "dispatch": "not_sent"}, routing.OutcomeConnectError, routing.StateOpen},
		{"connection lost", dropConnection, map[string]any{"kind": "transport", "phase": "headers", "dispatch": "unknown"}, routing.OutcomeTransportError, routing.StateOpen},
		{"503", func(w http.ResponseWriter, _ *http.Request) { http.Error(w, plantedText, 503) },
			map[string]any{"kind": "provider_error", "provider_status": 503.0}, routing.OutcomeUnavailable, routing.StateOpen},
		{"403", func(w http.ResponseWriter, _ *http.Request) { http.Error(w, plantedText, 403) },
			map[string]any{"kind": "provider_error", "provider_status": 403.0}, routing.OutcomeUpstreamError, routing.StateClosed},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newAPFixture(t)
			if test.provider == nil {
				f.upstream.URL = refusingOrigin
			} else {
				f.upstream.Config.Handler = test.provider
			}
			addProviderAccessPointSurfaces(t, f)
			records := attachLedger(t, f.h)
			backend := routing.Backend{SurfaceRef: "realtime", NativeModel: "fixture-rt"}
			f.put(AccessPointKind, "routed", AccessPoint{ID: "routed", CallerKinds: []string{CallerUser}, Models: []AccessPointModel{{
				Name: "voice", Backends: []routing.Backend{backend}, Routing: &routing.Routing{Breaker: &routing.Breaker{FailureThreshold: 1}},
			}}})
			var lines []map[string]any
			var logged string
			ended := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(ended)
				lines, logged = serveLogged(t, f.router, w, r)
			}))
			defer server.Close()

			session, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/ap/routed/v1/realtime?model=voice", nil)
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			if _, _, err := session.ReadMessage(); !websocket.IsCloseError(err, websocket.CloseTryAgainLater) {
				t.Fatalf("the session ended with %v", err)
			}
			<-ended
			onlyLine(t, lines, logged, test.line)
			status, _ := test.line["provider_status"].(float64)
			record := onlyRecord(t, records())
			if record.ErrorClass != "upstream_error" || record.ProviderStatus != int(status) || record.NotSent != (test.line["dispatch"] == "not_sent") || outcomes(record) != "realtime:"+test.outcome || record.Attempts[0].UpstreamStatus != int(status) {
				t.Fatalf("ledger: %q, provider status %d, not sent %t, attempts %+v", record.ErrorClass, record.ProviderStatus, record.NotSent, record.Attempts)
			}
			if breaker := f.h.Breakers.State(routing.BreakerKey("tenant", "routed", "voice", backend)); breaker.State != test.breaker {
				t.Fatalf("breaker %+v", breaker)
			}
		})
	}
}

// The status of a refusal decides about the next attempt, whether or not its text
// arrives.
func TestCutProviderErrorFallsOver(t *testing.T) {
	for status, outcome := range map[int]string{
		http.StatusTooManyRequests: routing.OutcomeRateLimited, http.StatusServiceUnavailable: routing.OutcomeUnavailable, 529: routing.OutcomeOverloaded,
	} {
		for _, quota := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d, quota %t", status, quota), func(t *testing.T) {
				f := newRouteFixtureWithPrimary(t, func(http.Handler) http.Handler {
					return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set("Content-Type", "application/json")
						w.Header().Set("Content-Length", "1000")
						w.Header().Set("Retry-After", "7")
						w.WriteHeader(status)
						_, _ = io.WriteString(w, `{"error":{"message":"slow`)
					})
				})
				if quota {
					f.withTokenQuota(quotaplex.NewMemoryStore())
				}
				f.model(AccessPointModel{Name: "m", Backends: backends("a/m", "b/m")})
				if w := f.chat(boundedHello); w.Code != 200 || !strings.Contains(w.Body.String(), "[b] Hello") {
					t.Fatalf("%d %s", w.Code, w.Body)
				}
				if got := outcomes(onlyRecord(t, f.records())); got != "a:"+outcome+",b:ok" {
					t.Fatalf("attempts %s", got)
				}

				f.model(AccessPointModel{Name: "m", Backends: backends("a/m")})
				w := f.chat(boundedHello)
				if w.Code != status || w.Header().Get("Retry-After") != "7" || w.Header().Get("X-Aiplex-Error-Code") != "" || w.Body.String() != `{"error":{"message":"slow` {
					t.Fatalf("%d %v %s", w.Code, w.Header(), w.Body)
				}
			})
		}
	}
}

// Whether the request was sent is said about the call and not about its last attempt.
func TestNotSentCountsAllAttempts(t *testing.T) {
	for _, test := range []struct {
		name     string
		backends []routing.Backend
		notSent  bool
		message  string
		attempts string
	}{
		{"no connection", backends("a/m", "b/m"), true, "the request was not sent", "a:connect_error,b:connect_error"},
		{"an earlier attempt was answered", backends("b/m-fault-s503", "a/m"), false, "can run and be billed twice", "b:unavailable,a:connect_error"},
	} {
		for _, quota := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, quota %t", test.name, quota), func(t *testing.T) {
				f := newRouteFixture(t)
				if quota {
					f.withTokenQuota(quotaplex.NewMemoryStore())
				}
				f.refuse("a")
				if test.notSent {
					f.refuse("b")
				}
				f.model(AccessPointModel{Name: "m", Backends: test.backends})
				w := f.chat(boundedHello)
				if w.Code != 502 || w.Header().Get("X-Aiplex-Error-Code") != "UPSTREAM_UNAVAILABLE" || w.Header().Get("X-Should-Retry") != strconv.FormatBool(test.notSent) || !strings.Contains(w.Body.String(), test.message) {
					t.Fatalf("%d %v %s", w.Code, w.Header(), w.Body)
				}
				record := onlyRecord(t, f.records())
				if record.NotSent != test.notSent || outcomes(record) != test.attempts {
					t.Fatalf("ledger: not sent %t, attempts %s", record.NotSent, outcomes(record))
				}
				if !quota {
					return
				}
				// The hold of the attempt that got no connection is released all the same.
				info, err := f.h.Quota.Engines()["tenant"].GetAttempt(t.Context(), "tenant", w.Header().Get("X-Aiplex-Attempt-ID"))
				if err != nil || info.Decision.State != "settled" || info.Actual["requests"] != 0 {
					t.Fatalf("%+v %+v %v", info.Decision, info.Actual, err)
				}
			})
		}
	}
}

// The provider has answered completely and only its usage is missing, or a figure of it.
// The caller gets the answer once the attempt is recorded as unknown, and the hold stays.
func TestCompleteAnswerWithoutUsage(t *testing.T) {
	const (
		unary  = `{"model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"the answer"},"finish_reason":"stop"}]%s}`
		stream = `data: {"model":"m","choices":[{"index":0,"delta":{"content":"the answer"},"finish_reason":"stop"}]%s}` + "\n\ndata: [DONE]\n\n"
		part   = `,"usage":{"prompt_tokens":7,"completion_tokens":3,"total_tokens":10}` // what of it was cached is not said
	)
	for _, test := range []struct {
		name, request, media, answer, usage string
		recorded                            bool // the unknown state
		status                              int
		class                               string
	}{
		{"unary", boundedHello, "application/json", unary, "", true, 200, "usage_missing"},
		{"stream", boundedStream, "text/event-stream", stream, "", true, 200, "usage_missing"},
		{"unary, a figure missing", boundedHello, "application/json", unary, part, true, 200, "usage_missing"},
		{"stream, a figure missing", boundedStream, "text/event-stream", stream, part, true, 200, "usage_missing"},
		{"unary, not recorded", boundedHello, "application/json", unary, "", false, 503, "quota_unknown_unacknowledged"},
		{"stream, not recorded", boundedStream, "text/event-stream", stream, "", false, 503, "quota_unknown_unacknowledged"},
	} {
		t.Run(test.name, func(t *testing.T) {
			answer := fmt.Sprintf(test.answer, test.usage)
			store := &busyQuotaStore{Store: quotaplex.NewMemoryStore()}
			f := newRouteFixtureWithPrimary(t, func(http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					store.busy.Store(!test.recorded)
					w.Header().Set("Content-Type", test.media)
					_, _ = io.WriteString(w, answer)
				})
			})
			f.withTokenQuota(store)
			f.model(AccessPointModel{Name: "m", Backends: backends("a/m")})
			failures := LeaseFinishFailures()

			w := httptest.NewRecorder()
			lines, logged := serveLogged(t, f.router, w, httptest.NewRequest(http.MethodPost, "/ap/r/v1/chat/completions", strings.NewReader(test.request)))
			if w.Code != test.status || (w.Body.String() == answer) != test.recorded {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			record := onlyRecord(t, f.records())
			if record.Status == usageledger.StatusOK || record.ErrorClass != test.class || record.Cost.Basis != usageledger.UnknownCost().Basis {
				t.Fatalf("ledger: %s %q, cost %+v", record.Status, record.ErrorClass, record.Cost)
			}
			if test.usage == "" && record.Usage != nil {
				t.Fatalf("invented usage %+v", record.Usage)
			}
			if test.usage != "" && (record.UsageBound != usageledger.UsageLowerBound || *record.Usage.InputTokens != 7 || record.Usage.CacheReadTokens != nil) {
				t.Fatalf("usage %+v, bound %q", record.Usage, record.UsageBound)
			}
			if !test.recorded {
				if w.Header().Get("X-Aiplex-Error-Code") != "QUOTA_UNKNOWN_UNACKNOWLEDGED" || w.Header().Get("X-Should-Retry") != "false" || LeaseFinishFailures() != failures+1 {
					t.Fatalf("%v, %d settlements counted as failed", w.Header(), LeaseFinishFailures()-failures)
				}
				return
			}
			onlyLine(t, lines, logged, map[string]any{
				"level": "warn", "message": "upstream usage missing", "kind": "usage_missing", "attempt_id": record.QuotaAttemptID,
				"resource_id": "a", "provider_status": float64(200),
			})
			if outcomes(record) != "a:ok" || LeaseFinishFailures() != failures {
				t.Fatalf("attempts %s, %d settlements counted as failed", outcomes(record), LeaseFinishFailures()-failures)
			}
			engine := f.h.Quota.Engines()["tenant"]
			info, err := engine.GetAttempt(t.Context(), "tenant", record.QuotaAttemptID)
			if err != nil || info.Decision.State != "unknown" {
				t.Fatalf("%+v %v", info.Decision, err)
			}
			for _, budget := range info.Plan.Budgets {
				if balance, err := engine.BudgetBalance(t.Context(), "tenant", budget.Key); err != nil || balance.Held <= 0 || balance.Consumed != 0 {
					t.Fatalf("the hold did not stay: %+v %v", balance, err)
				}
			}
		})
	}
}

// The answer of a native agent is relayed as it arrives. Until its first byte a call
// that breaks still gets a status, after it the caller keeps what it has.
func TestNativeAgentAnswerThatBreaks(t *testing.T) {
	for _, test := range []struct {
		name   string
		agent  http.HandlerFunc
		status int
		body   string
		class  string
	}{
		{"complete", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "whole") }, 200, "whole", ""},
		{"complete without a body", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusAccepted) }, 202, "", ""},
		{"cut before the first byte", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "1000")
			upstream.Flush(w)
			upstream.DropConnection(w)
		}, 502, "upstream response ended early", "upstream_error"},
		{"cut after it", halfAnswer("application/json"), 200, `{"output":"half`, "stream_aborted"},
	} {
		t.Run(test.name, func(t *testing.T) {
			env := newSharingTrustEnv(t)
			seedNativeAgentConnection(t, env, "helper")
			env.mockAgent.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Retry-After", "7")
				test.agent(w, r)
			})
			env.asUser("alice", nil, nil, "a2a:agent:helper:query")
			w := httptest.NewRecorder()
			lines, logged := serveLogged(t, env.router, w, httptest.NewRequest(http.MethodPost, "/api/v1/a2a/connections/helper/invoke", strings.NewReader(`{"operation":"query","payload":{"class_method":"query","input":{}}}`)))
			if w.Code != test.status || (test.status != 502 && w.Body.String() != test.body) || !strings.Contains(w.Body.String(), test.body) {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			// The agent's headers come with its status, and not with ours.
			if (w.Header().Get("Retry-After") == "7") != (test.status != 502) {
				t.Fatalf("%d %v", w.Code, w.Header())
			}
			if test.status == 502 && (!strings.Contains(w.Body.String(), `"INVOCATION_FAILED"`) || w.Header().Get("X-Should-Retry") != "false") {
				t.Fatalf("%v %s", w.Header(), w.Body)
			}
			env.h.Ledger.Flush()
			page, err := env.ledger.List(t.Context(), "tenant-a", usageledger.Query{Limit: 10})
			if err != nil {
				t.Fatal(err)
			}
			if record := onlyRecord(t, page.Records); record.ErrorClass != test.class || (record.Status == usageledger.StatusOK) != (test.class == "") {
				t.Fatalf("ledger: %s %q", record.Status, record.ErrorClass)
			}
			if test.class == "" {
				if len(lines) != 0 {
					t.Fatalf("logged %s", logged)
				}
				return
			}
			onlyLine(t, lines, logged, map[string]any{
				"message": "upstream call failed", "plane": "a2aplex", "resource_id": "helper", "operation": "query",
				"kind": "incomplete", "phase": "body", "provider_status": float64(200),
			})
		})
	}
}

// A failed agent call does not tell its caller where the agent is, and a word in the
// address decides nothing about access.
func TestA2AErrorHasNoURL(t *testing.T) {
	const path = "/access-denied"
	event := func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"id\":\"1\",\"result\":{\"id\":\"t\",\"status\":{\"state\":\"working\"}}}\n\n")
		upstream.Flush(w)
	}
	answer := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }
	}
	failSettlement := func(fx *a2aTestFixture) {
		lease := stubFailingLease{err: &execution.StatusError{Status: 503, Code: "QUOTA_USAGE_UNACKNOWLEDGED"}}
		fx.gateway.deps.ExecutionPreparer = func(http.ResponseWriter, *http.Request, resources.Record, cloudagents.Connection) cloudagents.ExecutionPreparer {
			return cloudagents.ExecutionPreparerFunc(func(context.Context, cloudagents.ExecutionRequest) (execution.Lease, error) { return lease, nil })
		}
	}
	for _, test := range []struct {
		name    string
		method  string
		agent   http.HandlerFunc
		arrange func(*a2aTestFixture)
		status  int
		code    string
		retry   string
		class   string
	}{
		{"no connection", "tasks/send", nil, func(fx *a2aTestFixture) { fx.upstream.Close() }, 502, "AGENT_INVOKE_FAILED", "true", "upstream_error"},
		{"connection lost", "tasks/send", dropConnection, nil, 502, "AGENT_INVOKE_FAILED", "false", "upstream_error"},
		{"no response headers", "tasks/send", hang, func(fx *a2aTestFixture) { fx.gateway.deps.Runtime = limitHeaders(t, fx.connected) }, 504, "UPSTREAM_TIMEOUT", "false", "timeout"},
		{"answer cut", "tasks/send", cutAnswer, nil, 502, "A2A_UPSTREAM_READ_ERROR", "false", "upstream_error"},
		{"stream cut", "tasks/sendSubscribe", func(w http.ResponseWriter, r *http.Request) {
			event(w)
			upstream.DropConnection(w)
		}, nil, 502, "A2A_STREAM_INVALID", "false", "upstream_error"},
		{"stream over its time limit", "tasks/sendSubscribe", func(w http.ResponseWriter, r *http.Request) {
			event(w)
			<-r.Context().Done()
		}, func(fx *a2aTestFixture) { fx.gateway.deps.MaxStreamDuration = 40 * time.Millisecond }, 504, "UPSTREAM_TIMEOUT", "false", "timeout"},
		{"no token", "tasks/send", nil, func(fx *a2aTestFixture) {
			fx.gateway.deps.Token = func(context.Context, string, string) (string, error) {
				return "", &url.Error{Op: "Post", URL: fx.upstream.URL + path, Err: errors.New("access denied")}
			}
		}, 502, "AGENT_INVOKE_FAILED", "", "invocation_failed"},
		{"answer is no JSON", "tasks/send", answer("done"), nil, 502, "A2A_INVALID_RESPONSE", "false", "a2a_invalid_json"},
		{"redirect", "tasks/send", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusTemporaryRedirect)
			_, _ = io.WriteString(w, "{}")
		}, nil, 502, "UPSTREAM_A2A_ERROR", "", "upstream_http_307"},
		{"answer too large", "tasks/send", answer(strings.Repeat(" ", a2aprotocol.MaxRequestBytes+1)), nil, 502, "A2A_RESPONSE_TOO_LARGE", "false", "a2a_response_too_large"},
		{"stream without an end", "tasks/sendSubscribe", func(w http.ResponseWriter, _ *http.Request) { event(w) }, nil, 502, "A2A_STREAM_INVALID", "false", "a2a_stream_invalid"},
		{"answer not settled", "tasks/send", answer("{}"), failSettlement, 503, "QUOTA_USAGE_UNACKNOWLEDGED", "false", "quota_usage_unacknowledged"},
		{"stream not settled", "tasks/sendSubscribe", func(w http.ResponseWriter, _ *http.Request) {
			event(w)
			_, _ = io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"id\":\"1\",\"result\":{\"id\":\"t\",\"status\":{\"state\":\"completed\"},\"final\":true}}\n\n")
		}, failSettlement, 503, "QUOTA_USAGE_UNACKNOWLEDGED", "false", "quota_usage_unacknowledged"},
		{"agent error not settled", "tasks/send", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }, failSettlement, 502, "UPSTREAM_A2A_ERROR", "", "upstream_http_500"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fx := newA2ATestFixture(t, test.agent)
			fx.expose("helper", fx.upstream.URL+path)
			if test.arrange != nil {
				test.arrange(fx)
			}
			w := fx.do(http.MethodPost, "/ap/helper/a2a/helper", `{"jsonrpc":"2.0","id":"1","method":"`+test.method+`","params":{"id":"t","message":{"role":"user","parts":[{"text":"hi"}]}}}`)
			if w.Code != test.status || w.Header().Get("X-Aiplex-Error-Code") != test.code || w.Header().Get("X-Should-Retry") != test.retry || !strings.Contains(w.Body.String(), `"`+test.code+`"`) {
				t.Fatalf("%d %v %s", w.Code, w.Header(), w.Body)
			}
			for _, address := range []string{"http", "127.0.0.1", path} {
				if strings.Contains(w.Body.String(), address) {
					t.Errorf("the answer holds %q: %s", address, w.Body)
				}
			}
			if record := onlyRecord(t, fx.records()); record.ErrorClass != test.class {
				t.Errorf("ledger class %q", record.ErrorClass)
			}
		})
	}
}

const readResource = `{"jsonrpc":"2.0","id":"rpc","method":"resources/read","params":{"uri":"file:///readme.md"}}`

// read calls a primitive. Its answer carries no attempt id, so that comes from the
// ledger.
func (f *toolUsageFixture) read(t *testing.T) (*httptest.ResponseRecorder, usageledger.Record, quotaplex.AttemptInfo) {
	t.Helper()
	r := f.request("read")
	r.Body = io.NopCloser(strings.NewReader(readResource))
	r.ContentLength = int64(len(readResource))
	w := httptest.NewRecorder()
	f.h.NativeTool(w, r)
	record := onlyRecord(t, f.records())
	if f.h.Quota == nil {
		return w, record, quotaplex.AttemptInfo{}
	}
	info, err := f.quota.Engines()["tenant"].GetAttempt(t.Context(), "tenant", record.QuotaAttemptID)
	if err != nil {
		t.Fatal(err, w.Code, w.Body.String())
	}
	return w, record, info
}

// A primitive settles by what the tool server did, not by the status that AIPlex
// answers with.
func TestPrimitiveNotSentReleasesHold(t *testing.T) {
	failures := LeaseFinishFailures()
	f := newToolUsageFixture(t, toolUsageOptions{primitive: true, endpoint: refusingOrigin + "/mcp"})
	w, record, info := f.read(t)
	if w.Code != 502 || w.Header().Get("X-Aiplex-Error-Code") != "UPSTREAM_UNAVAILABLE" || w.Header().Get("X-Should-Retry") != "true" {
		t.Fatalf("%d %v %s", w.Code, w.Header(), w.Body.String())
	}
	if info.Decision.State != "settled" || info.Actual["requests"] != 0 || info.Actual["calls"] != 0 {
		t.Fatalf("a request that was not sent must cost nothing: %+v %+v", info.Decision, info.Actual)
	}
	if !record.NotSent || record.ErrorClass != "upstream_error" {
		t.Fatalf("%+v", record)
	}

	f = newToolUsageFixture(t, toolUsageOptions{primitive: true, handler: func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":"failure"}`, http.StatusInternalServerError)
	}})
	w, _, info = f.read(t)
	if w.Code != 502 || info.Decision.State != "unknown" || info.UnknownReason != quotaplex.UnknownProviderEnded {
		t.Fatalf("the tool server may have worked: %d %+v %q", w.Code, info.Decision, info.UnknownReason)
	}
	if got := LeaseFinishFailures(); got != failures {
		t.Fatalf("%d settlements counted as failed", got-failures)
	}
}

func TestPrimitiveUsageIsRecordedOnce(t *testing.T) {
	const answer = `{"jsonrpc":"2.0","id":"rpc","result":{"contents":[]}}`
	for _, quota := range []bool{false, true} {
		f := newToolUsageFixture(t, toolUsageOptions{primitive: true, handler: func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, answer)
		}})
		if !quota {
			f.h.Quota = nil
		}
		w, record, info := f.read(t)
		if w.Code != 200 || quota && (info.Decision.State != "settled" || info.Actual["requests"] != 1) {
			t.Fatalf("%d %s %+v %+v", w.Code, w.Body.String(), info.Decision, info.Actual)
		}
		if v := record.Usage.UnitCounter(usageledger.CounterToolResponseBytes); v == nil || *v != int64(len(answer)) {
			t.Fatalf("quota %t, ledger bytes: %+v", quota, record.Usage)
		}
	}
}
