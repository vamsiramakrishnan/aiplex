package apiserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
)

// gate is a handler that holds every request until release is closed.
type gate struct {
	entered chan struct{}
	release chan struct{}
	current atomic.Int64
	peak    atomic.Int64
}

func newGate(buffer int) *gate {
	return &gate{entered: make(chan struct{}, buffer), release: make(chan struct{})}
}

func (g *gate) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	n := g.current.Add(1)
	for {
		p := g.peak.Load()
		if n <= p || g.peak.CompareAndSwap(p, n) {
			break
		}
	}
	g.entered <- struct{}{}
	<-g.release
	g.current.Add(-1)
	w.WriteHeader(http.StatusOK)
}

// singleLane is a shedder whose requests all share one pool.
func singleLane(maxInFlight, maxQueued int, timeout time.Duration) *loadShedder {
	return newLoadShedder(&config.Config{MaxInFlight: maxInFlight, MaxQueued: maxQueued, AdminMaxInFlight: -1, QueueTimeout: timeout},
		func(*http.Request) string { return telemetry.LaneGateway })
}

func serve(h http.Handler, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func useManualMetrics(t *testing.T) *sdkmetric.ManualReader {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	t.Cleanup(telemetry.UseMeterProviderForTest(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))))
	return reader
}

// metricValues sums each instrument's points by name and the given label
// value ("" for unlabelled sums). Histograms report their count.
func metricValues(t *testing.T, reader *sdkmetric.ManualReader) map[string]float64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	out := map[string]float64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			switch data := m.Data.(type) {
			case metricdata.Sum[int64]:
				for _, dp := range data.DataPoints {
					name := m.Name
					if v, ok := dp.Attributes.Value(telemetry.AttrShedReason); ok {
						name += "{" + v.AsString() + "}"
					}
					out[name] += float64(dp.Value)
				}
			case metricdata.Histogram[float64]:
				for _, dp := range data.DataPoints {
					name := m.Name
					if v, ok := dp.Attributes.Value(telemetry.AttrQueueOutcome); ok {
						name += "{" + v.AsString() + "}"
					}
					out[name] += float64(dp.Count)
				}
			}
		}
	}
	return out
}

func TestLoadShedderRespectsTheLimitUnderConcurrency(t *testing.T) {
	const limit, callers = 4, 40
	reader := useManualMetrics(t)
	l := singleLane(limit, callers, time.Minute)
	var queued sync.WaitGroup
	queued.Add(callers - limit)
	l.onQueued = queued.Done
	g := newGate(callers)
	h := l.admit(g)

	codes := make(chan int, callers)
	for range callers {
		go func() { codes <- serve(h, "/api/v1/catalog").Code }()
	}
	for range limit {
		<-g.entered
	}
	queued.Wait()
	if got := g.current.Load(); got != limit {
		t.Fatalf("executing = %d, want %d", got, limit)
	}
	if got := l.lanes[telemetry.LaneGateway].queued.Load(); got != callers-limit {
		t.Fatalf("queued = %d, want %d", got, callers-limit)
	}
	values := metricValues(t, reader)
	if values[telemetry.MetricHTTPRequestsInFlight] != limit || values[telemetry.MetricHTTPRequestsQueued] != callers-limit {
		t.Fatalf("gauges = %v, want in-flight %d and queued %d", values, limit, callers-limit)
	}

	close(g.release)
	for range callers {
		if code := <-codes; code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (no request should be shed)", code)
		}
	}
	if peak := g.peak.Load(); peak > limit {
		t.Fatalf("peak concurrency = %d, want at most %d", peak, limit)
	}
	values = metricValues(t, reader)
	if values[telemetry.MetricHTTPRequestsInFlight] != 0 || values[telemetry.MetricHTTPRequestsQueued] != 0 {
		t.Fatalf("gauges after completion = %v, want zero", values)
	}
	if got := values[telemetry.MetricHTTPQueueWait+"{admitted}"]; got != callers-limit {
		t.Fatalf("admitted queue waits = %v, want %d", got, callers-limit)
	}
	if got := values[telemetry.MetricHTTPRequestsShed+"{queue_full}"] + values[telemetry.MetricHTTPRequestsShed+"{queue_timeout}"]; got != 0 {
		t.Fatalf("shed = %v, want 0", got)
	}
}

