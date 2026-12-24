package otlpingest

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	collogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	colmetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	coltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/protobuf/proto"
)

// EnvForward turns forwarding of signals AIPlex does not record on. Default
// off.
const EnvForward = "AIPLEX_OTLP_FORWARD"

// Resource attributes AIPlex adds to forwarded telemetry. They come from the
// verified token. Any aiplex.* resource attribute the sender supplied is
// removed first, so a sender cannot claim another identity.
const (
	ResourcePrincipal = "aiplex.principal.id"
	ResourceTenant    = "aiplex.tenant.id"
	ResourceCaller    = "aiplex.caller.kind"
	ResourceClient    = "aiplex.client.id"
)

// Default forwarder bounds when ForwarderConfig fields are unset.
const (
	DefaultForwardQueueSize  = 256
	DefaultForwardWorkers    = 2
	DefaultForwardTimeout    = 5 * time.Second
	DefaultForwardDrainBytes = 1 << 16
)

// forwardCloseTimeout is how long Close waits for the collector.
const forwardCloseTimeout = 3 * time.Second

// ForwarderConfig configures an OTLP http/protobuf Forwarder directly from
// structured config without requiring environment variables.
type ForwarderConfig struct {
	Enabled       bool               `json:"enabled,omitempty"`
	BaseEndpoint  string             `json:"base_endpoint,omitempty"`
	Endpoints     map[Signal]string  `json:"endpoints,omitempty"`
	Headers       map[string]string  `json:"headers,omitempty"`
	QueueSize     int                `json:"queue_size,omitempty"`
	Workers       int                `json:"workers,omitempty"`
	SendTimeout   time.Duration      `json:"send_timeout,omitempty"`
	MaxDrainBytes int64              `json:"max_drain_bytes,omitempty"`
	Client        *http.Client       `json:"-"`
	OnResult      func(Signal, bool) `json:"-"`
}

// Forwarder sends telemetry AIPlex does not record to the operator's OTLP
// collector (OTEL_EXPORTER_OTLP_ENDPOINT and friends) over http/protobuf. It
// sends the operator's configured headers only: the sender's Authorization
// header is never forwarded. Forwarding is best effort: a full queue or a
// failing collector drops the data and never fails the sender's export.
type Forwarder struct {
	endpoints     map[Signal]string
	headers       map[string]string
	client        *http.Client
	queue         chan forwardJob
	onResult      func(Signal, bool)
	sendTimeout   time.Duration
	maxDrainBytes int64
	sending       context.Context // ends when giveUp is called
	giveUp        context.CancelFunc
	wg            sync.WaitGroup
	mu            sync.RWMutex
	closed        bool
}

type forwardJob struct {
	signal Signal
	body   []byte
}

func validateForwardEndpoint(raw string) (*url.URL, error) {
	if raw == "" || strings.ContainsAny(raw, " \t\r\n\\?#") {
		return nil, fmt.Errorf("invalid OTLP endpoint")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, fmt.Errorf("invalid OTLP endpoint")
	}
	return u, nil
}

