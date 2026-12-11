package envoylite

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	typev3 "github.com/envoyproxy/go-control-plane/envoy/type/v3"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// TestEnvoyProxyIntegration qualifies the generated config against the actual
// Envoy binary, including filter order and bytes released to either side. CI
// explicitly enables it with the renderer's Envoy image. An enabled test must
// fail, not skip, if Docker or the image is unavailable.
func TestEnvoyProxyIntegration(t *testing.T) {
	image := os.Getenv("AIPLEX_TEST_ENVOY_IMAGE")
	if image == "" {
		t.Skip("set AIPLEX_TEST_ENVOY_IMAGE to a locally pulled Envoy image to run the Docker-backed ingress qualification")
	}
	if runtime.GOOS != "linux" {
		t.Fatal("Envoy integration uses Linux Docker --network host")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Fatalf("AIPLEX_TEST_ENVOY_IMAGE was set but Docker is unavailable: %v", err)
	}

	observed := &proxyObservations{}
	backend := httptest.NewServer(http.HandlerFunc(observed.serveBackend))
	t.Cleanup(backend.Close)
	authz := httptest.NewServer(http.HandlerFunc(observed.serveAuthz))
	t.Cleanup(authz.Close)
	processorListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	processor := grpc.NewServer()
	extprocv3.RegisterExternalProcessorServer(processor, &fixtureProcessor{observed: observed})
	go func() { _ = processor.Serve(processorListener) }()
	t.Cleanup(func() { processor.Stop(); _ = processorListener.Close() })

	port, adminPort := availableProxyPorts(t)
	_, _, bundle := decodeBootstrap(t, Request{
		Name: "integration", ListenPort: port, AdminPort: adminPort,
		AIPlexUpstream: backend.URL, AuthzMode: "aiplex-api", AuthzUpstream: authz.URL,
		RequireAccessPoint: true, AccessPointID: "engineering",
		ExternalProcessing: &ExternalProcessing{
			Upstream: "http://" + processorListener.Addr().String(), TimeoutMS: 750,
			MaxBodyBytes: 1 << 20, ResponseMode: ResponseBuffer,
		},
	})
	container := startDockerEnvoy(t, image, bundle.Artifacts[0].Content, adminPort)

	transport := &http.Transport{Proxy: nil, DisableKeepAlives: true}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	do := func(t *testing.T, method, path, body string, authorization ...string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(method, base+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		for key, value := range fixtureCredentialHeaders {
			req.Header.Set(key, value)
		}
		if len(authorization) > 0 {
			req.Header.Set("Authorization", authorization[0])
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("Envoy request %s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		if err != nil {
			t.Fatalf("Envoy response %s %s: %v; bytes=%q", method, path, err, data)
		}
		return resp.StatusCode, string(data)
	}
	const modelPath = "/ap/engineering/v1/messages"

	t.Run("large_prompt_and_credential_isolation", func(t *testing.T) {
		body := `{"model":"fixture","messages":[{"role":"user","content":"` + strings.Repeat("p", 128<<10) + `"}]}`
		query := "?key=fixture-query-key&access_token=fixture-query-access&custom=fixture-query-custom"
		code, response := do(t, http.MethodPost, modelPath+query, body)
		if code != http.StatusOK || response != "allowed-model-response" {
			t.Fatalf("large prompt was not admitted intact: status=%d body=%q", code, response)
		}
		s := observed.snapshot()
		if len(s.authzBodies) != 1 || s.authzBodies[0] != "" {
			t.Fatalf("body-independent ext_authz received prompt bytes: lengths=%v", bodyLengths(s.authzBodies))
		}
		if len(s.authzTargets) != 1 || s.authzTargets[0] != "POST /internal/envoy/authorize"+modelPath {
			t.Fatalf("ext_authz did not preserve the original method and prepend its mounted prefix: %v", s.authzTargets)
		}
		if len(s.backendBodies) != 1 || s.backendBodies[0] != body || len(s.inspectedRequests) != 1 || s.inspectedRequests[0] != body {
			t.Fatal("provider or processor did not receive the complete >64KiB prompt")
		}
		if len(s.inspectedResponses) != 1 || s.inspectedResponses[0] != response {
			t.Fatal("configured response inspection did not receive the provider response")
		}
		if len(s.headerSamples) < 2 {
			t.Fatal("request and response headers were not processed")
		}
		for _, headers := range s.headerSamples {
			for key := range headers {
				if _, forbidden := fixtureCredentialHeaders[http.CanonicalHeaderKey(key)]; forbidden || strings.EqualFold(key, "set-cookie") || key == ":path" {
					t.Errorf("credential/identity header was sent to the processor: %s", key)
				}
			}
		}
		if s.headerSamples[0][":method"] != "POST" || s.headerSamples[0]["content-type"] != "application/json" {
			t.Fatal("safe protocol metadata was not available to the processor")
		}
		for _, message := range s.inspectorMessages {
			for _, secret := range fixtureSecretMarkers(modelPath) {
				if strings.Contains(message, secret) {
					t.Errorf("processor message exposed credential/full-URL information %q", secret)
				}
			}
		}
	})

	t.Run("access_log_omits_credentials_and_query", func(t *testing.T) {
		// Wait for a real parsed access record so an empty or unflushed log
		// cannot make credential-isolation checks pass vacuously. All canaries
		// were supplied in the preceding HTTP request, never Docker arguments
		// or the mounted config.
		logs := waitForEnvoyAccessLog(t, container, http.MethodPost, http.StatusOK)
		for _, secret := range fixtureSecretMarkers(modelPath) {
			if strings.Contains(logs, secret) {
				t.Errorf("Envoy access log exposed credential/full-URL information %q", secret)
			}
		}
	})

	t.Run("original_get_method_reaches_mounted_authz_prefix", func(t *testing.T) {
		const path = "/ap/engineering/v1beta/models"
		if code, _ := do(t, http.MethodGet, path, ""); code != http.StatusOK {
			t.Fatalf("GET model discovery could not pass original-method HTTP authz: %d", code)
		}
		s := observed.snapshot()
		if s.authzTargets[len(s.authzTargets)-1] != "GET /internal/envoy/authorize"+path {
			t.Fatalf("wrong GET authz endpoint: %v", s.authzTargets)
		}
	})

	t.Run("identity_denial_precedes_content_processing", func(t *testing.T) {
		before := observed.snapshot()
		code, _ := do(t, http.MethodPost, modelPath, `{"prompt":"unauthorized"}`, "Bearer rejected-fixture")
		after := observed.snapshot()
		if code != http.StatusForbidden || len(after.backendBodies) != len(before.backendBodies) || len(after.headerSamples) != len(before.headerSamples) {
			t.Fatal("identity-denied request reached the processor or provider")
		}
	})

	t.Run("request_denial_never_reaches_provider", func(t *testing.T) {
		before := observed.snapshot()
		code, body := do(t, http.MethodPost, modelPath, `{"prompt":"deny-request"}`)
		if code != http.StatusForbidden || body != fixtureDeniedBody {
			t.Fatalf("request denial status=%d body=%q", code, body)
		}
		after := observed.snapshot()
		if len(after.backendBodies) != len(before.backendBodies) || len(after.inspectedRequests) != len(before.inspectedRequests)+1 {
			t.Fatal("denied prompt reached provider, or processor did not inspect it")
		}
	})

	t.Run("response_denial_releases_no_provider_bytes", func(t *testing.T) {
		before := observed.snapshot()
		code, body := do(t, http.MethodPost, modelPath, `{"prompt":"deny-response"}`)
		// The backend flushes protected content in two writes. A buffering bug
		// exposes those bytes even if the final status or stream later changes.
		if code != http.StatusForbidden || body != fixtureDeniedBody {
			t.Fatalf("protected provider response escaped inspection: status=%d body=%q", code, body)
		}
		after := observed.snapshot()
		if len(after.backendBodies) != len(before.backendBodies)+1 || len(after.inspectedResponses) != len(before.inspectedResponses)+1 {
			t.Fatal("response-denial test did not exercise provider and response processor")
		}
		if !strings.Contains(after.inspectedResponses[len(after.inspectedResponses)-1], fixtureProtectedResponse) {
			t.Fatal("processor did not inspect the protected response")
		}
	})

	t.Run("access_point_only_routes", func(t *testing.T) {
		before := observed.snapshot()
		for _, path := range []string{"/api/v1/llm/native/surface/v1/messages", "/llm/v1/messages", "/ap/other/v1/messages", "/ap/engineering-other/v1/messages"} {
			code, _ := do(t, http.MethodPost, path, `{"prompt":"must-not-dispatch"}`)
			if code != http.StatusForbidden {
				t.Errorf("non-AP or wrong AP route %s returned %d", path, code)
			}
		}
		after := observed.snapshot()
		if len(after.backendBodies) != len(before.backendBodies) || len(after.headerSamples) != len(before.headerSamples) {
			t.Fatal("rejected route reached provider or content processor")
		}
	})

	t.Run("health_exceptions_are_exact_and_uninspected", func(t *testing.T) {
		before := observed.snapshot()
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			for _, path := range []string{"/healthz", "/readyz"} {
				if code, _ := do(t, method, path, ""); code != http.StatusOK {
					t.Errorf("health %s %s returned %d", method, path, code)
				}
			}
		}
		after := observed.snapshot()
		if after.healthCalls != before.healthCalls+4 || len(after.authzBodies) != len(before.authzBodies) || len(after.headerSamples) != len(before.headerSamples) {
			t.Fatal("exact health probes were authorized/inspected or did not reach health handler")
		}
		for _, tc := range []struct{ method, path string }{{http.MethodPost, "/healthz"}, {http.MethodPost, "/readyz"}, {http.MethodGet, "/healthz/extra"}, {http.MethodGet, "/readyz-evil"}} {
			if code, _ := do(t, tc.method, tc.path, ""); code != http.StatusForbidden {
				t.Errorf("non-health request %s %s returned %d", tc.method, tc.path, code)
			}
		}
		final := observed.snapshot()
		if final.healthCalls != after.healthCalls || len(final.backendBodies) != len(after.backendBodies) || len(final.headerSamples) != len(after.headerSamples) {
			t.Fatal("health-prefix or wrong-method request bypassed the guarded route")
		}
	})

	t.Run("processor_outage_fails_closed", func(t *testing.T) {
		processor.Stop()
		_ = processorListener.Close()
		before := observed.snapshot()
		code, _ := do(t, http.MethodPost, modelPath, `{"prompt":"processor-is-down"}`)
		if code < 500 || code > 599 || len(observed.snapshot().backendBodies) != len(before.backendBodies) {
			t.Fatalf("processor outage dispatched to provider or returned nonfailure status %d", code)
		}
		if healthCode, _ := do(t, http.MethodGet, "/healthz", ""); healthCode != http.StatusOK {
			t.Fatalf("health incorrectly depends on content processor: %d", healthCode)
		}
	})
}

const fixtureDeniedBody = "inspection-denied"
const fixtureProtectedResponse = "protected-response-first-fragment"

var fixtureCredentialHeaders = map[string]string{
	"Authorization":            "Bearer fixture-caller-credential",
	"Proxy-Authorization":      "Bearer fixture-proxy-credential",
	"Cookie":                   "fixture-session=secret",
	"X-Api-Key":                "fixture-api-key",
	"X-Goog-Api-Key":           "fixture-google-key",
	"Api-Key":                  "fixture-azure-key",
	"X-Goog-Iap-Jwt-Assertion": "fixture-iap-assertion",
	"X-Aiplex-Tenant":          "untrusted-tenant",
	"X-Jwt-Sub":                "untrusted-principal",
}

func fixtureSecretMarkers(modelPath string) []string {
	markers := []string{"fixture-query-key", "fixture-query-access", "fixture-query-custom", "fixture-upstream-session", modelPath}
	for _, value := range fixtureCredentialHeaders {
		markers = append(markers, value, strings.TrimPrefix(value, "Bearer "))
	}
	return markers
}

type proxySnapshot struct {
	authzBodies, authzTargets, backendBodies, inspectedRequests, inspectedResponses []string
	inspectorMessages                                                               []string
	headerSamples                                                                   []map[string]string
	healthCalls                                                                     int
}

type proxyObservations struct {
	mu sync.Mutex
	proxySnapshot
}

func (o *proxyObservations) snapshot() proxySnapshot {
	o.mu.Lock()
	defer o.mu.Unlock()
	s := o.proxySnapshot
	s.authzBodies = append([]string(nil), s.authzBodies...)
	s.authzTargets = append([]string(nil), s.authzTargets...)
	s.backendBodies = append([]string(nil), s.backendBodies...)
	s.inspectedRequests = append([]string(nil), s.inspectedRequests...)
	s.inspectedResponses = append([]string(nil), s.inspectedResponses...)
	s.headerSamples = append([]map[string]string(nil), s.headerSamples...)
	s.inspectorMessages = append([]string(nil), s.inspectorMessages...)
	return s
}

func (o *proxyObservations) serveAuthz(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "invalid authz request", http.StatusBadRequest)
		return
	}
	o.mu.Lock()
	o.authzBodies = append(o.authzBodies, string(body))
	o.authzTargets = append(o.authzTargets, r.Method+" "+r.URL.Path)
	o.mu.Unlock()
	if !strings.HasPrefix(r.URL.Path, "/internal/envoy/authorize/") {
		http.NotFound(w, r)
		return
	}
	if r.Header.Get("Authorization") != fixtureCredentialHeaders["Authorization"] {
		http.Error(w, "identity-denied", http.StatusForbidden)
		return
	}
	w.Header().Set("X-Jwt-Sub", "verified-fixture-principal")
	w.Header().Set("X-Aiplex-Tenant", "verified-fixture-tenant")
	w.WriteHeader(http.StatusOK)
}

