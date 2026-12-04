package modelapi

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

type captureLiveDialer struct {
	mu      sync.Mutex
	dialURL string
	headers http.Header
	once    sync.Once
	called  chan struct{}
}

func (d *captureLiveDialer) dialed() chan struct{} {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.called == nil {
		d.called = make(chan struct{})
	}
	return d.called
}

func (d *captureLiveDialer) DialContext(_ context.Context, rawURL string, hdr http.Header) (*websocket.Conn, *http.Response, error) {
	d.mu.Lock()
	d.dialURL = rawURL
	d.headers = hdr.Clone()
	d.mu.Unlock()
	called := d.dialed()
	d.once.Do(func() { close(called) })
	return nil, nil, fmt.Errorf("hermetic dial intercepted")
}

type recordExecutionLease struct {
	mu     sync.Mutex
	result execution.Result
	closed bool
}

func (l *recordExecutionLease) BeforeDispatch(context.Context) error                 { return nil }
func (l *recordExecutionLease) Observe(context.Context, execution.Observation) error { return nil }
func (l *recordExecutionLease) Abort(context.Context) error                          { return nil }
func (l *recordExecutionLease) Resource(context.Context, execution.Resource) error   { return nil }
func (l *recordExecutionLease) Finish(_ context.Context, r execution.Result) error {
	l.mu.Lock()
	l.result = r
	l.closed = true
	l.mu.Unlock()
	return nil
}

// TestWebsocketEndpointUppercaseSchemeDowngradeRefused verifies both defense layers
// for S1-1:
//  1. Surface.Validate() rejects non-lowercase schemes such as "HTTPS://api.openai.com".
//  2. websocketEndpoint() parses schemes case-insensitively ("HTTPS" -> "wss",
//     "HTTP" -> "ws"), preserves provider base paths, and rejects non-HTTP(S)
//     schemes so it can never emit "ws://HTTPS://...".
func TestWebsocketEndpointUppercaseSchemeDowngradeRefused(t *testing.T) {
	ops, err := SelectProviderOperations(ProviderOpenAI, "openai.v1.realtime")
	if err != nil {
		t.Fatal(err)
	}
	for _, badOrigin := range []string{
		"HTTPS://api.openai.com",
		"Https://api.openai.com",
		"HTTP://127.0.0.1:8080",
	} {
		surface := Surface{
			ID:         "oai-rt-upper",
			Protocol:   ProtocolOpenAIRealtime,
			Origin:     badOrigin,
			Models:     []string{"gpt-4o-realtime"},
			Operations: ops,
			Provider:   &Provider{ID: ProviderOpenAI},
		}
		if err := surface.Validate(); err == nil {
			t.Fatalf("expected Surface.Validate() to reject non-lowercase scheme in %q", badOrigin)
		}
	}

	if got := websocketEndpoint("HTTPS://api.openai.com", "/v1/realtime", "model=gpt-4o-realtime"); got != "wss://api.openai.com/v1/realtime?model=gpt-4o-realtime" {
		t.Fatalf("websocketEndpoint uppercase HTTPS: got %q", got)
	}
	if got := websocketEndpoint("https://proxy.example.com/openai", "/v1/realtime", "model=gpt-4o-realtime"); got != "wss://proxy.example.com/openai/v1/realtime?model=gpt-4o-realtime" {
		t.Fatalf("websocketEndpoint base path: got %q", got)
	}
	if got := websocketEndpoint("HTTP://127.0.0.1:8080", "/v1/realtime", ""); got != "ws://127.0.0.1:8080/v1/realtime" {
		t.Fatalf("websocketEndpoint uppercase HTTP: got %q", got)
	}
	if got := websocketEndpoint("ftp://evil.example.com", "/v1/realtime", ""); got != "" {
		t.Fatalf("websocketEndpoint non-http(s) scheme must fail closed, got %q", got)
	}

	// End-to-end canonical HTTPS WebSocket dial check.
	surface := Surface{
		ID:         "oai-rt-canon",
		Protocol:   ProtocolOpenAIRealtime,
		Origin:     "https://api.openai.com",
		Models:     []string{"gpt-4o-realtime"},
		Operations: ops,
		Provider:   &Provider{ID: ProviderOpenAI},
	}
	dialer := &captureLiveDialer{}
	gw, err := NewGateway(surface, Options{
		HTTPClient: &http.Client{},
		LiveDialer: dialer,
		Credential: CredentialFunc(func(_ context.Context, req *http.Request) error {
			req.Header.Set("Authorization", "Bearer test-only-placeholder")
			return nil
		}),
		Context: func(*http.Request) (contracts.RequestContext, error) {
			return contracts.RequestContext{
				Version:     contracts.Version,
				TenantID:    "t1",
				RequestID:   "r1",
				PrincipalID: "u1",
				ResourceID:  "oai-rt-canon",
			}, nil
		},
		Authorize: func(context.Context, contracts.RequestContext, Surface, Operation, Metadata) error { return nil },
	})
	if err != nil {
		t.Fatalf("NewGateway: %v", err)
	}
	srv := httptest.NewServer(gw)
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/realtime?model=gpt-4o-realtime"
	conn, resp, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if resp != nil && resp.Body != nil {
		resp.Body.Close()
	}
	if err == nil {
		_ = conn.Close()
	}
	// The gateway upgrades the client connection before it dials upstream, on the server's goroutine, so the
	// client's Dial can return first. Wait for the upstream dial rather than reading a value not yet written.
	select {
	case <-dialer.dialed():
	case <-time.After(5 * time.Second):
		t.Fatal("the gateway never dialed upstream")
	}

	dialer.mu.Lock()
	gotURL := dialer.dialURL
	dialer.mu.Unlock()
	parsed, parseErr := url.Parse(gotURL)
	const wantURL = "wss://api.openai.com/v1/realtime?model=gpt-4o-realtime"
	if gotURL != wantURL || parseErr != nil || parsed.Scheme != "wss" || parsed.Hostname() != "api.openai.com" {
		t.Fatalf("unexpected dialURL=%q (err=%v)", gotURL, parseErr)
	}
}