// NewForwarderFromConfig constructs an OTLP http/protobuf Forwarder from cfg.
// It returns (nil, nil) when cfg.Enabled is false.
func NewForwarderFromConfig(cfg ForwarderConfig) (*Forwarder, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	queueSize := cfg.QueueSize
	if queueSize <= 0 {
		queueSize = DefaultForwardQueueSize
	}
	workers := cfg.Workers
	if workers <= 0 {
		workers = DefaultForwardWorkers
	}
	sendTimeout := cfg.SendTimeout
	if sendTimeout <= 0 {
		sendTimeout = DefaultForwardTimeout
	}
	maxDrainBytes := cfg.MaxDrainBytes
	if maxDrainBytes <= 0 {
		maxDrainBytes = DefaultForwardDrainBytes
	}
	var client http.Client
	if cfg.Client != nil {
		client = *cfg.Client
	} else {
		client = http.Client{Timeout: sendTimeout}
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	f := &Forwarder{
		endpoints:     map[Signal]string{},
		headers:       map[string]string{},
		client:        &client,
		queue:         make(chan forwardJob, queueSize),
		onResult:      cfg.OnResult,
		sendTimeout:   sendTimeout,
		maxDrainBytes: maxDrainBytes,
	}
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseEndpoint), "/")
	if base != "" {
		if _, err := validateForwardEndpoint(base); err != nil {
			return nil, fmt.Errorf("%s: OTEL_EXPORTER_OTLP_ENDPOINT must be a clean http(s) URL without userinfo, query, or fragment", EnvForward)
		}
	}
	for _, s := range []Signal{SignalLogs, SignalMetrics, SignalTraces} {
		endpoint := strings.TrimSpace(cfg.Endpoints[s])
		if endpoint == "" {
			if base == "" {
				return nil, fmt.Errorf("%s=true needs OTEL_EXPORTER_OTLP_ENDPOINT (or a per-signal endpoint)", EnvForward)
			}
			endpoint = base + "/v1/" + string(s)
		}
		if _, err := validateForwardEndpoint(endpoint); err != nil {
			return nil, fmt.Errorf("%s: the OTLP endpoint for %s must be a clean http(s) URL without userinfo, query, or fragment", EnvForward, s)
		}
		f.endpoints[s] = endpoint
	}
	for k, v := range cfg.Headers {
		key := strings.TrimSpace(k)
		if key != "" {
			f.headers[key] = v
		}
	}
	f.sending, f.giveUp = context.WithCancel(context.Background())
	for i := 0; i < workers; i++ {
		f.wg.Add(1)
		go f.run()
	}
	return f, nil
}

// NewForwarder reads AIPLEX_OTLP_FORWARD and the standard OTEL_EXPORTER_OTLP_*
// variables. It returns nil when forwarding is off. Forwarding on without an
// http/protobuf endpoint is an error, so a misconfiguration does not silently
// discard telemetry. onResult (optional) is told the outcome of each send.
func NewForwarder(getenv func(string) string, client *http.Client, onResult func(Signal, bool)) (*Forwarder, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	raw := strings.TrimSpace(getenv(EnvForward))
	if raw == "" {
		return nil, nil
	}
	on, err := strconv.ParseBool(raw)
	if err != nil {
		return nil, fmt.Errorf("%s must be true or false", EnvForward)
	}
	if !on {
		return nil, nil
	}
	endpoints := map[Signal]string{}
	for _, s := range []Signal{SignalLogs, SignalMetrics, SignalTraces} {
		protocol := firstNonEmpty(getenv("OTEL_EXPORTER_OTLP_"+strings.ToUpper(string(s))+"_PROTOCOL"), getenv("OTEL_EXPORTER_OTLP_PROTOCOL"))
		if protocol != "" && protocol != "http/protobuf" {
			return nil, fmt.Errorf("%s=true needs the http/protobuf protocol; %s is not supported for forwarding", EnvForward, protocol)
		}
		if ep := strings.TrimSpace(getenv("OTEL_EXPORTER_OTLP_" + strings.ToUpper(string(s)) + "_ENDPOINT")); ep != "" {
			endpoints[s] = ep
		}
	}
	headers := map[string]string{}
	for _, pair := range strings.Split(firstNonEmpty(getenv("OTEL_EXPORTER_OTLP_HEADERS")), ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(pair), "=")
		if !ok || strings.TrimSpace(k) == "" {
			continue
		}
		if value, err := url.PathUnescape(strings.TrimSpace(v)); err == nil {
			v = value
		}
		headers[strings.TrimSpace(k)] = v
	}
	return NewForwarderFromConfig(ForwarderConfig{
		Enabled:      true,
		BaseEndpoint: getenv("OTEL_EXPORTER_OTLP_ENDPOINT"),
		Endpoints:    endpoints,
		Headers:      headers,
		Client:       client,
		OnResult:     onResult,
	})
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// Endpoint returns the URL a signal is forwarded to (for the startup log).
// It may contain a path but never headers.
func (f *Forwarder) Endpoint(s Signal) string {
	if f == nil {
		return ""
	}
	u, err := url.Parse(f.endpoints[s])
	if err != nil {
		return ""
	}
	u.User = nil
	u.RawQuery = ""
	return u.String()
}

