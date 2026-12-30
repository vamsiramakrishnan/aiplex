package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/hooks"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func writeHookPolicy(h *ConnectedHandler, body, revision string) *httptest.ResponseRecorder {
	r := trustedConnectedRequest("/api/v1/hooks/policies/pii", body, nil)
	r.Method = http.MethodPut
	r.SetPathValue("id", "pii")
	r.Header.Set("If-Match", revision)
	w := httptest.NewRecorder()
	h.Resources(HookPolicyKind)(w, r)
	return w
}

func TestReplacingShadowPolicyRequiresExplicitMode(t *testing.T) {
	for _, mode := range []string{"omitted", "null", `""`, `"enforce"`, `"shadow"`} {
		t.Run(mode, func(t *testing.T) {
			store := resources.NewMemoryStore()
			h := cohesionHandler(t, store, "http://127.0.0.1:1")
			shadow := strings.Replace(hookPolicySpec, `"id":"pii"`, `"id":"pii","mode":"shadow"`, 1)
			putHookPolicy(t, store, shadow)
			body := hookPolicySpec
			if mode != "omitted" {
				body = strings.Replace(body, `"id":"pii"`, `"id":"pii","mode":`+mode, 1)
			}
			w := writeHookPolicy(h, body, "1")
			after, err := store.Get(t.Context(), "tenant", hooks.Kind, "pii")
			if err != nil {
				t.Fatal(err)
			}
			if mode == "omitted" || mode == "null" || mode == `""` {
				if w.Code != 400 || !strings.Contains(w.Body.String(), "requires explicit mode") || after.Revision != 1 || string(after.Spec) != shadow {
					t.Fatalf("implicit promotion: %d %s %+v", w.Code, w.Body, after)
				}
			} else {
				if w.Code != 200 || after.Revision != 2 || string(after.Spec) != body {
					t.Fatalf("explicit mode: %d %s %+v", w.Code, w.Body, after)
				}
			}
		})
	}
}

func TestLegacyEnforcingHookPolicyWritesStillWork(t *testing.T) {
	store := resources.NewMemoryStore()
	h := cohesionHandler(t, store, "http://127.0.0.1:1")
	for _, revision := range []string{"0", "1"} {
		w := writeHookPolicy(h, hookPolicySpec, revision)
		if w.Code != 200 {
			t.Fatalf("legacy enforcing write: %d %s", w.Code, w.Body)
		}
	}
}

// Install a shadow policy after the guard reads the previous revision and
// before the handler can commit. The client's If-Match may name either one.
type shadowAfterRead struct {
	resources.Store
	t *testing.T
}

func (s shadowAfterRead) Get(ctx context.Context, tenant, kind, id string) (resources.Record, error) {
	rec, err := s.Store.Get(ctx, tenant, kind, id)
	putHookPolicy(s.t, s.Store, strings.Replace(hookPolicySpec, `"id":"pii"`, `"id":"pii","mode":"shadow"`, 1))
	return rec, err
}

func TestImplicitHookModeRequiresCheckedRevision(t *testing.T) {
	for _, tc := range []struct {
		name, expected string
		prior          bool
	}{
		{"concurrent-create", "1", false},
		{"concurrent-replace", "2", true},
		{"stale-write", "1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := resources.NewMemoryStore()
			if tc.prior {
				putHookPolicy(t, store, hookPolicySpec)
			}
			h := cohesionHandler(t, shadowAfterRead{store, t}, "http://127.0.0.1:1")
			w := writeHookPolicy(h, hookPolicySpec, tc.expected)
			after, err := store.Get(t.Context(), "tenant", hooks.Kind, "pii")
			if err != nil || w.Code != 409 || !strings.Contains(string(after.Spec), `"mode":"shadow"`) {
				t.Fatalf("interleaved write: %d %s %+v %v", w.Code, w.Body, after, err)
			}
		})
	}
}

func TestImplicitHookModeLookupFailure(t *testing.T) {
	store := resources.NewMemoryStore()
	putHookPolicy(t, store, hookPolicySpec)
	h := cohesionHandler(t, cohesionReadFailure{store, hooks.Kind}, "http://127.0.0.1:1")
	w := writeHookPolicy(h, hookPolicySpec, "1")
	after, err := store.Get(t.Context(), "tenant", hooks.Kind, "pii")
	if err != nil || w.Code != 503 || strings.Contains(w.Body.String(), "temporary store failure") || after.Revision != 1 {
		t.Fatalf("unavailable lookup: %d %s %+v %v", w.Code, w.Body, after, err)
	}
}
