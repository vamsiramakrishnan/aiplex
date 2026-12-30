package modelapi

import (
	"context"
	"net/http"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
)

// benchmarkGatewayOptions builds the options NewGateway needs without a
// testing.T. The values are never used for a request: the benchmark only
// measures the work NewGateway does on every model request.
func benchmarkGatewayOptions() Options {
	return Options{
		HTTPClient: &http.Client{},
		Context: func(*http.Request) (contracts.RequestContext, error) {
			return contracts.RequestContext{}, nil
		},
		Authorize: func(context.Context, contracts.RequestContext, Surface, Operation, Metadata) error { return nil },
		Ownership: newOwnership(),
		TokenSource: TokenSourceFunc(func(context.Context) (string, error) {
			return "", nil
		}),
		Credential: CredentialFunc(func(context.Context, *http.Request) error { return nil }),
	}
}

// BenchmarkNewGatewayOpenAICompatible builds a gateway for an openai-compatible
// surface with a base path, which expands {base} in every route.
func BenchmarkNewGatewayOpenAICompatible(b *testing.B) {
	p := Provider{ID: ProviderOpenAICompatible, BasePath: "/api/compat"}
	s := Surface{ID: "bench-openai", Protocol: ProtocolOpenAIChat, Origin: "https://compat.example.com", Models: []string{"model-a", "model-b"}, Operations: ProviderOperations(ProviderOpenAICompatible), Provider: &p}
	benchmarkNewGateway(b, s)
}

// BenchmarkNewGatewayVertex builds a gateway for a Vertex (Google native)
// surface whose routes carry version, project, location, publisher and model.
func BenchmarkNewGatewayVertex(b *testing.B) {
	// WebSocket operations need a live dialer, which the benchmark leaves out.
	var ops []Operation
	for _, o := range GoogleOperations() {
		if o.Transport != WebSocket {
			ops = append(ops, o)
		}
	}
	s := Surface{ID: "bench-vertex", Protocol: "google-native", Origin: "https://us-central1-aiplatform.googleapis.com", APIVersion: "v1", Project: "bench-project", Location: "us-central1", Publisher: "google", Endpoint: "openapi", Models: []string{"model-a", "model-b"}, Operations: ops}
	benchmarkNewGateway(b, s)
}

func benchmarkNewGateway(b *testing.B, s Surface) {
	b.Helper()
	opts := benchmarkGatewayOptions()
	if _, err := NewGateway(s, opts); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := NewGateway(s, opts); err != nil {
			b.Fatal(err)
		}
	}
}
