package api

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout/extproc"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/processproof"
	"github.com/vamsiramakrishnan/aiplex/pkg/processproof/broker"
)

type deviceFlowSign = func(context.Context, processproof.Route, string) (string, error)

// The enrollment authority signs once. Only the separate device key is
// available to the callback invoked by the broker on each request.
func deviceFlowEnroll(t *testing.T, v *BAICProcessVerifier, root *ecdsa.PrivateKey, tenant, user string) deviceFlowSign {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	e := processproof.Enrollment{
		Issuer: v.issuer, Audience: v.audience, DeviceID: "laptop-01",
		Tenant: tenant, Principal: user, PublicKey: base64.StdEncoding.EncodeToString(der),
	}
	cert, err := processproof.Issue(t.Context(), e, "root", time.Now(), time.Hour,
		func(_ context.Context, digest [32]byte) ([]byte, error) {
			return ecdsa.SignASN1(rand.Reader, root, digest[:])
		})
	if err != nil {
		t.Fatal(err)
	}
	sign, err := processproof.DeviceProof(cert, v.roots, e.Issuer, e.Audience, v.signer,
		func(_ context.Context, input []byte) ([]byte, error) {
			digest := sha256.Sum256(input)
			return ecdsa.SignASN1(rand.Reader, key, digest[:])
		})
	if err != nil {
		t.Fatal(err)
	}
	return sign
}

func deviceFlowVerifier(t *testing.T) (*BAICProcessVerifier, *ecdsa.PrivateKey) {
	t.Helper()
	// Keep the fixture's issuer and build pins, trusting its key exclusively
	// for enrollment. A centrally signed request would have to be denied.
	v, root := processVerifierFixture(t)
	v.key = nil
	v.roots = map[string]*ecdsa.PublicKey{"root": &root.PublicKey}
	return v, root
}

func deviceFlowPost(t *testing.T, origin *httptest.Server, cfg broker.Config, sign deviceFlowSign, path, token, body string, status int, code string) {
	t.Helper()
	cfg.Origin = origin.URL
	agent, err := broker.New(cfg, origin.Client(), sign)
	if err != nil {
		t.Fatal(err)
	}
	host := cfg.Host
	if host == "" {
		host = strings.TrimPrefix(origin.URL, "https://")
	}
	raw := fmt.Sprintf("POST %s HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", path, host, token, len(body), body)
	resp, err := agent.Forward(t.Context(), []byte(raw), strings.Repeat("f", 64))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != status || resp.Header.Get(errorcode.Header) != code {
		t.Fatalf("got %d %q, read error %v, want %d %q", resp.StatusCode, resp.Header.Get(errorcode.Header), err, status, code)
	}
	if resp.Request != nil || resp.Header.Get(egresscallout.ProcessAssertionHeader) != "" || (status >= 400) != (len(data) == 0) {
		t.Fatal("broker exposed request state, returned a denial body or lost an allowed response")
	}
}

// Simulate Envoy's frames, verified identity metadata and BAIC response.
// The broker and ext_proc HTTP client both use real loopback connections.
type deviceFlowStream struct {
	grpc.ServerStream
	ctx    context.Context
	frames []*extprocv3.ProcessingRequest
	send   func(*extprocv3.ProcessingResponse)
}

func (s *deviceFlowStream) Context() context.Context                   { return s.ctx }
func (s *deviceFlowStream) Send(r *extprocv3.ProcessingResponse) error { s.send(r); return nil }
func (s *deviceFlowStream) Recv() (*extprocv3.ProcessingRequest, error) {
	if len(s.frames) == 0 {
		return nil, io.EOF
	}
	next := s.frames[0]
	s.frames = s.frames[1:]
	return next, nil
}

func deviceFlowHeaders(fields ...*corev3.HeaderValue) *extprocv3.HttpHeaders {
	return &extprocv3.HttpHeaders{Headers: &corev3.HeaderMap{Headers: fields}}
}

