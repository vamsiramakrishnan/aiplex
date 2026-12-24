package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout/extproc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestParseConfigEnvFlagsAndSecurityValidation(t *testing.T) {
	mapLookup := func(env map[string]string) func(string) (string, bool) {
		return func(k string) (string, bool) {
			v, ok := env[k]
			return v, ok
		}
	}

	// Missing --aiplex-url fails closed.
	if _, err := parseConfig(nil, mapLookup(nil), nil); err == nil {
		t.Fatal("expected error when aiplex-url is missing")
	}

	// Env vars populate fields; flags override env vars; unset exempt-auth-hosts keeps defaults.
	env := map[string]string{
		"AIPLEX_EGRESS_LISTEN_ADDR":             "127.0.0.1:0",
		"AIPLEX_EGRESS_HEALTH_ADDR":             "127.0.0.1:0",
		"AIPLEX_EGRESS_AIPLEX_URL":              "https://aiplex.env.example",
		"AIPLEX_EGRESS_PROXY_ID":                "env-proxy",
		"AIPLEX_EGRESS_ACCESS_POINT":            "env-ap",
		"AIPLEX_EGRESS_IDENTITY_HEADER":         "X-Corp-Id",
		"AIPLEX_EGRESS_METADATA_NAMESPACES":     "ns.one, ns.two",
		"AIPLEX_EGRESS_HOST_WIRE_OVERRIDES":     "mock.local=openai",
		"AIPLEX_EGRESS_MAX_REQUEST_BODY_BYTES":  "2048",
		"AIPLEX_EGRESS_EVALUATE_TIMEOUT":        "3s",
		"AIPLEX_EGRESS_SETTLE_TIMEOUT":          "4s",
		"AIPLEX_EGRESS_ALLOW_REQUEST_TRANSFORM": "false",
	}
	env["AIPLEX_EGRESS_REQUIRE_BAIC_TOKEN_BUDGET"] = "true"
	cfg, err := parseConfig([]string{"--proxy-id=flag-proxy"}, mapLookup(env), nil)
	if err != nil {
		t.Fatalf("parseConfig failed: %v", err)
	}
	if cfg.AIPlexURL != "https://aiplex.env.example" ||
		cfg.Bridge.ProxyID != "flag-proxy" ||
		cfg.Bridge.AccessPointID != "env-ap" ||
		cfg.Bridge.IdentityHeader != "X-Corp-Id" ||
		len(cfg.Bridge.MetadataNamespaces) != 2 ||
		cfg.Bridge.HostWireOverrides["mock.local"] != egresscallout.WireOpenAI ||
		cfg.Bridge.MaxRequestBodyBytes != 2048 ||
		cfg.Bridge.EvaluateTimeout != 3*time.Second ||
		cfg.Bridge.SettleTimeout != 4*time.Second ||
		cfg.Bridge.AllowRequestTransform ||
		!cfg.Bridge.RequireBAICTokenBudget ||
		cfg.Bridge.ExemptAuthHosts != nil {
		t.Fatalf("unexpected parsed config: %+v", cfg)
	}
	if overridden, err := parseConfig([]string{"--require-baic-token-budget=false"}, mapLookup(env), nil); err != nil || overridden.Bridge.RequireBAICTokenBudget {
		t.Fatalf("failed to override strict BAIC token budget: %v", err)
	}
	env["AIPLEX_EGRESS_REQUIRE_BAIC_TOKEN_BUDGET"] = "maybe"
	if _, err := parseConfig(nil, mapLookup(env), nil); err == nil {
		t.Fatal("invalid BAIC token budget setting accepted")
	}

	// Explicit --exempt-auth-hosts="" clears defaults.
	cfgEmptyExempt, err := parseConfig([]string{
		"--aiplex-url=https://aiplex.example.com",
		"--exempt-auth-hosts=",
	}, mapLookup(nil), nil)
	if err != nil {
		t.Fatalf("parseConfig empty exempt failed: %v", err)
	}
	if cfgEmptyExempt.Bridge.ExemptAuthHosts == nil || len(cfgEmptyExempt.Bridge.ExemptAuthHosts) != 0 {
		t.Fatalf("expected non-nil empty ExemptAuthHosts, got %+v", cfgEmptyExempt.Bridge.ExemptAuthHosts)
	}

	// Forbidden identity header fails validation.
	if _, err := parseConfig([]string{
		"--aiplex-url=https://aiplex.example.com",
		"--identity-header=authorization",
	}, mapLookup(nil), nil); err == nil {
		t.Fatal("expected forbidden identity-header error")
	}

	// Partial TLS flags fail closed.
	if _, err := parseConfig([]string{
		"--aiplex-url=https://aiplex.example.com",
		"--tls-cert=/tmp/cert.pem",
	}, mapLookup(nil), nil); err == nil {
		t.Fatal("expected partial TLS flag error")
	}

	// Static bearer token requires --allow-non-human-workload=true and never leaks in error.
	tokenEnv := map[string]string{
		"AIPLEX_EGRESS_AIPLEX_URL": "https://aiplex.example.com",
		"WORKLOAD_STATIC_TOKEN":    "super-secret-token-value",
	}
	if _, err := parseConfig([]string{"--static-bearer-env=WORKLOAD_STATIC_TOKEN"}, mapLookup(tokenEnv), nil); err == nil {
		t.Fatal("expected error when static bearer token used without --allow-non-human-workload")
	} else if strings.Contains(err.Error(), "super-secret-token-value") {
		t.Fatalf("secret value leaked in error: %v", err)
	}

	cfgWorkload, err := parseConfig([]string{
		"--static-bearer-env=WORKLOAD_STATIC_TOKEN",
		"--allow-non-human-workload=true",
	}, mapLookup(tokenEnv), nil)
	if err != nil {
		t.Fatalf("expected workload static bearer config to succeed, got %v", err)
	}
	if cfgWorkload.staticBearerToken != "super-secret-token-value" {
		t.Fatal("expected staticBearerToken loaded from env")
	}
}

