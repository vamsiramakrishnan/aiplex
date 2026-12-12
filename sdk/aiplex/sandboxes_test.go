package aiplex

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestSandboxMethods(t *testing.T) {
	var wantAction string
	req := SandboxRequest{ID: "lease-1", Generation: 2, Receipt: &SandboxReceipt{ID: "r1", Outcome: "unknown"}}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/api/v1/sandboxes/"+wantAction || r.Header.Get("Authorization") != "Bearer scheduler" {
			t.Errorf("unexpected sandbox request %s %s", r.Method, r.URL)
		}
		var got SandboxRequest
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil || !reflect.DeepEqual(got, req) {
			t.Errorf("got %+v: %v", got, err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"lease-1","generation":2,"receipt":{"id":"r1","outcome":"unknown","cpu_millis_seconds":0}}`))
	}))
	defer s.Close()
	c := NewClient(s.URL, WithToken("scheduler"))
	for action, fn := range map[string]func(context.Context, SandboxRequest) (*SandboxLease, error){
		"admit": c.AdmitSandbox, "reserve": c.ReserveSandbox, "activate": c.ActivateSandbox,
		"renew": c.RenewSandbox, "cancel": c.CancelSandbox, "settle": c.SettleSandbox, "reconcile": c.ReconcileSandboxLease,
	} {
		wantAction = action
		l, err := fn(context.Background(), req)
		if err != nil || l.ID != "lease-1" || l.Generation != 2 || l.Receipt == nil || l.Receipt.CPUMillisSeconds == nil || l.Receipt.StorageBytesSeconds != nil {
			t.Fatal(action, l, err)
		}
	}
}

func TestSandboxRejectsInvalidInputBeforeRequest(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("invalid input reached server") }))
	defer s.Close()
	c := NewClient(s.URL)
	for _, id := range []string{"", "..", "a/b"} {
		if _, err := c.GetSandboxLease(context.Background(), id); err == nil {
			t.Fatal(id)
		}
	}
	if _, err := c.PutSandboxPolicy(context.Background(), SandboxPolicy{Revision: 4}, 0); err == nil {
		t.Fatal("accepted stale policy")
	}
}