// TestValidateSurfaceOriginRejectsCloudMetadataAndReservedIPs verifies S1-4:
// validateSurfaceOrigin rejects cloud metadata IPs outside 169.254.0.0/16,
// IPv4-compatible and NAT64 wrappers of disallowed IPv4 addresses, cloud
// metadata hostnames, RFC 6761 .localhost subdomains, and special-purpose
// reserved IPv4 ranges.
func TestValidateSurfaceOriginRejectsCloudMetadataAndReservedIPs(t *testing.T) {
	ops, err := SelectProviderOperations(ProviderOpenAI, "openai.v1.chat-completions")
	if err != nil {
		t.Fatal(err)
	}
	disallowed := []struct {
		name   string
		origin string
	}{
		{"alibaba_metadata_ipv4", "https://100.100.100.200"},
		{"azure_wireserver_metadata_ipv4", "https://168.63.129.16"},
		{"aws_ec2_imdsv2_ipv6", "https://[fd00:ec2::254]"},
		{"gcp_metadata_ipv6", "https://[fd20:ce::254]"},
		{"ipv4_compatible_ipv6_metadata", "https://[::169.254.169.254]"},
		{"nat64_well_known_prefix_metadata", "https://[64:ff9b::169.254.169.254]"},
		{"gcp_metadata_hostname_internal", "https://metadata.google.internal"},
		{"gcp_metadata_hostname_internal_upper", "https://METADATA.GOOGLE.INTERNAL"},
		{"gcp_metadata_hostname_goog", "https://metadata.goog"},
		{"short_metadata_hostname", "https://metadata"},
		{"rfc6761_subdomain_localhost", "https://foo.localhost"},
		{"rfc6761_subdomain_localhost_upper", "https://sub.bar.LOCALHOST"},
		{"rfc1122_this_network_ipv4", "https://0.0.0.1"},
		{"limited_broadcast_ipv4", "https://255.255.255.255"},
		{"cgnat_shared_space_ipv4", "https://100.64.0.1"},
		{"benchmarking_ipv4", "https://198.18.0.1"},
		{"class_e_reserved_ipv4", "https://240.0.0.1"},
	}

	var accepted []string
	for _, tc := range disallowed {
		s := Surface{
			ID:         "ssrf-probe",
			Protocol:   ProtocolOpenAIChat,
			Origin:     tc.origin,
			Models:     []string{"gpt-4o"},
			Operations: ops,
			Provider:   &Provider{ID: ProviderOpenAI},
		}
		if err := s.Validate(); err == nil {
			accepted = append(accepted, fmt.Sprintf("%s (%s)", tc.name, tc.origin))
		}
	}
	if len(accepted) > 0 {
		t.Fatalf("Surface.Validate() unexpectedly accepted %d disallowed metadata/reserved origins: %s",
			len(accepted), strings.Join(accepted, ", "))
	}

	for _, okOrigin := range []string{
		"https://api.openai.com",
		"http://localhost:8080",
		"http://127.0.0.1:8080",
		"http://[::1]:8080",
	} {
		s := Surface{
			ID:         "valid-origin",
			Protocol:   ProtocolOpenAIChat,
			Origin:     okOrigin,
			Models:     []string{"gpt-4o"},
			Operations: ops,
			Provider:   &Provider{ID: ProviderOpenAI},
		}
		if err := s.Validate(); err != nil {
			t.Fatalf("expected origin %q to pass Surface.Validate(), got %v", okOrigin, err)
		}
	}
}