func assertOverloaded(t *testing.T, rec *httptest.ResponseRecorder, wantReason, wantRetryAfter string) {
	t.Helper()
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	if got := rec.Header().Get("Retry-After"); got != wantRetryAfter {
		t.Fatalf("Retry-After = %q, want %q", got, wantRetryAfter)
	}
	if got := rec.Header().Get(errorcode.Header); got != CodeServerOverloaded {
		t.Fatalf("%s = %q, want %s", errorcode.Header, got, CodeServerOverloaded)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("Content-Type = %q", ct)
	}
	var body models.APIError
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body is not an API error: %v: %s", err, rec.Body.String())
	}
	if body.Code != CodeServerOverloaded || body.Details["retryable"] != true || body.Details["reason"] != wantReason {
		t.Fatalf("body = %+v, want code %s, retryable, reason %s", body, CodeServerOverloaded, wantReason)
	}
}

func TestLoadShedderQueueTimeoutReturns503WithRetryAfter(t *testing.T) {
	reader := useManualMetrics(t)
	// The held slot is never released while the second request waits, so its
	// wait ends by the timeout and nothing else.
	l := singleLane(1, 1, time.Millisecond)
	g := newGate(1)
	h := l.admit(g)
	held := make(chan int, 1)
	go func() { held <- serve(h, "/api/v1/catalog").Code }()
	<-g.entered

	assertOverloaded(t, serve(h, "/api/v1/catalog"), telemetry.ShedQueueTimeout, "1")
	if got := l.lanes[telemetry.LaneGateway].queued.Load(); got != 0 {
		t.Fatalf("queued after timeout = %d, want 0", got)
	}
	values := metricValues(t, reader)
	if values[telemetry.MetricHTTPRequestsShed+"{queue_timeout}"] != 1 || values[telemetry.MetricHTTPQueueWait+"{timeout}"] != 1 {
		t.Fatalf("metrics = %v, want one queue_timeout shed and one timed-out wait", values)
	}
	if values[telemetry.MetricHTTPRequestsInFlight] != 1 {
		t.Fatalf("in-flight = %v, want 1 (the held request)", values[telemetry.MetricHTTPRequestsInFlight])
	}
	close(g.release)
	if code := <-held; code != http.StatusOK {
		t.Fatalf("held request status = %d", code)
	}
}

func TestLoadShedderQueueFullReturns503(t *testing.T) {
	reader := useManualMetrics(t)
	l := singleLane(1, 1, time.Minute)
	queued := make(chan struct{}, 1)
	l.onQueued = func() { queued <- struct{}{} }
	g := newGate(2)
	h := l.admit(g)
	codes := make(chan int, 2)
	go func() { codes <- serve(h, "/api/v1/catalog").Code }()
	<-g.entered
	go func() { codes <- serve(h, "/api/v1/catalog").Code }()
	<-queued

	assertOverloaded(t, serve(h, "/api/v1/catalog"), telemetry.ShedQueueFull, "60")
	// Access-point model paths receive a protocol-native 503 with Retry-After and X-Aiplex-Error-Code.
	apRec := serve(h, "/ap/x/v1/chat/completions")
	if apRec.Code != http.StatusServiceUnavailable || apRec.Header().Get("Retry-After") != "60" || apRec.Header().Get(errorcode.Header) != CodeServerOverloaded {
		t.Fatalf("native /ap 503 = %d headers=%v body=%s", apRec.Code, apRec.Header(), apRec.Body.String())
	}
	var openAIErr struct {
		Error struct {
			Code   string `json:"code"`
			Reason string `json:"reason"`
		} `json:"error"`
	}
	if err := json.Unmarshal(apRec.Body.Bytes(), &openAIErr); err != nil || openAIErr.Error.Code != "server_overloaded" || openAIErr.Error.Reason != telemetry.ShedQueueFull {
		t.Fatalf("unexpected OpenAI /ap 503 body: %s", apRec.Body.String())
	}
	if got := metricValues(t, reader)[telemetry.MetricHTTPRequestsShed+"{queue_full}"]; got != 2 {
		t.Fatalf("queue_full shed = %v, want 2", got)
	}
	close(g.release)
	for range 2 {
		if code := <-codes; code != http.StatusOK {
			t.Fatalf("status = %d, want 200", code)
		}
	}
}