func TestDaemonStartupHealthGRPCAndGracefulShutdown(t *testing.T) {
	var seenEval, seenSettle atomic.Bool
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/egress/evaluate":
			var req egresscallout.EvaluateRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !req.RequireBAICTokenBudget || req.WireFormat != egresscallout.WireBusinessAICode {
				t.Errorf("missing native BAIC budget requirement: %+v, %v", req, err)
			}
			seenEval.Store(true)
			_, _ = w.Write([]byte(`{"decision":"allow","reservation_id":"res-daemon-1","baic_token_budget":true}`))
		case "/api/v1/egress/settle":
			var req egresscallout.SettleRequest
			err := json.NewDecoder(r.Body).Decode(&req)
			u := req.ObservedUsage
			if err != nil || req.Aborted || u == nil || u.UsageUnknown || u.ThoughtTokens == nil || *u.ThoughtTokens != 41 || u.OutputTokens == nil || *u.OutputTokens != 2 {
				t.Errorf("missing BAIC thinking usage: %+v, %v", u, err)
			}
			seenSettle.Store(true)
			_, _ = w.Write([]byte(`{"settled":true,"decision":"allow"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer apiSrv.Close()

	cfg, err := parseConfig([]string{
		"--listen-addr=127.0.0.1:0",
		"--health-addr=127.0.0.1:0",
		"--aiplex-url=" + apiSrv.URL,
		"--require-baic-token-budget",
	}, func(string) (string, bool) { return "", false }, nil)
	if err != nil {
		t.Fatalf("parseConfig: %v", err)
	}
	var logBuf bytes.Buffer
	cfg.Bridge.Logger = buildLogger("info", &logBuf)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	readyCh := make(chan runningEndpoints, 1)
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- run(ctx, cfg, readyCh)
	}()

	ep := <-readyCh

	// Verify /healthz and /readyz return 200 OK. A kept connection that has sent
	// nothing would hold up the shutdown below for 5 seconds.
	httpClient := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	for _, path := range []string{"/healthz", "/readyz"} {
		resp, err := httpClient.Get("http://" + ep.HealthAddr + path)
		if err != nil {
			t.Fatalf("GET %s failed: %v", path, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", path, resp.StatusCode)
		}
	}

	// Verify gRPC health check & ExternalProcessor stream.
	conn, err := grpc.NewClient(ep.GRPCAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("grpc.NewClient: %v", err)
	}
	defer func() { _ = conn.Close() }()

	hc := healthpb.NewHealthClient(conn)
	hResp, err := hc.Check(context.Background(), &healthpb.HealthCheckRequest{})
	if err != nil || hResp.GetStatus() != healthpb.HealthCheckResponse_SERVING {
		t.Fatalf("grpc health = (%+v, %v), want SERVING", hResp, err)
	}

	proc := extprocv3.NewExternalProcessorClient(conn)
	stream, err := proc.Process(context.Background())
	if err != nil {
		t.Fatalf("Process: %v", err)
	}
	stMeta, _ := structpb.NewStruct(map[string]any{"principal_id": "alice@acme.test"})
	if err := stream.Send(&extprocv3.ProcessingRequest{
		MetadataContext: &corev3.Metadata{FilterMetadata: map[string]*structpb.Struct{"envoy.filters.http.ext_authz": stMeta}},
		Request: &extprocv3.ProcessingRequest_RequestHeaders{
			RequestHeaders: &extprocv3.HttpHeaders{
				Headers: &corev3.HeaderMap{Headers: []*corev3.HeaderValue{
					{Key: ":authority", RawValue: []byte("businessaicode.googleapis.com")},
					{Key: ":path", RawValue: []byte("/v1beta/projects/test/locations/global:generateContent")},
					{Key: ":method", RawValue: []byte("POST")},
				}},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Recv(); err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&extprocv3.ProcessingRequest{
		Request: &extprocv3.ProcessingRequest_RequestBody{
			RequestBody: &extprocv3.HttpBody{Body: []byte(`{"aicode":{"experience":"gemini-2.5-pro"},"contents":[]}`), EndOfStream: true},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Recv(); err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&extprocv3.ProcessingRequest{
		Request: &extprocv3.ProcessingRequest_ResponseHeaders{
			ResponseHeaders: &extprocv3.HttpHeaders{
				Headers: &corev3.HeaderMap{Headers: []*corev3.HeaderValue{
					{Key: ":status", RawValue: []byte("200")},
					{Key: "content-type", RawValue: []byte("application/json")},
					{Key: "x-envoy-upstream-service-time", RawValue: []byte("4")},
				}},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Recv(); err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&extprocv3.ProcessingRequest{
		Request: &extprocv3.ProcessingRequest_ResponseBody{
			ResponseBody: &extprocv3.HttpBody{
				Body:        []byte(`{"response":{"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":2,"thoughtsTokenCount":41,"totalTokenCount":46}}}`),
				EndOfStream: true,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Recv(); err != nil {
		t.Fatal(err)
	}
	_ = stream.CloseSend()
	for {
		if _, err := stream.Recv(); err != nil {
			break
		}
	}

	if !seenEval.Load() || !seenSettle.Load() {
		t.Fatalf("expected evaluate and settle calls, got eval=%v settle=%v", seenEval.Load(), seenSettle.Load())
	}

	// Cancel context -> graceful shutdown exits cleanly.
	cancel()
	if err := <-doneCh; err != nil {
		t.Fatalf("graceful shutdown returned error: %v", err)
	}
}

func TestDaemonTLSStartupAndExemptCheck(t *testing.T) {
	certFile, keyFile, rootPool := writeTestTLSCert(t)

	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"decision": "allow", "reservation_id": "res-tls"})
	}))
	defer apiSrv.Close()

	cfg, err := parseConfig([]string{
		"--listen-addr=127.0.0.1:0",
		"--health-addr=",
		"--aiplex-url=" + apiSrv.URL,
		"--tls-cert=" + certFile,
		"--tls-key=" + keyFile,
	}, func(string) (string, bool) { return "", false }, nil)
	if err != nil {
		t.Fatalf("parseConfig TLS: %v", err)
	}
	cfg.Bridge.Logger = buildLogger("warn", &bytes.Buffer{})
	// Ensure extproc.Config defaults are honored cleanly.
	if err := cfg.Bridge.Validate(); err != nil {
		t.Fatalf("Bridge.Validate: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	readyCh := make(chan runningEndpoints, 1)
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- run(ctx, cfg, readyCh)
	}()
	ep := <-readyCh

	creds := credentials.NewTLS(&tls.Config{
		RootCAs:    rootPool,
		ServerName: "127.0.0.1",
		MinVersion: tls.VersionTLS12,
	})
	conn, err := grpc.NewClient(ep.GRPCAddr, grpc.WithTransportCredentials(creds))
	if err != nil {
		t.Fatalf("grpc.NewClient TLS: %v", err)
	}
	defer func() { _ = conn.Close() }()

	hc := healthpb.NewHealthClient(conn)
	resp, err := hc.Check(context.Background(), &healthpb.HealthCheckRequest{})
	if err != nil || resp.GetStatus() != healthpb.HealthCheckResponse_SERVING {
		t.Fatalf("TLS gRPC health = (%+v, %v)", resp, err)
	}
	_ = extproc.DefaultConfig()

	cancel()
	if err := <-doneCh; err != nil {
		t.Fatalf("TLS daemon shutdown error: %v", err)
	}
}

func writeTestTLSCert(t *testing.T) (string, string, *x509.CertPool) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage:     x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certFile := filepath.Join(dir, "cert.pem")
	keyFile := filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool.AddCert(cert)
	return certFile, keyFile, pool
}