// TestSurfaceLimitsMaxSSEFrameBytesEnforcedOnAudioSpeechSSE verifies S1-6:
// (*extendedExchange).serveMediaSSE enforces Surface.Limits.MaxSSEFrameBytes on
// openai.v1.audio-speech SSE streams.
func TestSurfaceLimitsMaxSSEFrameBytesEnforcedOnAudioSpeechSSE(t *testing.T) {
	const maxFrame = 256
	oversizedFrame := "data: {\"type\":\"speech.audio.delta\",\"audio\":\"" + strings.Repeat("A", 4096) + "\"}\n\n"

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, oversizedFrame)
	}))
	defer upstream.Close()

	ops, err := SelectProviderOperations(ProviderOpenAI, "openai.v1.audio-speech")
	if err != nil {
		t.Fatal(err)
	}
	surface := Surface{
		ID:         "speech-sse-lim",
		Protocol:   ProtocolOpenAIAudio,
		Origin:     upstream.URL,
		Models:     []string{"gpt-4o-mini-tts"},
		Operations: ops,
		Provider:   &Provider{ID: ProviderOpenAI},
		Limits:     &SurfaceLimits{MaxSSEFrameBytes: maxFrame},
	}

	var lease *recordExecutionLease
	gw, err := NewGateway(surface, Options{
		HTTPClient:        upstream.Client(),
		AllowHTTPForTests: true,
		Credential:        NoCredential(),
		Context: func(*http.Request) (contracts.RequestContext, error) {
			return contracts.RequestContext{
				Version:     contracts.Version,
				TenantID:    "t1",
				RequestID:   "r1",
				PrincipalID: "u1",
				ResourceID:  "speech-sse-lim",
			}, nil
		},
		Authorize: func(context.Context, contracts.RequestContext, Surface, Operation, Metadata) error { return nil },
		Execution: ExecutionPreparerFunc(func(context.Context, ExecutionRequest) (execution.Lease, error) {
			lease = &recordExecutionLease{}
			return lease, nil
		}),
	})
	if err != nil {
		t.Fatalf("NewGateway: %v", err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/audio/speech",
		strings.NewReader(`{"model":"gpt-4o-mini-tts","input":"hello","voice":"alloy","stream_format":"sse"}`))
	req.Header.Set("Content-Type", "application/json")
	gw.ServeHTTP(rec, req)

	lease.mu.Lock()
	res := lease.result
	lease.mu.Unlock()

	if res.Err == nil || !strings.Contains(res.Err.Error(), "SSE observation bound exceeded") || rec.Body.Len() >= len(oversizedFrame) {
		t.Fatalf("expected speech SSE frame (%d bytes > MaxSSEFrameBytes=%d) to abort with SSE observation bound exceeded; got lease.Err=%v, ResponseComplete=%t, relayedBytes=%d",
			len(oversizedFrame), maxFrame, res.Err, res.ResponseComplete, rec.Body.Len())
	}
}

