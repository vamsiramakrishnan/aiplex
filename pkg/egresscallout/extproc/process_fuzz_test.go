package extproc

import (
	"context"
	"errors"
	"io"
	"strconv"
	"sync"
	"testing"

	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
	"google.golang.org/grpc"
)

// fakeProcessStream feeds Process a fixed message sequence and records what
// it sends, without a gRPC server.
type fakeProcessStream struct {
	grpc.ServerStream
	ctx  context.Context
	in   []*extprocv3.ProcessingRequest
	sent []*extprocv3.ProcessingResponse
}

func (s *fakeProcessStream) Context() context.Context { return s.ctx }

func (s *fakeProcessStream) Recv() (*extprocv3.ProcessingRequest, error) {
	if len(s.in) == 0 {
		return nil, io.EOF
	}
	next := s.in[0]
	s.in = s.in[1:]
	return next, nil
}

func (s *fakeProcessStream) Send(resp *extprocv3.ProcessingResponse) error {
	s.sent = append(s.sent, resp)
	return nil
}

// fuzzClient answers Evaluate with a decision chosen by the fuzzer and
// records reservations and settlements.
type fuzzClient struct {
	mu        sync.Mutex
	decision  byte
	evaluated int
	allowed   int
	settled   map[string]int
	aborted   map[string]int
}

func (c *fuzzClient) Evaluate(_ context.Context, _ CallerIdentity, _ egresscallout.EvaluateRequest) (egresscallout.EvaluateResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.evaluated++
	switch c.decision % 3 {
	case 0:
		c.allowed++
		return egresscallout.EvaluateResponse{Decision: egresscallout.DecisionAllow, ReservationID: "res-" + strconv.Itoa(c.allowed)}, nil
	case 1:
		return egresscallout.EvaluateResponse{Decision: egresscallout.DecisionDeny, Code: "BUDGET_EXCEEDED", Message: "no budget"}, nil
	default:
		return egresscallout.EvaluateResponse{}, errors.New("aiplex unavailable")
	}
}

func (c *fuzzClient) Settle(_ context.Context, _ CallerIdentity, req egresscallout.SettleRequest) (egresscallout.SettleResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.settled[req.ReservationID]++
	return egresscallout.SettleResponse{Settled: true, Decision: egresscallout.DecisionAllow}, nil
}

func (c *fuzzClient) AbortPreDispatch(_ context.Context, _ CallerIdentity, reservationID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.aborted[reservationID]++
	return nil
}

// fuzzBytes hands out the fuzzer's bytes; it returns zeros once exhausted.
type fuzzBytes struct{ b []byte }

func (f *fuzzBytes) byte() byte {
	if len(f.b) == 0 {
		return 0
	}
	v := f.b[0]
	f.b = f.b[1:]
	return v
}

func (f *fuzzBytes) chunk() []byte {
	n := int(f.byte())
	if n > len(f.b) {
		n = len(f.b)
	}
	out := f.b[:n]
	f.b = f.b[n:]
	return out
}

func (f *fuzzBytes) pick(options ...string) string {
	return options[int(f.byte())%len(options)]
}

var fuzzHosts = []string{
	"api.openai.com", "api.anthropic.com", "generativelanguage.googleapis.com",
	"businessaicode.googleapis.com", "cloudcode-pa.googleapis.com", "oauth2.googleapis.com",
	"API.OPENAI.COM:443", "evil.example", "",
}

var fuzzPaths = []string{
	"/v1/chat/completions", "/v1/responses", "/v1/messages",
	"/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse",
	"/v1beta/projects/p/locations/global:streamGenerateContent?alt=sse", "/", "",
}

