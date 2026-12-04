package deploy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestAvailabilityProbeIsReadOnlyAndDoesNotExposeBackendErrors(t *testing.T) {
	var unavailable atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/version" {
			t.Error("mutating or unexpected probe", r.Method, r.URL.Path)
		}
		if unavailable.Load() {
			http.Error(w, "sensitive server detail", 503)
			return
		}
		w.Write([]byte(`{"gitVersion":"v1"}`))
	}))
	defer server.Close()
	client := NewLiveK8sClientConfigured(WithAPIServer(server.URL, server.Client(), "secret", "test"))
	got := client.Availability(context.Background())
	if !got.Ready || !got.Configured || got.State != "ready" {
		t.Fatalf("%+v", got)
	}
	unavailable.Store(true)
	got = client.Availability(context.Background())
	if got.Ready || !got.Configured || got.ReasonCode != "kubernetes_unavailable" {
		t.Fatalf("%+v", got)
	}
}