// TestSurfaceLimitsMaxBodyBytesEnforcedOnMultipartEndpoints verifies S1-7:
// Surface.Limits.MaxBodyBytes is honored in both directions on multipart
// operations via (*Gateway).maxUploadBytes().
func TestSurfaceLimitsMaxBodyBytesEnforcedOnMultipartEndpoints(t *testing.T) {
	var upstreamHits int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		upstreamHits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"text":"ok","usage":{"type":"tokens","input_tokens":1,"output_tokens":1,"total_tokens":2}}`)
	}))
	defer upstream.Close()

	ops, err := SelectProviderOperations(ProviderOpenAI, "openai.v1.audio-transcriptions")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("smaller_surface_limit_enforced", func(t *testing.T) {
		surface := Surface{
			ID:         "mp-small",
			Protocol:   ProtocolOpenAIAudio,
			Origin:     upstream.URL,
			Models:     []string{"gpt-4o-transcribe"},
			Operations: ops,
			Provider:   &Provider{ID: ProviderOpenAI},
			Limits:     &SurfaceLimits{MaxBodyBytes: 1024},
		}
		gw, err := NewGateway(surface, Options{
			HTTPClient:        upstream.Client(),
			AllowHTTPForTests: true,
			Credential:        NoCredential(),
			Context: func(*http.Request) (contracts.RequestContext, error) {
				return contracts.RequestContext{Version: contracts.Version, TenantID: "t1", RequestID: "r1", PrincipalID: "u1", ResourceID: "mp-small"}, nil
			},
			Authorize: func(context.Context, contracts.RequestContext, Surface, Operation, Metadata) error { return nil },
		})
		if err != nil {
			t.Fatal(err)
		}

		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		_ = mw.WriteField("model", "gpt-4o-transcribe")
		fw, _ := mw.CreateFormFile("file", "sample.wav")
		_, _ = fw.Write(bytes.Repeat([]byte("x"), 8192))
		_ = mw.Close()

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/audio/transcriptions", &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		gw.ServeHTTP(rec, req)

		if rec.Code < 400 || upstreamHits > 0 {
			t.Fatalf("expected 8 KiB multipart upload to be rejected by Surface.Limits.MaxBodyBytes=1024, got HTTP %d (upstreamHits=%d, body=%s)",
				rec.Code, upstreamHits, rec.Body.String())
		}
	})

	t.Run("larger_surface_limit_honored_above_default_32mib", func(t *testing.T) {
		surface := Surface{
			ID:         "mp-large",
			Protocol:   ProtocolOpenAIAudio,
			Origin:     upstream.URL,
			Models:     []string{"gpt-4o-transcribe"},
			Operations: ops,
			Provider:   &Provider{ID: ProviderOpenAI},
			Limits:     &SurfaceLimits{MaxBodyBytes: 64 << 20},
		}
		gw, err := NewGateway(surface, Options{
			HTTPClient:        upstream.Client(),
			AllowHTTPForTests: true,
			Credential:        NoCredential(),
			Context: func(*http.Request) (contracts.RequestContext, error) {
				return contracts.RequestContext{Version: contracts.Version, TenantID: "t1", RequestID: "r1", PrincipalID: "u1", ResourceID: "mp-large"}, nil
			},
			Authorize: func(context.Context, contracts.RequestContext, Surface, Operation, Metadata) error { return nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := gw.maxUploadBytes(); got != 64<<20 {
			t.Fatalf("expected gw.maxUploadBytes() to honor Surface.Limits.MaxBodyBytes=%d when Options.MaxUploadBytes is unset, got %d",
				int64(64<<20), got)
		}
	})

	t.Run("both_options_and_surface_limits_take_stricter_minimum", func(t *testing.T) {
		surface := Surface{
			ID:         "mp-both",
			Protocol:   ProtocolOpenAIAudio,
			Origin:     upstream.URL,
			Models:     []string{"gpt-4o-transcribe"},
			Operations: ops,
			Provider:   &Provider{ID: ProviderOpenAI},
			Limits:     &SurfaceLimits{MaxBodyBytes: 64 << 20},
		}
		gw, err := NewGateway(surface, Options{
			HTTPClient:        upstream.Client(),
			AllowHTTPForTests: true,
			MaxUploadBytes:    16 << 20,
			Credential:        NoCredential(),
			Context: func(*http.Request) (contracts.RequestContext, error) {
				return contracts.RequestContext{Version: contracts.Version, TenantID: "t1", RequestID: "r1", PrincipalID: "u1", ResourceID: "mp-both"}, nil
			},
			Authorize: func(context.Context, contracts.RequestContext, Surface, Operation, Metadata) error { return nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := gw.maxUploadBytes(); got != 16<<20 {
			t.Fatalf("expected min(Options.MaxUploadBytes, Surface.Limits.MaxBodyBytes) = 16 MiB, got %d", got)
		}
	})
}

// TestBusinessAICodeUserAgentPolicyValidation verifies S1-9:
// validateBusinessAICode requires client_user_agent when user_agent_policy is
// explicitly "default", and rejects unreachable required_user_agent_substring
// values under "passthrough", "override", or "" without client_user_agent.
func TestBusinessAICodeUserAgentPolicyValidation(t *testing.T) {
	ops, err := SelectOperations(BusinessAICodeGenerateOperation)
	if err != nil {
		t.Fatal(err)
	}
	base := Surface{
		ID:         "baic-policy",
		Protocol:   ProtocolBusinessAICode,
		Origin:     "https://businessaicode.googleapis.com",
		APIVersion: "v1beta",
		Project:    "ge-prod",
		Location:   "global",
		Models:     []string{"gemini-2.5-pro"},
		Operations: ops,
	}

	cases := []struct {
		name string
		cfg  BusinessAICodeConfig
	}{
		{
			name: "explicit_default_policy_without_client_user_agent",
			cfg:  BusinessAICodeConfig{UserTier: "gcp-ge-plus-tier", UserAgentPolicy: UserAgentPolicyDefault, ClientUserAgent: ""},
		},
		{
			name: "passthrough_policy_with_dead_required_substring",
			cfg:  BusinessAICodeConfig{UserTier: "gcp-ge-plus-tier", UserAgentPolicy: UserAgentPolicyPassthrough, RequiredUserAgentSubstring: "auth_method=gcp"},
		},
		{
			name: "override_policy_with_dead_required_substring",
			cfg:  BusinessAICodeConfig{UserTier: "gcp-ge-plus-tier", UserAgentPolicy: UserAgentPolicyOverride, ClientUserAgent: "corp/1.0", RequiredUserAgentSubstring: "auth_method=gcp"},
		},
		{
			name: "empty_policy_without_client_ua_and_dead_required_substring",
			cfg:  BusinessAICodeConfig{UserTier: "gcp-ge-plus-tier", UserAgentPolicy: "", ClientUserAgent: "", RequiredUserAgentSubstring: "auth_method=gcp"},
		},
	}

	var accepted []string
	for _, tc := range cases {
		s := cloneSurface(base)
		cfg := tc.cfg
		s.BusinessAICode = &cfg
		if err := s.Validate(); err == nil {
			accepted = append(accepted, tc.name)
		}
	}
	if len(accepted) > 0 {
		t.Fatalf("Surface.Validate() unexpectedly accepted inconsistent BusinessAICode User-Agent configurations: %s",
			strings.Join(accepted, ", "))
	}
}

// TestBusinessAICodePassthroughSuppressesDefaultGoUserAgentOnWire verifies S1-10:
// when inbound User-Agent is absent or whitespace-only under passthrough (or an
// unset ClientUserAgent), applyBusinessAICodeHeaders suppresses Go's default
// "Go-http-client/1.1" header on the upstream wire.
func TestBusinessAICodePassthroughSuppressesDefaultGoUserAgentOnWire(t *testing.T) {
	var mu sync.Mutex
	var gotUpstreamUA [][]string

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotUpstreamUA = append(gotUpstreamUA, append([]string(nil), r.Header.Values("User-Agent")...))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"response":{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"ok"}]}}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2}}}`)
	}))
	defer upstream.Close()

	ops, err := SelectOperations(BusinessAICodeGenerateOperation)
	if err != nil {
		t.Fatal(err)
	}
	surface := Surface{
		ID:         "baic-wire-ua",
		Protocol:   ProtocolBusinessAICode,
		Origin:     upstream.URL,
		APIVersion: "v1beta",
		Project:    "ge-prod",
		Location:   "global",
		Models:     []string{"gemini-2.5-pro"},
		Operations: ops,
		BusinessAICode: &BusinessAICodeConfig{
			UserTier:        "gcp-ge-plus-tier",
			UserAgentPolicy: UserAgentPolicyPassthrough,
		},
	}

	gw, err := NewGateway(surface, Options{
		HTTPClient:        upstream.Client(),
		AllowHTTPForTests: true,
		TokenSource:       TokenSourceFunc(func(context.Context) (string, error) { return "test-token", nil }),
		Context: func(*http.Request) (contracts.RequestContext, error) {
			return contracts.RequestContext{Version: contracts.Version, TenantID: "t1", RequestID: "r1", PrincipalID: "u1", ResourceID: "baic-wire-ua"}, nil
		},
		Authorize: func(context.Context, contracts.RequestContext, Surface, Operation, Metadata) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}

	const payload = `{"aicode":{"experience":"gemini-2.5-pro"},"contents":[{"parts":[{"text":"hi"}]}]}`

	// Request 1: no inbound User-Agent header.
	rec1 := httptest.NewRecorder()
	req1 := httptest.NewRequest(http.MethodPost, "/v1beta/projects/ge-prod/locations/global:generateContent", strings.NewReader(payload))
	req1.Header.Del("User-Agent")
	gw.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("unexpected gateway status %d: %s", rec1.Code, rec1.Body.String())
	}

	// Request 2: empty/whitespace inbound User-Agent header.
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodPost, "/v1beta/projects/ge-prod/locations/global:generateContent", strings.NewReader(payload))
	req2.Header.Set("User-Agent", "   ")
	gw.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("unexpected gateway status %d: %s", rec2.Code, rec2.Body.String())
	}

	mu.Lock()
	defer mu.Unlock()
	if len(gotUpstreamUA) != 2 {
		t.Fatalf("expected 2 upstream requests, got %d", len(gotUpstreamUA))
	}
	for i, vals := range gotUpstreamUA {
		joined := strings.Join(vals, ",")
		if joined != "" {
			t.Fatalf("request %d: expected no fabricated upstream User-Agent under passthrough when caller omitted/blanked User-Agent, but upstream received User-Agent=%q",
				i+1, joined)
		}
	}
}