func (o *proxyObservations) serveBackend(w http.ResponseWriter, r *http.Request) {
	if (r.Method == http.MethodGet || r.Method == http.MethodHead) && (r.URL.Path == "/healthz" || r.URL.Path == "/readyz") {
		o.mu.Lock()
		o.healthCalls++
		o.mu.Unlock()
		_, _ = io.WriteString(w, "healthy")
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "invalid provider request", http.StatusBadRequest)
		return
	}
	o.mu.Lock()
	o.backendBodies = append(o.backendBodies, string(body))
	o.mu.Unlock()
	w.Header().Set("Set-Cookie", "fixture-upstream-session=secret")
	if strings.Contains(string(body), "deny-response") {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: "+fixtureProtectedResponse+"\n\n")
		w.(http.Flusher).Flush()
		_, _ = io.WriteString(w, "data: protected-response-second-fragment\n\n")
		return
	}
	_, _ = io.WriteString(w, "allowed-model-response")
}

type fixtureProcessor struct {
	extprocv3.UnimplementedExternalProcessorServer
	observed *proxyObservations
}

func (p *fixtureProcessor) Process(stream extprocv3.ExternalProcessor_ProcessServer) error {
	for {
		req, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		p.observed.mu.Lock()
		// Text-format protobuf keeps ASCII raw_value bytes readable; JSON would
		// base64-encode them and hide a credential leak from substring checks.
		p.observed.inspectorMessages = append(p.observed.inspectorMessages, req.String())
		p.observed.mu.Unlock()
		response := &extprocv3.ProcessingResponse{}
		common := &extprocv3.CommonResponse{Status: extprocv3.CommonResponse_CONTINUE}
		switch part := req.Request.(type) {
		case *extprocv3.ProcessingRequest_RequestHeaders:
			p.recordHeaders(part.RequestHeaders.Headers)
			response.Response = &extprocv3.ProcessingResponse_RequestHeaders{RequestHeaders: &extprocv3.HeadersResponse{Response: common}}
		case *extprocv3.ProcessingRequest_ResponseHeaders:
			p.recordHeaders(part.ResponseHeaders.Headers)
			response.Response = &extprocv3.ProcessingResponse_ResponseHeaders{ResponseHeaders: &extprocv3.HeadersResponse{Response: common}}
		case *extprocv3.ProcessingRequest_RequestBody:
			body := string(part.RequestBody.Body)
			p.observed.mu.Lock()
			p.observed.inspectedRequests = append(p.observed.inspectedRequests, body)
			p.observed.mu.Unlock()
			if strings.Contains(body, "deny-request") {
				return stream.Send(denyProcessingResponse())
			}
			response.Response = &extprocv3.ProcessingResponse_RequestBody{RequestBody: &extprocv3.BodyResponse{Response: common}}
		case *extprocv3.ProcessingRequest_ResponseBody:
			body := string(part.ResponseBody.Body)
			p.observed.mu.Lock()
			p.observed.inspectedResponses = append(p.observed.inspectedResponses, body)
			p.observed.mu.Unlock()
			if strings.Contains(body, fixtureProtectedResponse) {
				return stream.Send(denyProcessingResponse())
			}
			response.Response = &extprocv3.ProcessingResponse_ResponseBody{ResponseBody: &extprocv3.BodyResponse{Response: common}}
		default:
			return status.Errorf(codes.InvalidArgument, "unexpected ext_proc event %T", req.Request)
		}
		if err := stream.Send(response); err != nil {
			return err
		}
	}
}

