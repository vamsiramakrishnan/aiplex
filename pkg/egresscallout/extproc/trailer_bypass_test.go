package extproc

import (
	"context"
	"net/http"
	"testing"

	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
)

// A request body that does not end the stream (request trailers follow, and
// request_trailer_mode SKIP never delivers them) must be refused before
// admission instead of being continued upstream unevaluated. Found by
// FuzzExtProcProcessSequences.
func TestRequestBodyBeforeEndOfStreamIsRefusedNotContinued(t *testing.T) {
	client := &fuzzClient{decision: 0, settled: map[string]int{}, aborted: map[string]int{}}
	cfg := DefaultConfig()
	cfg.IdentityHeader = "x-corp-jwt"
	srv, err := NewServer(client, cfg)
	if err != nil {
		t.Fatal(err)
	}
	stream := &fakeProcessStream{ctx: context.Background(), in: []*extprocv3.ProcessingRequest{
		{
			MetadataContext: makeExtAuthzMeta(map[string]any{"principal_id": "alice@acme.test", "tenant_id": "tenant-1"}),
			Request: &extprocv3.ProcessingRequest_RequestHeaders{RequestHeaders: &extprocv3.HttpHeaders{
				Headers: makeHeaders(":authority", "api.openai.com", ":path", "/v1/chat/completions", ":method", "POST", "x-corp-jwt", "jwt"),
			}},
		},
		{Request: &extprocv3.ProcessingRequest_RequestBody{RequestBody: &extprocv3.HttpBody{
			Body: []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`), EndOfStream: false,
		}}},
		{Request: &extprocv3.ProcessingRequest_ResponseHeaders{ResponseHeaders: &extprocv3.HttpHeaders{
			Headers: makeHeaders(":status", "200", "content-type", "application/json"),
		}}},
	}}
	if err := srv.Process(stream); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if len(stream.sent) != 2 {
		t.Fatalf("want the header response and one refusal, got %d responses: %v", len(stream.sent), stream.sent)
	}
	imm := stream.sent[1].GetImmediateResponse()
	if imm == nil || int(imm.GetStatus().GetCode()) != http.StatusBadRequest {
		t.Fatalf("want an immediate 400, got %v", stream.sent[1])
	}
	if client.evaluated != 0 || len(client.settled) != 0 {
		t.Fatalf("evaluated %d times and settled %v for a refused request", client.evaluated, client.settled)
	}
}