// ── Verified-Safe Attack Surface Tests ───────────────────────────────────

func TestSafe_ValidateSurfaceOriginRejectsClassicSSRFAndURLConfusion(t *testing.T) {
	ops, err := SelectProviderOperations(ProviderOpenAI, "openai.v1.chat-completions")
	if err != nil {
		t.Fatal(err)
	}
	rejected := []string{
		"",
		" https://api.openai.com",
		"https://api.openai.com ",
		"https://169.254.169.254",
		"https://[::ffff:169.254.169.254]",
		"https://[fe80::1]",
		"https://[fe80::1%25eth0]",
		"https://[ff02::1]",
		"http://0.0.0.0:8080",
		"http://[::]:8080",
		"https://0.0.0.0",
		"https://[::]",
		"https://localhost.",
		"https://.api.openai.com",
		"https://api..openai.com",
		"http://foo.localhost",
		"http://api.openai.com",
		"https://user:pass@api.openai.com",
		"https://api.openai.com:",
		"https://api.openai.com:0",
		"https://api.openai.com:0443",
		"https://api.openai.com:65536",
		"https://api.openai.com/v1",
		"https://api.openai.com?x=1",
		"https://api.openai.com#frag",
		"https://api.openai.com\\@evil.com",
		"wss://api.openai.com",
		"ftp://api.openai.com",
	}
	for _, raw := range rejected {
		s := Surface{
			ID:         "safe-origin",
			Protocol:   ProtocolOpenAIChat,
			Origin:     raw,
			Models:     []string{"gpt-4o"},
			Operations: ops,
			Provider:   &Provider{ID: ProviderOpenAI},
		}
		if err := s.Validate(); err == nil {
			t.Fatalf("expected Surface.Validate() to reject origin %q", raw)
		}
	}

	// Plain HTTP on 127.0.0.2 is rejected by NewGateway unless AllowHTTPForTests is explicitly true.
	loopbackHTTP := Surface{
		ID:         "loopback-http",
		Protocol:   ProtocolOpenAIChat,
		Origin:     "http://127.0.0.2:8080",
		Models:     []string{"gpt-4o"},
		Operations: ops,
		Provider:   &Provider{ID: ProviderOpenAI},
	}
	if _, err := NewGateway(loopbackHTTP, Options{
		HTTPClient:        &http.Client{},
		AllowHTTPForTests: false,
		Credential:        NoCredential(),
		Context: func(*http.Request) (contracts.RequestContext, error) {
			return contracts.RequestContext{}, nil
		},
		Authorize: func(context.Context, contracts.RequestContext, Surface, Operation, Metadata) error { return nil },
	}); err == nil {
		t.Fatal("expected NewGateway to reject http://127.0.0.2:8080 when AllowHTTPForTests is false")
	}
}