func deviceFlowProxy(t *testing.T, f *egressAPIFixture, dispatches *atomic.Int32) *httptest.Server {
	t.Helper()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer api-identity" {
			t.Error("proxy did not use the identity bridge credential")
		}
		evaluating := strings.HasSuffix(r.URL.Path, "/evaluate")
		if (r.Header.Get(egresscallout.ProcessAssertionHeader) != "") != evaluating {
			t.Error("expected the proof only on evaluate")
		}
		if (r.Header.Get(egresscallout.ProcessQueryDigestHeader) == processproof.Digest([]byte("alt=json"))) != evaluating {
			t.Error("expected the proxy's exact query digest only on evaluate")
		}
		f.api.ServeHTTP(w, r)
	}))
	t.Cleanup(api.Close)
	client, err := extproc.NewHTTPClient(extproc.HTTPClientConfig{BaseURL: api.URL})
	if err != nil {
		t.Fatal(err)
	}
	processor, err := extproc.NewServer(client, extproc.Config{ProxyID: "edge", RequireBAICTokenBudget: true})
	if err != nil {
		t.Fatal(err)
	}
	identity, err := structpb.NewStruct(map[string]any{"principal_id": f.identity.PrincipalID, "bearer_token": "api-identity"})
	if err != nil {
		t.Fatal(err)
	}
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(500)
			return
		}
		const usage = `{"response":{"usageMetadata":{"promptTokenCount":20,"candidatesTokenCount":3,"totalTokenCount":23}}}`
		headers := deviceFlowHeaders(
			&corev3.HeaderValue{Key: ":authority", Value: r.Host},
			&corev3.HeaderValue{Key: ":path", Value: r.RequestURI},
			&corev3.HeaderValue{Key: ":method", Value: r.Method},
			&corev3.HeaderValue{Key: strings.ToLower(egresscallout.ProcessAssertionHeader), Value: r.Header.Get(egresscallout.ProcessAssertionHeader)},
		)
		response := deviceFlowHeaders(
			&corev3.HeaderValue{Key: ":status", Value: "200"},
			&corev3.HeaderValue{Key: "content-type", Value: "application/json"},
		)
		frames := []*extprocv3.ProcessingRequest{
			{MetadataContext: &corev3.Metadata{FilterMetadata: map[string]*structpb.Struct{"envoy.filters.http.ext_authz": identity}},
				Request: &extprocv3.ProcessingRequest_RequestHeaders{RequestHeaders: headers}},
			{Request: &extprocv3.ProcessingRequest_RequestBody{RequestBody: &extprocv3.HttpBody{Body: body, EndOfStream: true}}},
			{Request: &extprocv3.ProcessingRequest_ResponseHeaders{ResponseHeaders: response}},
			{Request: &extprocv3.ProcessingRequest_ResponseBody{ResponseBody: &extprocv3.HttpBody{Body: []byte(usage), EndOfStream: true}}},
		}
		stream := &deviceFlowStream{ctx: r.Context(), frames: frames}
		stream.send = func(resp *extprocv3.ProcessingResponse) {
			if imm := resp.GetImmediateResponse(); imm != nil {
				denied := immediateToResult(imm)
				w.Header().Set(errorcode.Header, denied.Headers.Get(errorcode.Header))
				w.WriteHeader(denied.Status)
				_, _ = io.WriteString(w, denied.Body)
				return
			}
			for _, hdr := range resp.GetRequestHeaders().GetResponse().GetHeaderMutation().GetRemoveHeaders() {
				r.Header.Del(hdr)
			}
			if resp.GetRequestBody() != nil {
				dispatches.Add(1)
				if r.Header.Get(egresscallout.ProcessAssertionHeader) != "" || r.Header.Get("Authorization") != "Bearer native" {
					t.Error("upstream received an assertion or lost native sign-in")
				}
			}
			if resp.GetResponseBody() != nil {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, usage)
			}
		}
		if err := processor.Process(stream); err != nil {
			t.Error(err)
		}
	}))
}

