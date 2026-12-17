//go:build e2e

package envoylite

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	"google.golang.org/grpc"
)

// TestEnvoyBufferLimitsIntegration checks against the Envoy binary that the
// 1 MiB connection buffers do not cap whole-body inspection: bodies above
// 1 MiB and within max_body_bytes are inspected and delivered, and bodies
// above it are refused before reaching the provider or the caller. Enabled by
// AIPLEX_TEST_ENVOY_IMAGE like the other Docker-backed tests.
func TestEnvoyBufferLimitsIntegration(t *testing.T) {
	image := os.Getenv("AIPLEX_TEST_ENVOY_IMAGE")
	if image == "" {
		t.Skip("set AIPLEX_TEST_ENVOY_IMAGE to a locally pulled Envoy image to run the Docker-backed buffer qualification")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Fatalf("AIPLEX_TEST_ENVOY_IMAGE was set but Docker is unavailable: %v", err)
	}
	const maxBody = 4 << 20
	var providerCalls atomic.Int64
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/internal/envoy/authorize/") {
			return
		}
		n, _ := io.Copy(io.Discard, r.Body)
		providerCalls.Add(1)
		size, _ := strconv.Atoi(r.Header.Get("X-Fixture-Response-Bytes"))
		w.Header().Set("X-Fixture-Received-Bytes", strconv.FormatInt(n, 10))
		_, _ = io.WriteString(w, strings.Repeat("r", size))
	}))
	t.Cleanup(backend.Close)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	proc := &sizeRecordingProcessor{}
	// Accept bodies above gRPC-Go's 4 MiB default so Envoy, not the
	// fixture, decides what is too large.
	srv := grpc.NewServer(grpc.MaxRecvMsgSize(64 << 20))
	extprocv3.RegisterExternalProcessorServer(srv, proc)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	port, admin := availableProxyPorts(t)
	_, _, bundle := decodeBootstrap(t, Request{
		Name: "buffers", ListenPort: port, AdminPort: admin,
		AIPlexUpstream: backend.URL, AuthzMode: "aiplex-api", AuthzUpstream: backend.URL,
		RequireAccessPoint: true, AccessPointID: "engineering",
		ExternalProcessing: &ExternalProcessing{Upstream: "http://" + lis.Addr().String(), MaxBodyBytes: maxBody},
	})
	startDockerEnvoy(t, image, bundle.Artifacts[0].Content, admin)

	client := &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}}
	send := func(t *testing.T, reqBytes, respBytes int) (int, int) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/ap/engineering/v1/messages", port), strings.NewReader(strings.Repeat("q", reqBytes)))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer fixture")
		req.Header.Set("X-Fixture-Response-Bytes", strconv.Itoa(respBytes))
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("request of %d bytes: %v", reqBytes, err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("read response: %v", err)
		}
		return resp.StatusCode, len(data)
	}
	const large = 3 << 20 // above the 1 MiB connection buffers, within max_body_bytes
	// Envoy enforces the bound at flow-control chunk granularity, so a body a
	// few KiB over it can still be buffered and inspected; 1 MiB over cannot.
	const overLimit = maxBody + 1<<20
	t.Run("large_request_is_inspected_and_delivered", func(t *testing.T) {
		code, _ := send(t, large, 16)
		if code != http.StatusOK || !slicesContain(proc.snapshot(true), large) {
			t.Fatalf("status=%d inspected=%v", code, proc.snapshot(true))
		}
	})
	t.Run("large_response_is_inspected_and_delivered", func(t *testing.T) {
		code, n := send(t, 16, large)
		if code != http.StatusOK || n != large || !slicesContain(proc.snapshot(false), large) {
			t.Fatalf("status=%d bytes=%d inspected=%v", code, n, proc.snapshot(false))
		}
	})
	t.Run("request_over_limit_is_refused_before_the_provider", func(t *testing.T) {
		before := providerCalls.Load()
		if code, _ := send(t, overLimit, 16); code != http.StatusRequestEntityTooLarge || providerCalls.Load() != before {
			t.Fatalf("status=%d provider calls %d->%d", code, before, providerCalls.Load())
		}
	})
	t.Run("response_over_limit_is_not_released", func(t *testing.T) {
		code, n := send(t, 16, overLimit)
		if code < 500 || n > 1024 {
			t.Fatalf("uninspectable response released: status=%d bytes=%d", code, n)
		}
	})
}

func slicesContain(values []int, want int) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

type sizeRecordingProcessor struct {
	extprocv3.UnimplementedExternalProcessorServer
	mu                      sync.Mutex
	requestSizes, respSizes []int
}

func (p *sizeRecordingProcessor) snapshot(request bool) []int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if request {
		return append([]int(nil), p.requestSizes...)
	}
	return append([]int(nil), p.respSizes...)
}

func (p *sizeRecordingProcessor) Process(stream extprocv3.ExternalProcessor_ProcessServer) error {
	for {
		req, err := stream.Recv()
		if err != nil {
			return nil
		}
		common := &extprocv3.CommonResponse{Status: extprocv3.CommonResponse_CONTINUE}
		resp := &extprocv3.ProcessingResponse{}
		switch part := req.Request.(type) {
		case *extprocv3.ProcessingRequest_RequestHeaders:
			resp.Response = &extprocv3.ProcessingResponse_RequestHeaders{RequestHeaders: &extprocv3.HeadersResponse{Response: common}}
		case *extprocv3.ProcessingRequest_ResponseHeaders:
			resp.Response = &extprocv3.ProcessingResponse_ResponseHeaders{ResponseHeaders: &extprocv3.HeadersResponse{Response: common}}
		case *extprocv3.ProcessingRequest_RequestBody:
			p.mu.Lock()
			p.requestSizes = append(p.requestSizes, len(part.RequestBody.Body))
			p.mu.Unlock()
			resp.Response = &extprocv3.ProcessingResponse_RequestBody{RequestBody: &extprocv3.BodyResponse{Response: common}}
		case *extprocv3.ProcessingRequest_ResponseBody:
			p.mu.Lock()
			p.respSizes = append(p.respSizes, len(part.ResponseBody.Body))
			p.mu.Unlock()
			resp.Response = &extprocv3.ProcessingResponse_ResponseBody{ResponseBody: &extprocv3.BodyResponse{Response: common}}
		default:
			return fmt.Errorf("unexpected ext_proc event %T", req.Request)
		}
		if err := stream.Send(resp); err != nil {
			return err
		}
	}
}
