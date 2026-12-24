package apiserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/internal/registry/sqlstore"
	"github.com/vamsiramakrishnan/aiplex/internal/testutil/wait"
	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
)

type syncLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type drainHarness struct {
	baseURL         string
	cancel          context.CancelFunc
	forceClose      chan struct{}
	done            chan error
	upstreamEntered chan struct{}
	release         func()
	upstreamCalls   *atomic.Int32
	client          *http.Client
	cleanup         func()
}

func (h *drainHarness) postAuthed(path, body string) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodPost, h.baseURL+path, strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer verified-caller")
	return h.client.Do(req)
}

func startDrainHarness(t *testing.T, drainTimeout time.Duration) *drainHarness {
	t.Helper()

	upstreamEntered := make(chan struct{})
	releaseUpstream := make(chan struct{})
	var enteredOnce sync.Once
	var upstreamCalls atomic.Int32

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		enteredOnce.Do(func() { close(upstreamEntered) })
		select {
		case <-releaseUpstream:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-drain","object":"chat.completion","model":"mock-gpt","choices":[{"index":0,"message":{"role":"assistant","content":"drained-ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`)
	}))

	t.Setenv("DRAIN_TEST_UPSTREAM_TOKEN", "upstream-secret")
	connPath := filepath.Join(t.TempDir(), "connections.json")
	connJSON := fmt.Sprintf(`{"network":{"allowed_origins":[%q],"allow_loopback":true},"identities":[{"id":"mock-id","tenant_id":"default","type":"bearer-env","token_env":"DRAIN_TEST_UPSTREAM_TOKEN","allowed_origins":[%q]}]}`,
		upstream.URL, upstream.URL)
	if err := os.WriteFile(connPath, []byte(connJSON), 0o600); err != nil {
		upstream.Close()
		t.Fatalf("write connections.json: %v", err)
	}

	memStore := registry.NewMemoryStore()
	if err := memStore.PutRoleBinding(context.Background(), &models.RoleBinding{
		ID:     "drain-caller",
		Group:  "callers",
		Role:   models.RoleAdmin,
		Scopes: []string{"llm:surface:openai-mock:openai.chat-completions", "llm:model:mock-gpt"},
	}); err != nil {
		upstream.Close()
		t.Fatalf("put role binding: %v", err)
	}
	validator := auth.NewWIFValidator(memStore, auth.WIFConfig{
		Verifier:        connectedVerifier{},
		TrustedIssuers:  []string{"https://identity.example"},
		WorkforcePoolID: "people",
		IsWorkforce:     true,
	})

	cfg := &config.Config{
		Host:            "127.0.0.1",
		Port:            0,
		DevelopmentMode: true,
		StorageBackend:  "memory",
		EnabledModules:  []string{"llmplex"},
		ConnectionsFile: connPath,
		TenantID:        "default",
		DrainTimeout:    drainTimeout,
	}

	app, err := newServer(context.Background(), cfg, serverOptions{
		store:    memStore,
		identity: validator,
	})
	if err != nil {
		upstream.Close()
		t.Fatalf("newServer: %v", err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		app.close()
		upstream.Close()
		t.Fatalf("listen: %v", err)
	}
	baseURL := "http://" + ln.Addr().String()

	runCtx, cancel := context.WithCancel(context.Background())
	forceClose := make(chan struct{})
	done := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		done <- serveAndDrain(runCtx, cfg, app, RunOptions{
			Listener:     ln,
			DrainTimeout: drainTimeout,
			ForceClose:   forceClose,
		})
	}()

	// Every call has a connection of its own. One that was dialed as a spare and never
	// used would hold up the shutdown for five seconds.
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}

	// Wait until /readyz responds 200.
	wait.Until(t, 5*time.Second, "/readyz returns 200", func() bool {
		resp, err := client.Get(baseURL + "/readyz")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})

	// Seed a model surface and an access point exposing mock-gpt.
	chatOps, err := modelapi.SelectOperations("openai.chat-completions")
	if err != nil {
		t.Fatalf("SelectOperations: %v", err)
	}
	surfaceSpec, err := json.Marshal(api.ModelConnection{
		IdentityRef: "mock-id",
		Surface: modelapi.Surface{
			ID:         "openai-mock",
			Protocol:   "openai-chat",
			Origin:     upstream.URL,
			APIVersion: "v1",
			Project:    "project",
			Location:   "global",
			Publisher:  "google",
			Endpoint:   "openapi",
			Models:     []string{"mock-gpt"},
			Operations: chatOps,
		},
	})
	if err != nil {
		t.Fatalf("marshal surface: %v", err)
	}
	putJSON(t, client, baseURL+"/api/v1/llm/surfaces/openai-mock", string(surfaceSpec))

	apBody := `{
		"id": "team",
		"display_name": "Team",
		"caller_kinds": ["user", "agent", "client"],
		"subjects": {},
		"models": [{"name": "mock-gpt", "surface_ref": "openai-mock", "native_model": "mock-gpt"}]
	}`
	putJSON(t, client, baseURL+"/api/v1/access-points/team", apBody)

	var closeReleaseOnce sync.Once
	release := func() { closeReleaseOnce.Do(func() { close(releaseUpstream) }) }

	return &drainHarness{
		baseURL:         baseURL,
		cancel:          cancel,
		forceClose:      forceClose,
		done:            done,
		upstreamEntered: upstreamEntered,
		release:         release,
		upstreamCalls:   &upstreamCalls,
		client:          client,
		cleanup: func() {
			release()
			cancel()
			select {
			case <-finished:
			case <-time.After(3 * time.Second):
			}
			app.close()
			upstream.Close()
		},
	}
}

func putJSON(t *testing.T, client *http.Client, url, body string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPut, url, strings.NewReader(body))
	if err != nil {
		t.Fatalf("new PUT %s: %v", url, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer verified-caller")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("PUT %s: %v", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("PUT %s status %d: %s", url, resp.StatusCode, string(raw))
	}
}

func TestDrainOnShutdownRefusesNewAdmissionsAndFinishesInFlightCall(t *testing.T) {
	h := startDrainHarness(t, 5*time.Second)
	defer h.cleanup()

	// Start a metered model call that blocks inside the fake upstream.
	type callResult struct {
		status int
		body   string
		err    error
	}
	heldCh := make(chan callResult, 1)
	go func() {
		resp, err := h.postAuthed(
			"/ap/team/v1/chat/completions",
			`{"model":"mock-gpt","messages":[{"role":"user","content":"hello"}]}`,
		)
		if err != nil {
			heldCh <- callResult{err: err}
			return
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		heldCh <- callResult{status: resp.StatusCode, body: string(raw)}
	}()

	// Wait until the held call has reached the fake upstream.
	select {
	case <-h.upstreamEntered:
	case res := <-heldCh:
		t.Fatalf("held call returned early before reaching upstream: status=%d err=%v body=%s", res.status, res.err, res.body)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for in-flight call to reach upstream")
	}

	// Trigger first SIGTERM / drain.
	h.cancel()

	// /readyz must now answer 503 with status=draining.
	wait.Until(t, 5*time.Second, "/readyz returns 503 draining", func() bool {
		resp, err := h.client.Get(h.baseURL + "/readyz")
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusServiceUnavailable {
			return false
		}
		var body map[string]string
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			return false
		}
		return body["status"] == "draining" && body["code"] == api.CodeServerDraining
	})

	// A new metered admission through /ap must be refused with 503 + SERVER_DRAINING + Retry-After.
	resp, err := h.postAuthed(
		"/ap/team/v1/chat/completions",
		`{"model":"mock-gpt","messages":[{"role":"user","content":"second"}]}`,
	)
	if err != nil {
		t.Fatalf("new admission during drain request failed: %v", err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("new /ap admission status=%d want 503 body=%s", resp.StatusCode, string(raw))
	}
	if code := resp.Header.Get("X-Aiplex-Error-Code"); code != api.CodeServerDraining {
		t.Fatalf("new /ap admission X-Aiplex-Error-Code=%q want %q", code, api.CodeServerDraining)
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Fatalf("new /ap admission missing Retry-After header")
	}

	// A new direct metered admission must also be refused with 503 + SERVER_DRAINING + retryable detail.
	directResp, err := h.postAuthed(
		"/api/v1/llm/gateway/openai-mock/v1/chat/completions",
		`{"model":"mock-gpt","messages":[{"role":"user","content":"third"}]}`,
	)
	if err != nil {
		t.Fatalf("direct admission during drain failed: %v", err)
	}
	directRaw, _ := io.ReadAll(directResp.Body)
	_ = directResp.Body.Close()
	if directResp.StatusCode != http.StatusServiceUnavailable || directResp.Header.Get("X-Aiplex-Error-Code") != api.CodeServerDraining || directResp.Header.Get("Retry-After") == "" {
		t.Fatalf("direct admission status=%d code=%q retry-after=%q body=%s",
			directResp.StatusCode, directResp.Header.Get("X-Aiplex-Error-Code"), directResp.Header.Get("Retry-After"), string(directRaw))
	}
	if !strings.Contains(string(directRaw), `"retryable":true`) {
		t.Fatalf("direct admission body missing retryable:true: %s", string(directRaw))
	}

	// Confirm neither refused admission reached the fake upstream.
	if got := h.upstreamCalls.Load(); got != 1 {
		t.Fatalf("upstream calls=%d want 1 (refused admissions must not dispatch)", got)
	}

	// Release the held upstream call and verify it completes with 200 and server exits cleanly (nil).
	h.release()

	select {
	case res := <-heldCh:
		if res.err != nil {
			t.Fatalf("held in-flight call failed: %v", res.err)
		}
		if res.status != http.StatusOK || !strings.Contains(res.body, "drained-ok") {
			t.Fatalf("held in-flight call status=%d body=%s", res.status, res.body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for held call to finish")
	}

	select {
	case err := <-h.done:
		if err != nil {
			t.Fatalf("expected clean drain exit (nil), got: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for serveAndDrain to exit")
	}
}

func TestDrainTimeoutExitsNonZeroAndLogsOpenAttempts(t *testing.T) {
	// Capture structured zerolog output to assert open_attempts is logged on timeout.
	prevLogger := log.Logger
	buf := &syncLogBuffer{}
	log.Logger = zerolog.New(buf)
	defer func() { log.Logger = prevLogger }()

	h := startDrainHarness(t, 80*time.Millisecond)
	defer h.cleanup()

	heldDone := make(chan struct{})
	go func() {
		defer close(heldDone)
		resp, err := h.postAuthed(
			"/ap/team/v1/chat/completions",
			`{"model":"mock-gpt","messages":[{"role":"user","content":"stuck"}]}`,
		)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}()

	select {
	case <-h.upstreamEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for in-flight call to reach upstream")
	}

	// Trigger drain without releasing the stuck upstream.
	h.cancel()

	select {
	case err := <-h.done:
		if err == nil {
			t.Fatal("expected non-zero error on drain timeout, got nil")
		}
		if !errors.Is(err, api.ErrDrainTimeout) {
			t.Fatalf("expected ErrDrainTimeout, got %v", err)
		}
		if !strings.Contains(err.Error(), "1 metered attempt(s) still open") {
			t.Fatalf("expected open attempt count in error, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for drain timeout")
	}

	logs := buf.String()
	if !strings.Contains(logs, `"open_attempts":1`) {
		t.Errorf("expected open_attempts:1 in drain timeout logs, got:\n%s", logs)
	}

	// Release upstream so the background goroutine exits cleanly.
	h.release()
	<-heldDone
}

// A request that is cut off still has to store what it knows: a call its usage, a
// change its audit event. The server waits for that, also for a WebSocket session,
// whose connection it no longer controls.
func TestCutOffRequestsFinishTheirWork(t *testing.T) {
	for kind, want := range map[string]error{"stream": api.ErrDrainTimeout, "websocket": api.ErrDrainTimeout, "change": context.DeadlineExceeded} {
		t.Run(kind, func(t *testing.T) {
			app := &server{drain: api.NewDrainGate(), requests: api.NewDrainGate()}
			started, cut, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
			app.handler = app.requests.Track(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if kind != "change" { // the drain counts calls only
					_, end, ok := app.drain.Acquire(r.Context())
					if !ok {
						t.Error("refused")
						return
					}
					defer end()
				}
				if kind == "websocket" {
					conn, _, err := http.NewResponseController(w).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					defer conn.Close()
				}
				close(started)
				<-r.Context().Done()
				close(cut)
				<-release // it is stored, and the database is slow
			}))
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			ctx, stop := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() {
				err := serveAndDrain(ctx, &config.Config{}, app, RunOptions{Listener: ln, DrainTimeout: 20 * time.Millisecond})
				app.close()
				done <- err
			}()
			go func() {
				if resp, err := http.Get("http://" + ln.Addr().String()); err == nil {
					resp.Body.Close()
				}
			}()
			<-started
			stop()
			<-cut
			select {
			case err := <-done:
				t.Fatal("the server has ended before the request", err)
			case <-time.After(50 * time.Millisecond):
			}
			close(release)
			if err := <-done; !errors.Is(err, want) {
				t.Fatal(err)
			}
		})
	}
}

// A change that is cut off may have had its effect, so it has to be in the audit log.
func TestAChangeThatIsCutOffIsAudited(t *testing.T) {
	entered := make(chan struct{})
	receiver := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // the server notices a closed connection only afterwards
		close(entered)
		<-r.Context().Done()
	}))
	defer receiver.Close()
	cfg := &config.Config{Host: "127.0.0.1", DevelopmentMode: true, TenantID: "default", StorageBackend: "sqlite", SQLitePath: filepath.Join(t.TempDir(), "aiplex.db")}
	app, err := newServer(t.Context(), cfg, serverOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	url := "http://" + ln.Addr().String() + "/api/v1/alerts/webhooks/ops"
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		err := serveAndDrain(ctx, cfg, app, RunOptions{Listener: ln, DrainTimeout: 20 * time.Millisecond})
		app.close()
		done <- err
	}()
	webhook := `{"id":"ops","display_name":"Ops","format":"generic","url":"` + receiver.URL + `","events":["quota.provider_limit_expiry"]}`
	saved := httptest.NewRecorder()
	app.handler.ServeHTTP(saved, httptest.NewRequest(http.MethodPut, url, strings.NewReader(webhook)))
	if saved.Code != http.StatusOK {
		t.Fatal(saved.Code, saved.Body)
	}
	go func() {
		if resp, err := http.Post(url+"/test", "application/json", nil); err == nil {
			resp.Body.Close()
		}
	}()
	<-entered
	stop()
	if err := <-done; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}

	store, err := sqlstore.Open(t.Context(), sqlstore.DialectSQLite, cfg.SQLitePath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	page, err := store.AuditStore().List(t.Context(), cfg.TenantID, audit.Filter{ResourceKind: "alert_webhook", ResourceID: "ops", Action: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Events) != 1 {
		t.Fatalf("%d events about the test", len(page.Events))
	}
}

// heldListener closes after the caller has an answer, or when it should have had one.
type heldListener struct {
	net.Listener
	answered <-chan struct{}
}

func (l heldListener) Close() error {
	select {
	case <-l.answered:
	case <-time.After(50 * time.Millisecond):
	}
	return l.Listener.Close()
}

func TestCutOffIsNoEmptyAnswer(t *testing.T) {
	gate := api.NewDrainGate()
	started, answered := make(chan struct{}), make(chan struct{})
	app := &server{drain: gate, handler: http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, end, ok := gate.Acquire(r.Context())
		if !ok {
			t.Error("refused")
			return
		}
		defer end()
		close(started)
		<-r.Context().Done()
	})}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- serveAndDrain(ctx, &config.Config{}, app, RunOptions{Listener: heldListener{ln, answered}, DrainTimeout: 20 * time.Millisecond})
	}()
	go func() {
		defer close(answered)
		if resp, err := http.Get("http://" + ln.Addr().String()); err == nil {
			resp.Body.Close()
			t.Error("a call that was cut off got the status", resp.StatusCode)
		}
	}()
	<-started
	stop()
	if err := <-done; !errors.Is(err, api.ErrDrainTimeout) {
		t.Fatal(err)
	}
	<-answered
}

func TestDrainSecondSignalForcesImmediateClose(t *testing.T) {
	h := startDrainHarness(t, 30*time.Second)
	defer h.cleanup()

	heldDone := make(chan struct{})
	go func() {
		defer close(heldDone)
		resp, err := h.postAuthed(
			"/ap/team/v1/chat/completions",
			`{"model":"mock-gpt","messages":[{"role":"user","content":"stuck-force"}]}`,
		)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}()

	select {
	case <-h.upstreamEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for in-flight call to reach upstream")
	}

	// First signal starts drain with a long 30s budget.
	h.cancel()
	wait.Until(t, 5*time.Second, "/readyz returns 503 after first signal", func() bool {
		resp, err := h.client.Get(h.baseURL + "/readyz")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusServiceUnavailable
	})

	// Second signal forces immediate close well before the 30s drain budget.
	close(h.forceClose)

	select {
	case err := <-h.done:
		if !errors.Is(err, api.ErrDrainForced) {
			t.Fatalf("expected ErrDrainForced on second signal, got %v", err)
		}
		if !strings.Contains(err.Error(), "1 metered attempt(s) still open") {
			t.Fatalf("expected open attempt count in forced-close error, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("second signal did not force immediate close")
	}

	h.release()
	<-heldDone
}