// Forward annotates a copy of msg with the verified sender and queues it. It
// reports whether the data was queued.
func (f *Forwarder) Forward(sender Sender, signal Signal, msg proto.Message) bool {
	if f == nil || msg == nil {
		return false
	}
	clone := proto.Clone(msg)
	annotate(clone, sender)
	body, err := proto.Marshal(clone)
	if err != nil {
		return false
	}

	f.mu.RLock()
	if f.closed {
		f.mu.RUnlock()
		if f.onResult != nil {
			f.onResult(signal, false)
		}
		return false
	}
	select {
	case f.queue <- forwardJob{signal: signal, body: body}:
		f.mu.RUnlock()
		return true
	default:
		f.mu.RUnlock()
		if f.onResult != nil {
			f.onResult(signal, false)
		}
		return false
	}
}

func (f *Forwarder) run() {
	defer f.wg.Done()
	for job := range f.queue {
		ok := f.send(job)
		if f.onResult != nil {
			f.onResult(job.signal, ok)
		}
	}
}

func (f *Forwarder) send(job forwardJob) bool {
	timeout := f.sendTimeout
	if timeout <= 0 {
		timeout = DefaultForwardTimeout
	}
	drain := f.maxDrainBytes
	if drain <= 0 {
		drain = DefaultForwardDrainBytes
	}
	ctx, cancel := context.WithTimeout(f.sending, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.endpoints[job.signal], bytes.NewReader(job.body))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/x-protobuf")
	for k, v := range f.headers {
		req.Header.Set(k, v)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, drain))
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}

// Close stops accepting data and sends what is queued. What the collector has
// not taken after three seconds is given up and reported as failed.
func (f *Forwarder) Close() {
	if f == nil {
		return
	}
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return
	}
	f.closed = true
	close(f.queue)
	f.mu.Unlock()
	defer f.giveUp()
	defer time.AfterFunc(forwardCloseTimeout, f.giveUp).Stop()
	f.wg.Wait()
}

// annotate removes sender-supplied aiplex.* resource attributes and adds the
// verified identity.
func annotate(msg proto.Message, sender Sender) {
	each := func(r *resourcepb.Resource) *resourcepb.Resource {
		if r == nil {
			r = &resourcepb.Resource{}
		}
		kept := r.Attributes[:0:0]
		for _, kv := range r.Attributes {
			if !strings.HasPrefix(kv.GetKey(), "aiplex.") {
				kept = append(kept, kv)
			}
		}
		add := func(k, v string) {
			if v != "" {
				kept = append(kept, &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}})
			}
		}
		add(ResourcePrincipal, sender.PrincipalID)
		add(ResourceTenant, sender.TenantID)
		add(ResourceCaller, sender.CallerKind)
		add(ResourceClient, sender.ClientID)
		r.Attributes = kept
		return r
	}
	switch m := msg.(type) {
	case *collogs.ExportLogsServiceRequest:
		for _, rl := range m.ResourceLogs {
			rl.Resource = each(rl.Resource)
		}
	case *colmetrics.ExportMetricsServiceRequest:
		for _, rm := range m.ResourceMetrics {
			rm.Resource = each(rm.Resource)
		}
	case *coltrace.ExportTraceServiceRequest:
		for _, rs := range m.ResourceSpans {
			rs.Resource = each(rs.Resource)
		}
	}
}