func TestBAICDeviceForwardEgress(t *testing.T) {
	// One hold fits. After settlement even the small charge precludes another.
	f := nativeEgressFixture(t, baicNativeTariffConfig(), "0.001")
	v, root := deviceFlowVerifier(t)
	f.h.BAICProcess = v
	var calls atomic.Int32
	proxy := deviceFlowProxy(t, f, &calls)
	defer proxy.Close()
	cfg := broker.Config{Channel: "egress", Proxy: "edge", Host: "businessaicode.googleapis.com"}
	const path = "/v1beta/projects/acme/locations/global:generateContent?alt=json"
	const body = `{ "aicode": {"experience":"gemini-2.5-pro"}, "contents":[{"parts":[{"text":"<a>&b"}]}] }`
	post := func(sign deviceFlowSign, status int, code string, count int) {
		t.Helper()
		deviceFlowPost(t, proxy, cfg, sign, path, "native", body, status, code)
		if n := f.eh.engine().Store().Len(); n != count || int(calls.Load()) != count {
			t.Fatalf("got %d reservations, %d dispatches, want %d each", n, calls.Load(), count)
		}
	}
	principal := f.identity.PrincipalID
	post(deviceFlowEnroll(t, v, root, "other", principal), 403, processDenialCode, 0)
	post(deviceFlowEnroll(t, v, root, "tenant", "other"), 403, processDenialCode, 0)
	sign := deviceFlowEnroll(t, v, root, "tenant", principal)
	// Valid signatures from the right device still require the same query
	// and body observed by the processor. Use a fresh nonce for each case.
	post(func(ctx context.Context, r processproof.Route, build string) (string, error) {
		r.QuerySHA256 = processproof.Digest([]byte("alt=sse"))
		return sign(ctx, r, build)
	}, 403, processDenialCode, 0)
	post(func(ctx context.Context, r processproof.Route, build string) (string, error) {
		r.BodySHA256 = processproof.Digest([]byte("{}"))
		return sign(ctx, r, build)
	}, 403, processDenialCode, 0)
	if len(quotaHostTestAttempts(t, f.h.Quota.store)) != 0 {
		t.Fatal("invalid proof reached quota admission")
	}
	var proof string
	post(func(ctx context.Context, r processproof.Route, build string) (string, error) {
		var err error
		proof, err = sign(ctx, r, build)
		return proof, err
	}, 200, "", 1)
	post(func(context.Context, processproof.Route, string) (string, error) { return proof, nil }, 403, processDenialCode, 1)
	post(sign, 429, "QUOTA_BUDGET_EXHAUSTED", 1)
	if records := f.records(); len(records) != 1 || records[0].Cost.Amount != "89" {
		t.Fatal("expected exactly one settlement for 89 micro-USD")
	}
}

func TestBAICDeviceForwardManaged(t *testing.T) {
	f, handler, calls := newAdversarialBAICChain(t)
	v, root := deviceFlowVerifier(t)
	f.h.BAICProcess = v
	api := httptest.NewTLSServer(handler)
	defer api.Close()
	cfg := broker.Config{Channel: "managed", AccessPoint: "ide"}
	const path = "/ap/ide/v1beta/models/baic-gemini:generateContent"
	const body = `{ "entitlement":{"userTier":"gcp-ge-enterprise-tier"}, "contents":[{"role":"user","parts":[{"text":"hi"}]}] }`
	rejected := deviceFlowEnroll(t, v, root, "tenant", apUser("bob").PrincipalID)
	deviceFlowPost(t, api, cfg, rejected, path, nativeKeyToken, body, 403, processDenialCode)
	if calls.Load() != 0 {
		t.Fatal("mismatched device reached the managed upstream")
	}
	sign := deviceFlowEnroll(t, v, root, "tenant", apUser("alice").PrincipalID)
	deviceFlowPost(t, api, cfg, sign, path, nativeKeyToken, body, 200, "")
	if calls.Load() != 1 {
		t.Fatal("expected exactly one managed upstream dispatch")
	}
}
