package envoylite

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	authservicev3 "github.com/envoyproxy/go-control-plane/envoy/service/auth/v3"
	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	typev3 "github.com/envoyproxy/go-control-plane/envoy/type/v3"
	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout/extproc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"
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
		if code != http.StatusForbidden || len(after.backendBodies) != len(before.backendBodies) || len(after.inspectedRequests) != len(before.inspectedRequests) {
			t.Fatal("identity-denied request reached the processor or provider")
		}
		// Since Envoy 1.37 the ext_authz local reply also passes through
		// ext_proc's response phase. The processor may see that reply's
		// status, but never the denied request's headers or body.
		for _, headers := range after.headerSamples[len(before.headerSamples):] {
			if _, isRequest := headers[":method"]; isRequest || headers[":status"] != "403" {
				t.Fatalf("identity-denied request headers reached the processor: %v", headers)
			}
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

	t.Run("egress_ext_proc_forward_proxy_preset", func(t *testing.T) {
		runEgressExtProcPresetTest(t, image)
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

var dockerEnvoyBaseID atomic.Int64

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
	baseID := strconv.FormatInt(dockerEnvoyBaseID.Add(1), 10)
	output, err := dockerCommand(30*time.Second, "run", "--detach", "--name", name, "--network", "host", "--pull", "never", "--mount", mount, image, "-c", "/etc/envoy/envoy.yaml", "--base-id", baseID, "--concurrency", "1", "--log-level", "warning")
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

type recordingEgressClient struct {
	mu          sync.Mutex
	seq         int
	evalCallers []extproc.CallerIdentity
	evalReqs    []egresscallout.EvaluateRequest
	settleReqs  []egresscallout.SettleRequest
	settleCh    chan egresscallout.SettleRequest
}

func (c *recordingEgressClient) Evaluate(_ context.Context, caller extproc.CallerIdentity, req egresscallout.EvaluateRequest) (egresscallout.EvaluateResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seq++
	c.evalCallers = append(c.evalCallers, caller)
	c.evalReqs = append(c.evalReqs, req)
	if strings.Contains(string(req.Body), "gpt-4o-exhausted") {
		return egresscallout.EvaluateResponse{
			Decision:          egresscallout.DecisionDeny,
			Code:              "QUOTA_EXCEEDED",
			Message:           "egress quota exceeded",
			RetryAfterSeconds: 60,
		}, nil
	}
	return egresscallout.EvaluateResponse{
		Decision:      egresscallout.DecisionAllow,
		ReservationID: fmt.Sprintf("res-%d", c.seq),
	}, nil
}

func (c *recordingEgressClient) Settle(_ context.Context, _ extproc.CallerIdentity, req egresscallout.SettleRequest) (egresscallout.SettleResponse, error) {
	c.mu.Lock()
	c.settleReqs = append(c.settleReqs, req)
	c.mu.Unlock()
	if c.settleCh != nil {
		select {
		case c.settleCh <- req:
		default:
		}
	}
	return egresscallout.SettleResponse{Settled: true, Decision: egresscallout.DecisionAllow}, nil
}

func (c *recordingEgressClient) evalCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.evalReqs)
}

type egressSpyServer struct {
	extprocv3.UnimplementedExternalProcessorServer
	inner   *extproc.Server
	mu      sync.Mutex
	rawHdrs []map[string]string
}

type egressSpyStream struct {
	extprocv3.ExternalProcessor_ProcessServer
	onReq func(*extprocv3.ProcessingRequest)
}

func (s *egressSpyStream) Recv() (*extprocv3.ProcessingRequest, error) {
	req, err := s.ExternalProcessor_ProcessServer.Recv()
	if err == nil && req != nil {
		s.onReq(req)
	}
	return req, err
}

func (s *egressSpyServer) Process(stream extprocv3.ExternalProcessor_ProcessServer) error {
	wrapped := &egressSpyStream{
		ExternalProcessor_ProcessServer: stream,
		onReq: func(req *extprocv3.ProcessingRequest) {
			hdrs := req.GetRequestHeaders().GetHeaders().GetHeaders()
			if len(hdrs) == 0 {
				return
			}
			m := make(map[string]string, len(hdrs))
			for _, h := range hdrs {
				val := h.GetValue()
				if len(h.GetRawValue()) > 0 {
					val = string(h.GetRawValue())
				}
				m[strings.ToLower(h.GetKey())] = val
			}
			s.mu.Lock()
			s.rawHdrs = append(s.rawHdrs, m)
			s.mu.Unlock()
		},
	}
	return s.inner.Process(wrapped)
}

func (s *egressSpyServer) seenHeader(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := strings.ToLower(name)
	for _, sample := range s.rawHdrs {
		if _, ok := sample[key]; ok {
			return true
		}
	}
	return false
}

func newEphemeralTestIAPSigner(t *testing.T, audience, sub, email string) (jwksJSON, signedJWT string) {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa.GenerateKey: %v", err)
	}
	const kid = "test-iap-key-1"
	jwksDoc := map[string]any{
		"keys": []map[string]any{{
			"kty": "RSA",
			"kid": kid,
			"alg": "RS256",
			"use": "sig",
			"n":   base64.RawURLEncoding.EncodeToString(priv.PublicKey.N.Bytes()),
			"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(priv.PublicKey.E)).Bytes()),
		}},
	}
	jwksBytes, err := json.Marshal(jwksDoc)
	if err != nil {
		t.Fatalf("marshal jwks: %v", err)
	}
	nowUnix := time.Now().Unix()
	hdrBytes, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": kid})
	claimBytes, _ := json.Marshal(map[string]any{
		"iss":   "https://cloud.google.com/iap",
		"aud":   audience,
		"sub":   sub,
		"email": email,
		"iat":   nowUnix - 10,
		"exp":   nowUnix + 300,
	})
	signingInput := base64.RawURLEncoding.EncodeToString(hdrBytes) + "." + base64.RawURLEncoding.EncodeToString(claimBytes)
	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, priv, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatalf("rsa.SignPKCS1v15: %v", err)
	}
	return string(jwksBytes), signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func runEgressExtProcPresetTest(t *testing.T, image string) {
	t.Helper()
	var anthMu sync.Mutex
	var anthHeaders []http.Header
	anthUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		anthMu.Lock()
		anthHeaders = append(anthHeaders, r.Header.Clone())
		anthMu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		chunks := []string{
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":20}}}\n\n",
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"text\":\"hello\"}}\n\n",
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":10}}\n\n",
			"event: message_stop\ndata: {}\n\n",
		}
		for _, chunk := range chunks {
			_, _ = io.WriteString(w, chunk)
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	t.Cleanup(anthUp.Close)

	anthCount := func() int {
		anthMu.Lock()
		defer anthMu.Unlock()
		return len(anthHeaders)
	}
	var oaiCalls, stsCalls atomic.Int32
	oaiUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, _ := io.ReadAll(r.Body)
		oaiCalls.Add(1)
		if strings.Contains(string(bodyBytes), "trigger_upstream_503") {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, "upstream overloaded")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-1","choices":[]}`)
	}))
	t.Cleanup(oaiUp.Close)

	stsUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		stsCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"ok"}`)
	}))
	t.Cleanup(stsUp.Close)

	recClient := &recordingEgressClient{settleCh: make(chan egresscallout.SettleRequest, 16)}
	extSrv, err := extproc.NewServer(recClient, extproc.Config{
		ProxyID:        "envoy-int-egress",
		AccessPointID:  "egress-ap",
		IdentityHeader: "x-corp-assertion",
	})
	if err != nil {
		t.Fatalf("extproc.NewServer: %v", err)
	}
	spySrv := &egressSpyServer{inner: extSrv}
	extLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ext_proc listen: %v", err)
	}
	grpcSrv := grpc.NewServer(grpc.MaxRecvMsgSize(10 << 20))
	extprocv3.RegisterExternalProcessorServer(grpcSrv, spySrv)
	go func() { _ = grpcSrv.Serve(extLn) }()
	t.Cleanup(func() { grpcSrv.Stop(); _ = extLn.Close() })

	overrides := map[string]string{
		"api.anthropic.com":  anthUp.URL,
		"api.openai.com":     oaiUp.URL,
		"sts.googleapis.com": stsUp.URL,
	}
	transport := &http.Transport{Proxy: nil}
	defer transport.CloseIdleConnections()
	httpClient := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	doViaEnvoy := func(port int, host, path, body string, hdrs map[string]string) (int, http.Header, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d%s", port, path), strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		req.Header.Set("Content-Type", "application/json")
		for k, v := range hdrs {
			req.Header.Set(k, v)
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			t.Fatalf("Envoy call %s %s: %v", host, path, err)
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read Envoy body %s: %v", host, err)
		}
		return resp.StatusCode, resp.Header.Clone(), string(raw)
	}

	// Sub-phase 1: AuthzMode="none", no IAP -> exempt STS passes, unlisted host 403, unauthenticated governed host 401.
	p1Port, p1Admin := availableProxyPorts(t)
	bundle1, err := Render(Request{
		Name:           "egress-phase1",
		Mode:           ModeStandalone,
		ListenPort:     p1Port,
		AdminPort:      p1Admin,
		AIPlexUpstream: "http://127.0.0.1:8080",
		AuthzMode:      "none",
		EgressProxy: &EgressProxy{
			ExtProcUpstream:   "http://" + extLn.Addr().String(),
			IdentityHeader:    "x-corp-assertion",
			UpstreamOverrides: overrides,
		},
	})
	if err != nil {
		t.Fatalf("Render phase 1: %v", err)
	}
	extractEnvoyYAML := func(b Bundle) string {
		for _, a := range b.Artifacts {
			if a.Path == "envoy.yaml" {
				return a.Content
			}
		}
		t.Fatalf("rendered bundle missing envoy.yaml artifact: %+v", b.Artifacts)
		return ""
	}
	startDockerEnvoy(t, image, extractEnvoyYAML(bundle1), p1Admin)

	if code, _, _ := doViaEnvoy(p1Port, "sts.googleapis.com", "/v1/token", `{}`, nil); code != http.StatusOK || stsCalls.Load() != 1 || recClient.evalCount() != 0 {
		t.Fatalf("phase 1 exempt STS: code=%d stsCalls=%d evalCount=%d", code, stsCalls.Load(), recClient.evalCount())
	}
	if code, _, _ := doViaEnvoy(p1Port, "unlisted.example.com", "/v1/messages", `{}`, nil); code != http.StatusForbidden || recClient.evalCount() != 0 || oaiCalls.Load() != 0 {
		t.Fatalf("phase 1 unlisted host: code=%d evalCount=%d oaiCalls=%d", code, recClient.evalCount(), oaiCalls.Load())
	}
	if code, _, _ := doViaEnvoy(p1Port, "api.anthropic.com", "/v1/messages", `{"model":"claude-sonnet-4-6","stream":true}`, nil); code != http.StatusUnauthorized || anthCount() != 0 {
		t.Fatalf("phase 1 unauthenticated Anthropic: code=%d anthCalls=%d", code, anthCount())
	}

	// Sub-phase 2: EnableIAP=true (unmodified YAML validated first, then remote_jwks swapped for runtime ephemeral RSA-2048 local_jwks).
	const iapAudience = "/projects/1/global/backendServices/2"
	p2Port, p2Admin := availableProxyPorts(t)
	unmodBundle, err := Render(Request{
		Name:           "egress-phase2",
		Mode:           ModeStandalone,
		ListenPort:     p2Port,
		AdminPort:      p2Admin,
		AIPlexUpstream: "http://127.0.0.1:8080",
		AuthzMode:      "none",
		EnableIAP:      true,
		IAPAudience:    iapAudience,
		EgressProxy: &EgressProxy{
			ExtProcUpstream:   "http://" + extLn.Addr().String(),
			IdentityHeader:    "x-corp-assertion",
			UpstreamOverrides: overrides,
		},
	})
	if err != nil {
		t.Fatalf("Render phase 2: %v", err)
	}
	unmodYAML := extractEnvoyYAML(unmodBundle)
	unmodFile := filepath.Join(t.TempDir(), "envoy-unmod.yaml")
	if err := os.WriteFile(unmodFile, []byte(unmodYAML), 0644); err != nil {
		t.Fatal(err)
	}
	unmodValidate := fmt.Sprintf("aiplex-envoy-egress-unmod-%d-%d", os.Getpid(), time.Now().UnixNano())
	t.Cleanup(func() { _, _ = dockerCommand(5*time.Second, "rm", "--force", unmodValidate) })
	unmodMount := "type=bind,source=" + unmodFile + ",target=/etc/envoy/envoy.yaml,readonly"
	if out, vErr := dockerCommand(30*time.Second, "run", "--name", unmodValidate, "--network", "host", "--pull", "never", "--mount", unmodMount, image, "--mode", "validate", "-c", "/etc/envoy/envoy.yaml"); vErr != nil {
		t.Fatalf("Envoy rejected unmodified EnableIAP egress YAML: %v\n%s\n%s", vErr, out, unmodYAML)
	}

	jwksJSON, iapJWT := newEphemeralTestIAPSigner(t, iapAudience, "alice", "alice@example.com")
	const remoteJWKSBlock = "                          remote_jwks:\n                            http_uri:\n                              uri: \"https://www.gstatic.com/iap/verify/public_key-jwk\"\n                              cluster: google_iap_jwks\n                              timeout: 5s\n                            cache_duration: 300s\n"
	localYAML := strings.Replace(unmodYAML, remoteJWKSBlock, "                          local_jwks:\n                            inline_string: "+strconv.Quote(jwksJSON)+"\n", 1)
	if localYAML == unmodYAML {
		t.Fatal("failed to substitute remote_jwks with local_jwks in egress bootstrap YAML")
	}
	startDockerEnvoy(t, image, localYAML, p2Admin)

	// (a) Anthropic SSE with valid IAP JWT + native x-api-key + corp assertion + spoofed x-jwt-sub.
	code, _, body := doViaEnvoy(p2Port, "api.anthropic.com", "/v1/messages",
		`{"model":"claude-sonnet-4-6","stream":true,"max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`,
		map[string]string{
			"X-Goog-Iap-Jwt-Assertion": iapJWT,
			"X-Api-Key":                "native-anth-secret",
			"X-Corp-Assertion":         "corp-tok",
			"X-Jwt-Sub":                "spoofed-sub",
		})
	if code != http.StatusOK || !strings.Contains(body, "message_delta") {
		t.Fatalf("phase 2 Anthropic SSE failed: code=%d body=%s", code, body)
	}
	recClient.mu.Lock()
	lastCaller := recClient.evalCallers[len(recClient.evalCallers)-1]
	recClient.mu.Unlock()
	if lastCaller.PrincipalID != "alice" || lastCaller.BearerToken != "corp-tok" {
		t.Fatalf("unexpected verified ext_proc caller identity: %+v", lastCaller)
	}
	if spySrv.seenHeader("x-api-key") {
		t.Fatal("security violation: x-api-key reached ext_proc on the wire")
	}
	anthMu.Lock()
	if len(anthHeaders) != 1 || anthHeaders[0].Get("X-Api-Key") != "native-anth-secret" || anthHeaders[0].Get("X-Corp-Assertion") != "" || anthHeaders[0].Get("X-Jwt-Sub") != "" || anthHeaders[0].Get("X-Goog-Iap-Jwt-Assertion") != "" {
		anthMu.Unlock()
		t.Fatalf("unexpected Anthropic upstream headers: %+v", anthHeaders)
	}
	anthMu.Unlock()

	settleTimer := time.NewTimer(5 * time.Second)
	defer settleTimer.Stop()
	var settled egresscallout.SettleRequest
	select {
	case settled = <-recClient.settleCh:
	case <-settleTimer.C:
		t.Fatal("timed out waiting for ext_proc Settle after SSE completion")
	}
	if settled.ObservedUsage == nil || settled.ObservedUsage.InputTokens == nil || *settled.ObservedUsage.InputTokens != 20 || settled.ObservedUsage.OutputTokens == nil || *settled.ObservedUsage.OutputTokens != 10 {
		t.Fatalf("unexpected settled Anthropic SSE usage: %+v", settled.ObservedUsage)
	}

	// (b) Quota-exhausted OpenAI model -> 429 + Retry-After + X-Should-Retry=false + 0 upstream hits.
	code, hdrs, body := doViaEnvoy(p2Port, "api.openai.com", "/v1/chat/completions",
		`{"model":"gpt-4o-exhausted","messages":[{"role":"user","content":"hi"}]}`,
		map[string]string{"X-Goog-Iap-Jwt-Assertion": iapJWT})
	if code != http.StatusTooManyRequests || hdrs.Get("Retry-After") != "60" || hdrs.Get("X-Should-Retry") != "false" || !strings.Contains(body, "insufficient_quota") || oaiCalls.Load() != 0 {
		t.Fatalf("phase 2 OpenAI 429 mismatch: code=%d hdrs=%+v body=%s oaiCalls=%d", code, hdrs, body, oaiCalls.Load())
	}

	// (c) Exempt auth host (sts.googleapis.com) with NO IAP JWT -> still 200 and zero ext_proc Evaluate calls.
	evalBeforeSTS := recClient.evalCount()
	if code, _, _ := doViaEnvoy(p2Port, "sts.googleapis.com", "/v1/token", `{}`, nil); code != http.StatusOK || stsCalls.Load() != 2 || recClient.evalCount() != evalBeforeSTS {
		t.Fatalf("phase 2 exempt STS bypass failed: code=%d stsCalls=%d evalBefore=%d evalAfter=%d", code, stsCalls.Load(), evalBeforeSTS, recClient.evalCount())
	}

	// (d) Upstream 503 carries x-envoy-upstream-service-time into ext_proc so it settles as dispatched (Aborted=false).
	oaiBefore503 := oaiCalls.Load()
	code, _, _ = doViaEnvoy(p2Port, "api.openai.com", "/v1/chat/completions",
		`{"model":"gpt-4o","trigger_upstream_503":true,"messages":[{"role":"user","content":"hi"}]}`,
		map[string]string{"X-Goog-Iap-Jwt-Assertion": iapJWT})
	if code != http.StatusServiceUnavailable || oaiCalls.Load() != oaiBefore503+1 {
		t.Fatalf("phase 2 upstream 503 mismatch: code=%d oaiCalls=%d want=%d", code, oaiCalls.Load(), oaiBefore503+1)
	}
	settle503Timer := time.NewTimer(5 * time.Second)
	defer settle503Timer.Stop()
	var settled503 egresscallout.SettleRequest
	select {
	case settled503 = <-recClient.settleCh:
	case <-settle503Timer.C:
		t.Fatal("timed out waiting for ext_proc Settle on upstream 503")
	}
	if settled503.HTTPStatus != http.StatusServiceUnavailable || settled503.Aborted {
		t.Fatalf("upstream 503 misclassified (missing x-envoy-upstream-service-time?): %+v", settled503)
	}

	t.Run("trusted BAIC identity", func(t *testing.T) {
		const host = "businessaicode.googleapis.com"
		const path = "/v1beta/projects/p/locations/global:generateContent"
		const payload = `{"aicode":{"experience":"gemini-2.5-pro"},"contents":[{"parts":[{"text":"hi"}]}]}`
		bridge := &testIdentityService{}
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		server := grpc.NewServer()
		authservicev3.RegisterAuthorizationServer(server, bridge)
		go func() { _ = server.Serve(listener) }()
		t.Cleanup(server.Stop)
		var calls atomic.Int32
		baic := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			if r.Header.Get("Authorization") != "Bearer native" || r.Header.Get("X-Aiplex-Principal") != "" || strings.Contains(fmt.Sprint(r.Header), "internal-token") {
				t.Error("native credentials changed or internal identity leaked to BAIC")
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"response":{"usageMetadata":{"promptTokenCount":25,"candidatesTokenCount":11,"totalTokenCount":36}}}`)
		}))
		t.Cleanup(baic.Close)
		port, admin := availableProxyPorts(t)
		req := Request{Name: "identity", Mode: ModeStandalone, AuthzMode: "none", ListenPort: port, AdminPort: admin}
		cfg, err := (EgressProxy{
			ExtProcUpstream: "http://" + extLn.Addr().String(), ExtAuthzUpstream: "http://" + listener.Addr().String(),
			GovernedHosts: []string{host}, ExemptAuthHosts: []string{"sts.googleapis.com"},
		}).normalized(req)
		if err != nil {
			t.Fatal(err)
		}
		// Only this in-package fixture may substitute loopback for the pinned hosts.
		cfg.UpstreamOverrides = map[string]string{host: baic.URL, "sts.googleapis.com": stsUp.URL}
		req.EgressProxy = &cfg
		envoyYAML, err := renderEgressProxyBootstrap(req)
		if err != nil {
			t.Fatal(err)
		}
		startDockerEnvoy(t, image, envoyYAML, admin)
		before := recClient.evalCount()
		if code, _, _ := doViaEnvoy(port, "sts.googleapis.com", "/v1/token", `{}`, nil); code != 200 || bridge.calls.Load() != 0 {
			t.Fatalf("token exchange reached identity service or failed with %d", code)
		}
		if code, _, _ := doViaEnvoy(port, "unlisted.example.com", path, payload, nil); code != 403 || bridge.calls.Load() != 0 {
			t.Fatalf("unknown host reached identity service or returned %d", code)
		}
		for token, want := range map[string]int{"unavailable": 503, "missing-metadata": 401, "invalid": 403, "native": 200} {
			code, _, _ := doViaEnvoy(port, host, path, payload, map[string]string{
				"Authorization": "Bearer " + token, "X-Aiplex-Principal": "spoofed", "Cookie": "private", "X-Goog-Api-Key": "private",
			})
			if code != want {
				t.Fatalf("identity check for %q returned %d, want %d", token, code, want)
			}
		}
		if bridge.calls.Load() != 4 || calls.Load() != 1 || recClient.evalCount() != before+1 || spySrv.seenHeader("authorization") {
			t.Fatal("expected four identity checks, one evaluation without native credentials, and one BAIC request")
		}
		recClient.mu.Lock()
		caller := recClient.evalCallers[before]
		recClient.mu.Unlock()
		if caller.PrincipalID != "verified-user" || caller.BearerToken != "internal-token" {
			t.Fatal("processor did not receive the verified identity in dynamic metadata")
		}
	})
}

type testIdentityService struct {
	authservicev3.UnimplementedAuthorizationServer
	calls atomic.Int32
}

func (s *testIdentityService) Check(_ context.Context, req *authservicev3.CheckRequest) (*authservicev3.CheckResponse, error) {
	s.calls.Add(1)
	h := req.GetAttributes().GetRequest().GetHttp()
	if len(h.GetHeaders()) != 1 || h.GetBody() != "" || len(h.GetRawBody()) != 0 {
		return nil, status.Error(codes.InvalidArgument, "unexpected data sent to identity service")
	}
	response := &authservicev3.CheckResponse{
		Status:       status.New(codes.OK, "").Proto(),
		HttpResponse: &authservicev3.CheckResponse_OkResponse{OkResponse: &authservicev3.OkHttpResponse{}},
	}
	switch h.GetHeaders()["authorization"] {
	case "Bearer unavailable":
		return nil, status.Error(codes.Unavailable, "test service down")
	case "Bearer missing-metadata":
		return response, nil
	case "Bearer native":
		metadata, err := structpb.NewStruct(map[string]any{"principal_id": "verified-user", "bearer_token": "internal-token"})
		response.DynamicMetadata = metadata
		return response, err
	default:
		return &authservicev3.CheckResponse{Status: status.New(codes.PermissionDenied, "test denial").Proto()}, nil
	}
}
