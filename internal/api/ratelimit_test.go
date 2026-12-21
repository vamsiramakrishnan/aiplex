package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"
)

func TestAnonymousRateLimitIsPerAddressNotPerConnection(t *testing.T) {
	h := RateLimit(5)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	limited := false
	for i := 0; i < 10; i++ {
		r := httptest.NewRequest("GET", "/healthz", nil)
		r.RemoteAddr = "192.0.2.7:" + strconv.Itoa(40000+i)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		limited = limited || w.Code == http.StatusTooManyRequests
	}
	if !limited {
		t.Fatal("a new source port bypassed the anonymous rate limit")
	}
}

func TestRateLimitClassesExemptProbesAndNativeAP429(t *testing.T) {
	h := RateLimitWithConfig(RateLimitConfig{
		GatewayRPM:   1,
		AdminRPM:     3,
		ExemptProbes: true,
	})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	send := func(path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, path, nil)
		r.RemoteAddr = "192.0.2.9:12345"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	// Probes are never limited.
	for range 5 {
		if w := send("/healthz"); w.Code != http.StatusOK {
			t.Fatalf("probe /healthz limited: %d", w.Code)
		}
	}

	// Gateway bucket exhausts at 1 RPM and returns Google-shaped 429 on BAIC /ap.
	if w := send("/ap/team/v1internal:streamGenerateContent"); w.Code != http.StatusOK {
		t.Fatalf("first gateway request = %d, want 200", w.Code)
	}
	w := send("/ap/team/v1internal:streamGenerateContent")
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "60" {
		t.Fatalf("second gateway request = %d headers=%v", w.Code, w.Header())
	}
	var gErr struct {
		Error struct {
			Code    int    `json:"code"`
			Status  string `json:"status"`
			Details []struct {
				Reason   string            `json:"reason"`
				Metadata map[string]string `json:"metadata"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &gErr); err != nil || gErr.Error.Status != "RESOURCE_EXHAUSTED" ||
		len(gErr.Error.Details) != 1 || gErr.Error.Details[0].Reason != "RATE_LIMITED" || gErr.Error.Details[0].Metadata["retryable"] != "true" {
		t.Fatalf("unexpected Google /ap 429 body: %s", w.Body.String())
	}

	// Admin/control class has its own independent 3 RPM bucket.
	for i := range 3 {
		if aw := send("/api/v1/usage/records"); aw.Code != http.StatusOK {
			t.Fatalf("admin request %d = %d, want 200 while gateway bucket exhausted", i+1, aw.Code)
		}
	}
	if aw := send("/api/v1/usage/records"); aw.Code != http.StatusTooManyRequests {
		t.Fatalf("4th admin request = %d, want 429", aw.Code)
	}
}

type fakeSharedRateStore struct {
	mu     sync.Mutex
	counts map[string]int
}

func (f *fakeSharedRateStore) Allow(_ context.Context, key string, limit int, _ time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.counts == nil {
		f.counts = map[string]int{}
	}
	f.counts[key]++
	return f.counts[key] <= limit, nil
}

func TestRateLimitSharedStoreAcrossReplicas(t *testing.T) {
	shared := &fakeSharedRateStore{}
	replicaA := RateLimitWithConfig(RateLimitConfig{GatewayRPM: 2, Store: shared})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	replicaB := RateLimitWithConfig(RateLimitConfig{GatewayRPM: 2, Store: shared})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	call := func(h http.Handler) int {
		r := httptest.NewRequest(http.MethodPost, "/ap/team/v1/chat/completions", nil)
		r.RemoteAddr = "192.0.2.55:9000"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if call(replicaA) != 200 || call(replicaB) != 200 {
		t.Fatal("first two calls across replicas should succeed")
	}
	if got := call(replicaA); got != 429 {
		t.Fatalf("third call across shared store = %d, want 429", got)
	}
}
