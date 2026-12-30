package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// BenchmarkGatewayModelCall measures one non-streaming chat completion through
// an access point, from the request reaching the router to the answer written,
// against a local mock provider over loopback HTTP, with the in-memory usage
// ledger. It includes the mock's own time and the loopback round trip, so it
// bounds the gateway's overhead from above. Quota admission has its own
// benchmarks in pkg/quotaplex. Run with -cpuprofile and -memprofile to find
// where the time goes.
func BenchmarkGatewayModelCall(b *testing.B) {
	f := newRouteFixture(b)
	f.model(AccessPointModel{Name: "m", Backends: backends("a/m")})
	if w := f.chat(boundedHello); w.Code != http.StatusOK {
		b.Fatalf("warm-up call: %d %s", w.Code, w.Body)
	}
	b.ReportAllocs()
	for b.Loop() {
		r := httptest.NewRequest(http.MethodPost, "/ap/r/v1/chat/completions", strings.NewReader(boundedHello))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			b.Fatalf("call: %d %s", w.Code, w.Body)
		}
	}
	b.StopTimer()
	f.h.Ledger.Flush()
}