func (p *fixtureProcessor) recordHeaders(h *corev3.HeaderMap) {
	headers := make(map[string]string, len(h.GetHeaders()))
	for _, header := range h.GetHeaders() {
		value := header.Value
		if header.RawValue != nil {
			value = string(header.RawValue)
		}
		headers[strings.ToLower(header.Key)] = value
	}
	p.observed.mu.Lock()
	p.observed.headerSamples = append(p.observed.headerSamples, headers)
	p.observed.mu.Unlock()
}

func denyProcessingResponse() *extprocv3.ProcessingResponse {
	return &extprocv3.ProcessingResponse{Response: &extprocv3.ProcessingResponse_ImmediateResponse{ImmediateResponse: &extprocv3.ImmediateResponse{
		Status: &typev3.HttpStatus{Code: typev3.StatusCode_Forbidden}, Body: []byte(fixtureDeniedBody), Details: "fixture_inspection_denied",
	}}}
}

func bodyLengths(bodies []string) []int {
	lengths := make([]int, len(bodies))
	for i, body := range bodies {
		lengths[i] = len(body)
	}
	return lengths
}

func availableProxyPorts(t *testing.T) (int, int) {
	t.Helper()
	a, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	return a.Addr().(*net.TCPAddr).Port, b.Addr().(*net.TCPAddr).Port
}