// decodeProcessingSequence turns fuzz bytes into a sequence of ext_proc
// messages, in any order, including ones Envoy would never send.
func decodeProcessingSequence(data []byte) []*extprocv3.ProcessingRequest {
	f := &fuzzBytes{b: data}
	var out []*extprocv3.ProcessingRequest
	for len(f.b) > 0 && len(out) < 32 {
		switch f.byte() % 8 {
		case 0, 1:
			pairs := []string{":authority", f.pick(fuzzHosts...), ":path", f.pick(fuzzPaths...), ":method", f.pick("POST", "GET", "")}
			if f.byte()%2 == 0 {
				pairs = append(pairs, "x-corp-jwt", "corp-jwt")
			}
			if f.byte()%3 == 0 {
				pairs = append(pairs, egresscallout.ProcessAssertionHeader, string(f.chunk()))
			}
			if f.byte()%4 == 0 {
				pairs = append(pairs, string(f.chunk()), string(f.chunk()))
			}
			req := &extprocv3.ProcessingRequest{Request: &extprocv3.ProcessingRequest_RequestHeaders{
				RequestHeaders: &extprocv3.HttpHeaders{Headers: makeHeaders(pairs...), EndOfStream: f.byte()%5 == 0},
			}}
			if f.byte()%4 != 0 {
				req.MetadataContext = makeExtAuthzMeta(map[string]any{"principal_id": "alice@acme.test", "tenant_id": "tenant-1"})
			}
			out = append(out, req)
		case 2:
			out = append(out, &extprocv3.ProcessingRequest{Request: &extprocv3.ProcessingRequest_RequestBody{
				RequestBody: &extprocv3.HttpBody{Body: f.chunk(), EndOfStream: f.byte()%2 == 0},
			}})
		case 3:
			pairs := []string{":status", f.pick("200", "429", "503", "500", "abc", "", "99", "600")}
			pairs = append(pairs, "content-type", f.pick("text/event-stream", "application/json", ""))
			if f.byte()%3 == 0 {
				pairs = append(pairs, "content-encoding", f.pick("gzip", "br", "identity"))
			}
			if f.byte()%2 == 0 {
				pairs = append(pairs, "x-envoy-upstream-service-time", "12")
			}
			out = append(out, &extprocv3.ProcessingRequest{Request: &extprocv3.ProcessingRequest_ResponseHeaders{
				ResponseHeaders: &extprocv3.HttpHeaders{Headers: makeHeaders(pairs...), EndOfStream: f.byte()%5 == 0},
			}})
		case 4:
			out = append(out, &extprocv3.ProcessingRequest{Request: &extprocv3.ProcessingRequest_ResponseBody{
				ResponseBody: &extprocv3.HttpBody{Body: f.chunk(), EndOfStream: f.byte()%2 == 0},
			}})
		case 5:
			out = append(out, &extprocv3.ProcessingRequest{Request: &extprocv3.ProcessingRequest_RequestTrailers{RequestTrailers: &extprocv3.HttpTrailers{}}})
		case 6:
			out = append(out, &extprocv3.ProcessingRequest{Request: &extprocv3.ProcessingRequest_ResponseTrailers{ResponseTrailers: &extprocv3.HttpTrailers{}}})
		default:
			out = append(out, &extprocv3.ProcessingRequest{}) // no request part at all
		}
	}
	return out
}

// FuzzExtProcProcessSequences drives Server.Process with arbitrary ext_proc
// message sequences and evaluator answers. It must not panic, must stop
// sending once it has sent an immediate (local) response, must never answer
// locally with a success status, must never let a request through after a
// deny or an evaluator failure, and must settle or abort each reservation at
// most once.
func FuzzExtProcProcessSequences(f *testing.F) {
	happy := []byte{
		0, 0, 0, 0, 1, 1, 1, 1, // request headers: openai, chat, POST, jwt, assertion?, no extra, not eos, meta
		2, 20, '{', '"', 'm', 'o', 'd', 'e', 'l', '"', ':', '"', 'g', 'p', 't', '"', ',', '"', 'x', '"', ':', '1', '}', ' ', 0,
		3, 0, 0, 1, 0, 1,
		4, 6, 'd', 'a', 't', 'a', ':', ' ', 0,
	}
	f.Add(happy, byte(0), uint8(0))
	f.Add(happy, byte(1), uint8(0))
	f.Add(happy, byte(2), uint8(0))
	f.Add([]byte{7, 5, 6, 3, 4, 2, 0}, byte(0), uint8(1))
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7, 0, 1, 2, 3}, byte(0), uint8(2))
	f.Fuzz(func(t *testing.T, data []byte, decision byte, cfgSel uint8) {
		client := &fuzzClient{decision: decision, settled: map[string]int{}, aborted: map[string]int{}}
		cfg := DefaultConfig()
		cfg.IdentityHeader = "x-corp-jwt"
		cfg.MaxRequestBodyBytes = 1024 // the minimum, so a few body chunks overflow it
		cfg.MaxUnaryUsageBytes = 64
		cfg.RequireBAICTokenBudget = cfgSel%2 == 1
		cfg.AllowRequestTransform = cfgSel%3 != 2
		srv, err := NewServer(client, cfg)
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		stream := &fakeProcessStream{ctx: ctx, in: decodeProcessingSequence(data)}
		_ = srv.Process(stream) // an error ends the stream; Envoy then applies failure_mode_allow=false

		for i, resp := range stream.sent {
			imm := resp.GetImmediateResponse()
			if imm == nil {
				continue
			}
			if i != len(stream.sent)-1 {
				t.Fatalf("sent %d more responses after an immediate response", len(stream.sent)-1-i)
			}
			if code := int(imm.GetStatus().GetCode()); code >= 200 && code < 300 {
				t.Fatalf("immediate response with success status %d", code)
			}
		}
		if client.decision%3 != 0 && client.evaluated > 0 {
			for _, resp := range stream.sent {
				if rb := resp.GetRequestBody(); rb != nil {
					t.Fatalf("request body continued after the evaluator refused or failed: %+v", rb)
				}
			}
		}
		for id, n := range client.settled {
			if n > 1 || client.aborted[id] > 0 {
				t.Fatalf("reservation %s settled %d times and aborted %d times", id, n, client.aborted[id])
			}
		}
		for id, n := range client.aborted {
			if n > 1 {
				t.Fatalf("reservation %s aborted %d times", id, n)
			}
		}
	})
}