func TestSafe_BasePathAndAPIVersionRejectTraversalAndHostOverride(t *testing.T) {
	anthropicOps, err := SelectProviderOperations(ProviderAnthropic, "anthropic.messages")
	if err != nil {
		t.Fatal(err)
	}
	badBasePaths := []string{
		"/../../admin",
		"/a/../admin",
		"//evil.com",
		"/\\evil.com",
		"/%2e%2e/admin",
		"v1",
		"/v1/",
		"/v1?key=x",
		"/v1#frag",
		"/v1/a/b/c/d",
		"/v1\r\nX-Injected: 1",
	}
	for _, bp := range badBasePaths {
		s := Surface{
			ID:         "bad-bp",
			Protocol:   ProtocolAnthropicMessages,
			Origin:     "https://api.anthropic.com",
			Models:     []string{"claude-sonnet-4-5"},
			Operations: anthropicOps,
			Provider: &Provider{
				ID:               ProviderAnthropic,
				AnthropicVersion: "2023-06-01",
				BasePath:         bp,
			},
		}
		if err := s.Validate(); err == nil {
			t.Fatalf("expected Provider.BasePath %q to be rejected", bp)
		}
	}

	googleOps, err := SelectOperations("models.generateContent")
	if err != nil {
		t.Fatal(err)
	}
	badVersions := []string{
		"",
		"v1/../admin",
		"v1..2",
		"v1?key=1",
		"v1#frag",
		"v1%2fadmin",
		"v1/admin",
		"v1\\admin",
		"v1:admin",
		"v1@evil",
		"v1\x00",
		"v1\r\n",
		"1.0",
		"v1" + strings.Repeat("a", 40),
	}
	for _, ver := range badVersions {
		gs := Surface{
			ID:         "bad-ver",
			Protocol:   "google-genai",
			Origin:     "https://aiplatform.googleapis.com",
			APIVersion: ver,
			Project:    "proj",
			Location:   "us-central1",
			Publisher:  "google",
			Models:     []string{"gemini-2.5-pro"},
			Operations: googleOps,
		}
		if err := gs.Validate(); err == nil {
			t.Fatalf("expected Google Surface.APIVersion %q to be rejected", ver)
		}
	}

	azureOps, err := SelectProviderOperations(ProviderAzureOpenAI, "azure.deployments.chat-completions")
	if err != nil {
		t.Fatal(err)
	}
	for _, ver := range []string{"", "2024-10-21/../admin", "2024-10-21&extra=1", "2024-10-21?x=1", "2024-10-21#f", "2024-10-21%00", "v1"} {
		as := Surface{
			ID:         "bad-az-ver",
			Protocol:   ProtocolOpenAIChat,
			Origin:     "https://example.openai.azure.com",
			Models:     []string{"dep-1"},
			Operations: azureOps,
			Provider:   &Provider{ID: ProviderAzureOpenAI, APIVersion: ver},
		}
		if err := as.Validate(); err == nil {
			t.Fatalf("expected Azure Provider.APIVersion %q to be rejected", ver)
		}
	}
}