func startDockerEnvoy(t *testing.T, image, config string, adminPort int) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "envoy.yaml")
	if err := os.WriteFile(file, []byte(config), 0644); err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("aiplex-envoy-qualification-%d-%d", os.Getpid(), time.Now().UnixNano())
	validateName := name + "-validate"
	t.Cleanup(func() {
		if t.Failed() {
			output, _ := dockerCommand(5*time.Second, "logs", name)
			t.Logf("Envoy container logs:\n%s", output)
		}
		_, _ = dockerCommand(10*time.Second, "rm", "--force", name, validateName)
	})
	mount := "type=bind,source=" + file + ",target=/etc/envoy/envoy.yaml,readonly"
	validated, err := dockerCommand(30*time.Second, "run", "--name", validateName, "--network", "host", "--pull", "never", "--mount", mount, image, "--mode", "validate", "-c", "/etc/envoy/envoy.yaml")
	if err != nil {
		t.Fatalf("actual Envoy rejected generated config: %v\n%s\n%s", err, validated, config)
	}
	t.Logf("validated generated bootstrap with %s: %s", image, strings.TrimSpace(string(validated)))
	output, err := dockerCommand(30*time.Second, "run", "--detach", "--name", name, "--network", "host", "--pull", "never", "--mount", mount, image, "-c", "/etc/envoy/envoy.yaml", "--concurrency", "1", "--log-level", "warning")
	if err != nil {
		t.Fatalf("start Envoy: %v\n%s", err, output)
	}
	transport := &http.Transport{Proxy: nil}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 500 * time.Millisecond}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	timer := time.NewTimer(20 * time.Second)
	defer timer.Stop()
	for {
		resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/ready", adminPort))
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return name
			}
		}
		select {
		case <-timer.C:
			t.Fatal("Envoy admin did not become ready within 20 seconds")
			return ""
		case <-ticker.C:
		}
	}
}

func waitForEnvoyAccessLog(t *testing.T, container, method string, code int) string {
	t.Helper()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	timer := time.NewTimer(6 * time.Second)
	defer timer.Stop()
	for {
		output, err := dockerCommand(2*time.Second, "logs", container)
		if err != nil {
			t.Fatalf("read Envoy logs: %v\n%s", err, output)
		}
		for _, line := range strings.Split(string(output), "\n") {
			var record map[string]any
			if json.Unmarshal([]byte(line), &record) == nil && record["method"] == method && fmt.Sprint(record["status"]) == fmt.Sprint(code) && record["upstream_cluster"] == "aiplex_api" {
				return string(output)
			}
		}
		select {
		case <-timer.C:
			t.Fatal("Envoy did not emit the completed request's structured access record within 6 seconds")
			return ""
		case <-ticker.C:
		}
	}
}

func dockerCommand(timeout time.Duration, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return exec.CommandContext(ctx, "docker", args...).CombinedOutput()
}