func TestLoadShedderAdminPriorityLaneAndGoogleNative503(t *testing.T) {
	laneOf := func(r *http.Request) string {
		if strings.HasPrefix(r.URL.Path, "/ap/") {
			return telemetry.LaneGateway
		}
		return telemetry.LaneAdmin
	}
	l := newLoadShedder(&config.Config{MaxInFlight: 1, MaxQueued: 1, AdminMaxInFlight: 2, AdminMaxQueued: 2, QueueTimeout: time.Minute}, laneOf)
	queued := make(chan struct{}, 1)
	l.onQueued = func() { queued <- struct{}{} }
	gwGate := newGate(2)
	h := l.admit(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if laneOf(r) == telemetry.LaneAdmin {
			w.WriteHeader(http.StatusOK)
			return
		}
		gwGate.ServeHTTP(w, r)
	}))
	codes := make(chan int, 2)
	go func() { codes <- serve(h, "/ap/team/v1internal:streamGenerateContent").Code }()
	<-gwGate.entered
	go func() { codes <- serve(h, "/ap/team/v1internal:streamGenerateContent").Code }()
	<-queued

	// Gateway lane is saturated -> BAIC /ap path receives Google-shaped 503 with ErrorInfo.
	baicRec := serve(h, "/ap/team/v1internal:streamGenerateContent")
	if baicRec.Code != http.StatusServiceUnavailable || baicRec.Header().Get(errorcode.Header) != CodeServerOverloaded {
		t.Fatalf("BAIC 503 = %d headers=%v body=%s", baicRec.Code, baicRec.Header(), baicRec.Body.String())
	}
	var googleErr struct {
		Error struct {
			Code    int    `json:"code"`
			Status  string `json:"status"`
			Details []struct {
				Type     string            `json:"@type"`
				Reason   string            `json:"reason"`
				Domain   string            `json:"domain"`
				Metadata map[string]string `json:"metadata"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(baicRec.Body.Bytes(), &googleErr); err != nil {
		t.Fatalf("decode BAIC 503: %v body=%s", err, baicRec.Body.String())
	}
	if googleErr.Error.Code != 503 || googleErr.Error.Status != "UNAVAILABLE" || len(googleErr.Error.Details) != 1 ||
		googleErr.Error.Details[0].Reason != CodeServerOverloaded ||
		googleErr.Error.Details[0].Metadata["retryable"] != "true" ||
		googleErr.Error.Details[0].Metadata["reason"] != telemetry.ShedQueueFull {
		t.Fatalf("unexpected Google 503 shape: %s", baicRec.Body.String())
	}

	// Control-plane / connector routes stay immediately responsive via the admin priority lane.
	adminRec := serve(h, "/api/v1/budgets/agy-3p-switch/adjustments")
	if adminRec.Code != http.StatusOK {
		t.Fatalf("admin priority lane status = %d, want 200 while gateway lane is saturated", adminRec.Code)
	}

	close(gwGate.release)
	for range 2 {
		if code := <-codes; code != http.StatusOK {
			t.Fatalf("gateway status = %d, want 200", code)
		}
	}
}

func TestLoadShedderCancelledRequestLeavesTheQueue(t *testing.T) {
	reader := useManualMetrics(t)
	l := singleLane(1, 1, time.Minute)
	queued := make(chan struct{}, 2)
	l.onQueued = func() { queued <- struct{}{} }
	g := newGate(2)
	h := l.admit(g)
	held := make(chan int, 1)
	go func() { held <- serve(h, "/api/v1/catalog").Code }()
	<-g.entered

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/catalog", nil).WithContext(ctx))
		done <- rec
	}()
	<-queued
	cancel()
	rec := <-done
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("cancelled request status = %d, want 503", rec.Code)
	}
	if got := l.lanes[telemetry.LaneGateway].queued.Load(); got != 0 {
		t.Fatalf("queued after cancel = %d, want 0", got)
	}
	values := metricValues(t, reader)
	if values[telemetry.MetricHTTPQueueWait+"{canceled}"] != 1 {
		t.Fatalf("canceled waits = %v, want 1", values)
	}
	if values[telemetry.MetricHTTPRequestsShed+"{queue_timeout}"]+values[telemetry.MetricHTTPRequestsShed+"{queue_full}"] != 0 {
		t.Fatalf("a cancelled wait must not count as shed: %v", values)
	}

	// The queue slot is free again: a new request queues instead of being
	// refused as queue_full, and runs once the held slot is released.
	next := make(chan int, 1)
	go func() { next <- serve(h, "/api/v1/catalog").Code }()
	<-queued
	close(g.release)
	if code := <-held; code != http.StatusOK {
		t.Fatalf("held status = %d", code)
	}
	if code := <-next; code != http.StatusOK {
		t.Fatalf("queued status = %d, want 200", code)
	}
}

func TestLoadShedderExemptsOperatorProbes(t *testing.T) {
	reader := useManualMetrics(t)
	l := singleLane(1, 1, time.Minute)
	queued := make(chan struct{}, 1)
	l.onQueued = func() { queued <- struct{}{} }
	g := newGate(2)
	h := l.admit(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if loadShedExemptPaths[r.URL.Path] {
			w.WriteHeader(http.StatusOK)
			return
		}
		g.ServeHTTP(w, r)
	}))
	codes := make(chan int, 2)
	go func() { codes <- serve(h, "/api/v1/catalog").Code }()
	<-g.entered
	go func() { codes <- serve(h, "/api/v1/catalog").Code }()
	<-queued

	// Slots and queue are full: ordinary requests are shed, probes are not.
	assertOverloaded(t, serve(h, "/api/v1/catalog"), telemetry.ShedQueueFull, "60")
	for _, path := range []string{"/healthz", "/readyz", "/metrics"} {
		if code := serve(h, path).Code; code != http.StatusOK {
			t.Fatalf("%s status = %d while shedding, want 200", path, code)
		}
	}
	if got := metricValues(t, reader)[telemetry.MetricHTTPRequestsInFlight]; got != 1 {
		t.Fatalf("in-flight = %v, want 1 (probes are not counted)", got)
	}
	close(g.release)
	for range 2 {
		<-codes
	}
}

func TestLoadShedderReleasesTheSlotWhenTheHandlerPanics(t *testing.T) {
	l := singleLane(1, 1, time.Millisecond)
	h := l.admit(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }))
	func() {
		defer func() { _ = recover() }()
		serve(h, "/api/v1/catalog")
	}()
	if !l.lanes[telemetry.LaneGateway].sem.TryAcquire(1) {
		t.Fatal("slot still held after a panicking handler")
	}
}

func TestLoadShedderRetryAfterRoundsUpTheQueueTimeout(t *testing.T) {
	for timeout, want := range map[time.Duration]string{time.Millisecond: "1", 2 * time.Second: "2", 2500 * time.Millisecond: "3"} {
		if got := singleLane(1, 1, timeout).retryAfter; got != want {
			t.Fatalf("Retry-After for %s = %q, want %q", timeout, got, want)
		}
	}
}

func TestLoadShedderUsesConfiguredLimits(t *testing.T) {
	l := newLoadShedder(&config.Config{MaxInFlight: 2, MaxQueued: 3, AdminMaxInFlight: 5, AdminMaxQueued: 6, QueueTimeout: 4 * time.Second}, nil)
	if l.timeout != 4*time.Second || l.retryAfter != "4" {
		t.Fatalf("shedder = %+v", l)
	}
	for name, want := range map[string][2]int64{telemetry.LaneGateway: {2, 3}, telemetry.LaneAdmin: {5, 6}, telemetry.LaneSelfService: {5, 6}} {
		p := l.lanes[name]
		if p.name != name || p.size != want[0] || p.maxQueued != want[1] || !p.sem.TryAcquire(want[0]) || p.sem.TryAcquire(1) {
			t.Fatalf("lane %s = %d/%d, want %v", name, p.size, p.maxQueued, want)
		}
	}
	// No reserved lanes: everything shares the gateway pool.
	one := newLoadShedder(&config.Config{AdminMaxInFlight: -1}, nil)
	if g := one.lanes[telemetry.LaneGateway]; one.lanes[telemetry.LaneAdmin] != g || one.lanes[telemetry.LaneSelfService] != g ||
		g.size != int64(config.DefaultMaxInFlight) || g.maxQueued != int64(config.DefaultMaxQueued) || one.timeout != config.DefaultQueueTimeout {
		t.Fatalf("defaults = %+v", one)
	}
}

// The server mounts the shedder: an ordinary request moves the in-flight
// gauge, a probe does not.
func TestServerMountsTheLoadShedder(t *testing.T) {
	reader := useManualMetrics(t)
	cfg, err := config.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	cfg.DevelopmentMode = true
	app, err := newServer(context.Background(), cfg, serverOptions{store: registry.NewMemoryStore()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.close)

	serve(app.handler, "/healthz")
	if _, seen := gaugeSeen(t, reader); seen {
		t.Fatal("a probe touched the in-flight gauge")
	}
	serve(app.handler, "/api/v1/catalog")
	value, seen := gaugeSeen(t, reader)
	if !seen || value != 0 {
		t.Fatalf("in-flight gauge seen=%v value=%d, want seen and back to 0", seen, value)
	}
}

func gaugeSeen(t *testing.T, reader *sdkmetric.ManualReader) (int64, bool) {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != telemetry.MetricHTTPRequestsInFlight {
				continue
			}
			if data, ok := m.Data.(metricdata.Sum[int64]); ok && len(data.DataPoints) > 0 {
				return data.DataPoints[0].Value, true
			}
		}
	}
	return 0, false
}