func TestSafe_SurfaceLimitsBoundsAndMaxStreamSecondsEnforcement(t *testing.T) {
	ops, err := SelectProviderOperations(ProviderOpenAI, "openai.v1.chat-completions")
	if err != nil {
		t.Fatal(err)
	}
	badLimits := []SurfaceLimits{
		{MaxBodyBytes: -1},
		{MaxBodyBytes: math.MinInt64},
		{MaxBodyBytes: MaxMaxBodyBytes + 1},
		{MaxSSEFrameBytes: -1},
		{MaxSSEFrameBytes: MaxMaxSSEFrameBytes + 1},
		{MaxSSEFrameBytes: 1 << 40},
		{MaxStreamSeconds: -1},
		{MaxStreamSeconds: MaxMaxStreamSeconds + 1},
	}
	for _, lim := range badLimits {
		l := lim
		s := Surface{
			ID:         "bad-lim",
			Protocol:   ProtocolOpenAIChat,
			Origin:     "https://api.openai.com",
			Models:     []string{"gpt-4o"},
			Operations: ops,
			Provider:   &Provider{ID: ProviderOpenAI},
			Limits:     &l,
		}
		if err := s.Validate(); err == nil {
			t.Fatalf("expected invalid SurfaceLimits %+v to fail Validate()", lim)
		}
	}

	// Verify MaxStreamSeconds=1 terminates a stalled upstream SSE stream within ~1s.
	streamCanceled := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
		close(streamCanceled)
	}))
	defer upstream.Close()

	s := Surface{
		ID:         "stream-timeout",
		Protocol:   ProtocolOpenAIChat,
		Origin:     upstream.URL,
		Models:     []string{"gpt-4o"},
		Operations: ops,
		Provider:   &Provider{ID: ProviderOpenAI, StreamUsage: StreamUsageOff},
		Limits:     &SurfaceLimits{MaxStreamSeconds: 1},
	}
	var lease *recordExecutionLease
	gw, err := NewGateway(s, Options{
		HTTPClient:        upstream.Client(),
		AllowHTTPForTests: true,
		Credential:        NoCredential(),
		Context: func(*http.Request) (contracts.RequestContext, error) {
			return contracts.RequestContext{Version: contracts.Version, TenantID: "t1", RequestID: "r1", PrincipalID: "u1", ResourceID: "stream-timeout"}, nil
		},
		Authorize: func(context.Context, contracts.RequestContext, Surface, Operation, Metadata) error { return nil },
		Execution: ExecutionPreparerFunc(func(context.Context, ExecutionRequest) (execution.Lease, error) {
			lease = &recordExecutionLease{}
			return lease, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	rec := httptest.NewRecorder()
	gw.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o","messages":[],"stream":true}`)))
	elapsed := time.Since(start)
	if elapsed > 4*time.Second {
		t.Fatalf("expected MaxStreamSeconds=1 to cancel stream promptly, took %s", elapsed)
	}
	<-streamCanceled
	lease.mu.Lock()
	res := lease.result
	lease.mu.Unlock()
	if res.Terminal || res.Err == nil {
		t.Fatalf("expected canceled SSE stream lease to record non-terminal error, got %+v", res)
	}
}

func TestSafe_BusinessAICodeUserAgentHeaderControlCharsAndPolicyValidation(t *testing.T) {
	ops, err := SelectOperations(BusinessAICodeGenerateOperation)
	if err != nil {
		t.Fatal(err)
	}
	base := Surface{
		ID:         "baic-safe-ua",
		Protocol:   ProtocolBusinessAICode,
		Origin:     "https://businessaicode.googleapis.com",
		APIVersion: "v1beta",
		Project:    "ge-prod",
		Location:   "global",
		Models:     []string{"gemini-2.5-pro"},
		Operations: ops,
	}

	// Control characters: \x00..\x1f (including \r, \n, \t) and \x7f, plus >512 bytes.
	var badControlStrings []string
	for b := 0; b < 0x20; b++ {
		badControlStrings = append(badControlStrings, "agent"+string(rune(b))+"v1")
	}
	badControlStrings = append(badControlStrings, "agent\x7fv1", "agent\x80v1", strings.Repeat("a", 513), "   ")

	for _, bad := range badControlStrings {
		s1 := cloneSurface(base)
		s1.BusinessAICode = &BusinessAICodeConfig{UserTier: "gcp-ge-plus-tier", ClientUserAgent: bad}
		if err := s1.Validate(); err == nil {
			t.Fatalf("expected ClientUserAgent %q to fail Validate()", bad)
		}
		s2 := cloneSurface(base)
		s2.BusinessAICode = &BusinessAICodeConfig{
			UserTier:                   "gcp-ge-plus-tier",
			ClientUserAgent:            "antigravity/1.0 (auth_method=gcp)",
			UserAgentPolicy:            UserAgentPolicyRequireSubstring,
			RequiredUserAgentSubstring: bad,
		}
		if err := s2.Validate(); err == nil {
			t.Fatalf("expected RequiredUserAgentSubstring %q to fail Validate()", bad)
		}
	}

	for _, badPolicy := range []string{"unknown", "PASSTHROUGH", "Require_Substring", "reject", "strip"} {
		s := cloneSurface(base)
		s.BusinessAICode = &BusinessAICodeConfig{
			UserTier:        "gcp-ge-plus-tier",
			ClientUserAgent: "antigravity/1.0",
			UserAgentPolicy: badPolicy,
		}
		if err := s.Validate(); err == nil {
			t.Fatalf("expected unknown UserAgentPolicy %q to fail Validate()", badPolicy)
		}
	}

	// Runtime enforcement: control chars and duplicate User-Agent headers fail closed (400),
	// and auth_method= manipulation lacking the required substring is overwritten by ClientUserAgent.
	s := cloneSurface(base)
	s.BusinessAICode = &BusinessAICodeConfig{
		UserTier:                   "gcp-ge-plus-tier",
		ClientUserAgent:            "antigravity/cli/1.2.15 (aidev_client; auth_method=gcp)",
		UserAgentPolicy:            UserAgentPolicyRequireSubstring,
		RequiredUserAgentSubstring: "auth_method=gcp",
	}

	inSpoof := http.Header{}
	inSpoof.Set("User-Agent", "antigravity/cli/1.2.15 (aidev_client; auth_method=apikey)")
	outSpoof := forwardRequestHeaders(inSpoof)
	if err := applyBusinessAICodeHeaders(s, outSpoof, inSpoof); err != nil {
		t.Fatalf("unexpected error on spoofed auth_method: %v", err)
	}
	if got := outSpoof.Get("User-Agent"); got != s.BusinessAICode.ClientUserAgent {
		t.Fatalf("expected spoofed auth_method User-Agent to be rewritten to %q, got %q", s.BusinessAICode.ClientUserAgent, got)
	}

	inMulti := http.Header{"User-Agent": {"antigravity/1.0 (auth_method=gcp)", "evil/2.0"}}
	if err := applyBusinessAICodeHeaders(s, forwardRequestHeaders(inMulti), inMulti); err == nil {
		t.Fatal("expected multiple User-Agent headers to be rejected")
	}

	inCRLF := http.Header{"User-Agent": {"antigravity/1.0\r\nX-Injected: 1"}}
	if err := applyBusinessAICodeHeaders(s, forwardRequestHeaders(inCRLF), inCRLF); err == nil {
		t.Fatal("expected CRLF in inbound User-Agent to be rejected")
	}
}
