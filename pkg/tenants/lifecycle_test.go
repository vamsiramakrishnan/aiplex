package tenants_test

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/tenants"
)

type directoryReaderFunc func(context.Context, string, string, string) (resources.Record, error)

func (f directoryReaderFunc) Get(ctx context.Context, namespace, kind, id string) (resources.Record, error) {
	return f(ctx, namespace, kind, id)
}

func newTestGate(t *testing.T, reader tenants.RecordReader, config tenants.Config) *tenants.Gate {
	t.Helper()
	gate, err := tenants.NewGate(reader, config)
	if err != nil {
		t.Fatal(err)
	}
	return gate
}

func expectTenantCode(t *testing.T, err error, code string) {
	t.Helper()
	var tenantErr *tenants.Error
	if !errors.As(err, &tenantErr) || tenantErr.Code != code {
		t.Fatalf("error = %v, want tenant code %q", err, code)
	}
}

func writeTenant(t *testing.T, store resources.Store, id, status string, expected uint64) resources.Record {
	t.Helper()
	spec := tenants.Spec{ID: id, Status: status}
	if err := spec.Validate(); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	record, err := store.Put(context.Background(), resources.Record{
		TenantID: tenants.PlatformNamespace, Kind: tenants.Kind, ID: id, Spec: raw,
	}, expected)
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func TestLifecycleUsesFreshReadsAndFencesReactivation(t *testing.T) {
	ctx := context.Background()
	store := resources.NewMemoryStore()
	first := writeTenant(t, store, "team", tenants.StatusActive, 0)
	var reads atomic.Int64
	reader := directoryReaderFunc(func(ctx context.Context, namespace, kind, id string) (resources.Record, error) {
		reads.Add(1)
		if namespace != tenants.PlatformNamespace || kind != tenants.Kind || id != "team" {
			t.Fatalf("read wrong directory coordinates: %q %q %q", namespace, kind, id)
		}
		return store.Get(ctx, namespace, kind, id)
	})
	gate := newTestGate(t, reader, tenants.Config{})
	admitted, err := gate.Admit(ctx, "team")
	if err != nil || admitted.TenantID() != "team" || admitted.Revision() != first.Revision || !admitted.Registered() || reads.Load() != 1 {
		t.Fatalf("first admission = %+v, err=%v, reads=%d", admitted, err, reads.Load())
	}
	if err := gate.Recheck(ctx, "team", admitted); err != nil || reads.Load() != 2 {
		t.Fatalf("unchanged dispatch: %v, reads=%d", err, reads.Load())
	}
	suspended := writeTenant(t, store, "team", tenants.StatusSuspended, first.Revision)
	expectTenantCode(t, gate.Recheck(ctx, "team", admitted), tenants.CodeSuspended)
	if reads.Load() != 3 {
		t.Fatalf("suspension was not read exactly once: %d", reads.Load())
	}
	_, err = gate.Admit(ctx, "team")
	expectTenantCode(t, err, tenants.CodeSuspended)
	reactivated := writeTenant(t, store, "team", tenants.StatusActive, suspended.Revision)
	expectTenantCode(t, gate.Recheck(ctx, "team", admitted), tenants.CodeChanged)
	if reads.Load() != 5 {
		t.Fatalf("reactivation was not read exactly once: %d", reads.Load())
	}
	fresh, err := gate.Admit(ctx, "team")
	if err != nil || fresh.Revision() != reactivated.Revision {
		t.Fatalf("fresh post-reactivation admission: %+v, %v", fresh, err)
	}
	if err := gate.Recheck(ctx, "team", fresh); err != nil || reads.Load() != 7 {
		t.Fatalf("fresh post-reactivation dispatch: %v, reads=%d", err, reads.Load())
	}
	// A request which missed the entire suspend/reactivate interval also fails;
	// the gate does not rely on a per-process memory of having seen suspension.
	older, err := gate.Admit(ctx, "team")
	if err != nil {
		t.Fatal(err)
	}
	pausedAgain := writeTenant(t, store, "team", tenants.StatusSuspended, reactivated.Revision)
	writeTenant(t, store, "team", tenants.StatusActive, pausedAgain.Revision)
	expectTenantCode(t, gate.Recheck(ctx, "team", older), tenants.CodeChanged)
}

func TestLifecycleMissingHomeCompatibilityIsExplicit(t *testing.T) {
	for _, test := range []struct {
		name, home, tenant string
		required           bool
		code               string
	}{
		{name: "legacy home", home: "home", tenant: "home"},
		{name: "required home", home: "home", tenant: "home", required: true, code: tenants.CodeNotRegistered},
		{name: "foreign without registration", home: "home", tenant: "foreign", code: tenants.CodeNotRegistered},
		{name: "foreign required", home: "home", tenant: "foreign", required: true, code: tenants.CodeNotRegistered},
		{name: "no configured home", tenant: "home", code: tenants.CodeNotRegistered},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := resources.NewMemoryStore()
			gate := newTestGate(t, store, tenants.Config{HomeTenantID: test.home, RequireRegistered: test.required})
			admitted, err := gate.Admit(context.Background(), test.tenant)
			if test.code != "" {
				expectTenantCode(t, err, test.code)
				return
			}
			if err != nil || admitted.Registered() || admitted.Revision() != 0 || admitted.TenantID() != test.tenant {
				t.Fatalf("legacy home admission: %+v, %v", admitted, err)
			}
			if err := gate.Recheck(context.Background(), test.tenant, admitted); err != nil {
				t.Fatal(err)
			}
			writeTenant(t, store, test.tenant, tenants.StatusActive, 0)
			expectTenantCode(t, gate.Recheck(context.Background(), test.tenant, admitted), tenants.CodeChanged)
		})
	}
	for _, required := range []bool{false, true} {
		store := resources.NewMemoryStore()
		writeTenant(t, store, "home", tenants.StatusSuspended, 0)
		gate := newTestGate(t, store, tenants.Config{HomeTenantID: "home", RequireRegistered: required})
		_, err := gate.Admit(context.Background(), "home")
		expectTenantCode(t, err, tenants.CodeSuspended)
	}
}

func TestLifecycleProofCannotChangeTenantOrIssuer(t *testing.T) {
	ctx := context.Background()
	store := resources.NewMemoryStore()
	writeTenant(t, store, "one", tenants.StatusActive, 0)
	writeTenant(t, store, "two", tenants.StatusActive, 0)
	first := newTestGate(t, store, tenants.Config{})
	second := newTestGate(t, store, tenants.Config{})
	proof, err := first.Admit(ctx, "one")
	if err != nil {
		t.Fatal(err)
	}
	expectTenantCode(t, first.Recheck(ctx, "two", proof), tenants.CodeChanged)
	expectTenantCode(t, second.Recheck(ctx, "one", proof), tenants.CodeChanged)
	expectTenantCode(t, first.Recheck(ctx, "one", tenants.Admission{}), tenants.CodeChanged)
	if err := first.Recheck(ctx, "one", proof); err != nil {
		t.Fatal(err)
	}
}

func TestLifecycleRejectsUnverifiableRecords(t *testing.T) {
	valid := resources.Record{TenantID: tenants.PlatformNamespace, Kind: tenants.Kind, ID: "home", Revision: 1, Spec: json.RawMessage(`{"id":"home","status":"active"}`)}
	tests := map[string]func(*resources.Record){
		"wrong namespace":   func(r *resources.Record) { r.TenantID = "other" },
		"wrong kind":        func(r *resources.Record) { r.Kind = "access-point" },
		"wrong record id":   func(r *resources.Record) { r.ID = "other" },
		"zero revision":     func(r *resources.Record) { r.Revision = 0 },
		"revision overflow": func(r *resources.Record) { r.Revision = math.MaxUint64 },
	}
	for name, raw := range map[string]string{
		"missing status":       `{"id":"home"}`,
		"null status":          `{"id":"home","status":null}`,
		"empty status":         `{"id":"home","status":""}`,
		"unknown status":       `{"id":"home","status":"retired"}`,
		"numeric status":       `{"id":"home","status":1}`,
		"missing identity":     `{"status":"active"}`,
		"wrong identity":       `{"id":"foreign","status":"active"}`,
		"normalized identity":  `{"id":" home ","status":"active"}`,
		"duplicate status":     `{"id":"home","status":"suspended","status":"active"}`,
		"escaped duplicate":    `{"id":"home","status":"suspended","\u0073tatus":"active"}`,
		"case-folded status":   `{"id":"home","Status":"active"}`,
		"case-folded identity": `{"ID":"home","status":"active"}`,
		"unknown field":        `{"id":"home","status":"active","future_privilege":true}`,
		"duplicate tag":        `{"id":"home","status":"active","tags":{"team":"one","team":"two"}}`,
		"invalid posture":      `{"id":"home","status":"active","isolation_tier":"unrecognized"}`,
		"invalid metadata":     `{"id":"home","status":"active","contact_email":"sensitive-invalid-value"}`,
		"null document":        `null`,
		"array document":       `[]`,
		"trailing document":    `{"id":"home","status":"active"} {}`,
		"invalid UTF-8":        "{\"id\":\"home\",\"status\":\"active\",\"description\":\"\xff\"}",
		"oversized document":   `{"id":"home","status":"active","description":"` + strings.Repeat("a", 1<<20) + `"}`,
	} {
		tests[name] = func(r *resources.Record) { r.Spec = json.RawMessage(raw) }
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			record := valid
			mutate(&record)
			reader := directoryReaderFunc(func(context.Context, string, string, string) (resources.Record, error) { return record, nil })
			gate := newTestGate(t, reader, tenants.Config{HomeTenantID: "home"})
			admitted, err := gate.Admit(context.Background(), "home")
			expectTenantCode(t, err, tenants.CodeUnavailable)
			if admitted.TenantID() != "" || admitted.Registered() || strings.Contains(err.Error(), "sensitive-invalid-value") {
				t.Fatalf("invalid record produced authority or leaked metadata: %+v, %v", admitted, err)
			}
		})
	}
}

func TestLifecycleStoreFailuresNeverBecomeLegacyAllowance(t *testing.T) {
	cause := errors.New("database password=private-marker")
	reader := directoryReaderFunc(func(context.Context, string, string, string) (resources.Record, error) {
		return resources.Record{}, cause
	})
	gate := newTestGate(t, reader, tenants.Config{HomeTenantID: "home"})
	_, err := gate.Admit(context.Background(), "home")
	expectTenantCode(t, err, tenants.CodeUnavailable)
	if !errors.Is(err, cause) || strings.Contains(err.Error(), "private-marker") {
		t.Fatalf("cause must remain inspectable without becoming public text: %v", err)
	}
}

func TestLifecycleDispatchOutageAndDeadlineRetainNoCachedAuthority(t *testing.T) {
	store := resources.NewMemoryStore()
	writeTenant(t, store, "home", tenants.StatusActive, 0)
	var unavailable atomic.Bool
	var reads atomic.Int64
	reader := directoryReaderFunc(func(ctx context.Context, namespace, kind, id string) (resources.Record, error) {
		reads.Add(1)
		if unavailable.Load() {
			return resources.Record{}, errors.New("private storage diagnostic")
		}
		return store.Get(ctx, namespace, kind, id)
	})
	gate := newTestGate(t, reader, tenants.Config{HomeTenantID: "home"})
	proof, err := gate.Admit(context.Background(), "home")
	if err != nil {
		t.Fatal(err)
	}
	unavailable.Store(true)
	err = gate.Recheck(context.Background(), "home", proof)
	expectTenantCode(t, err, tenants.CodeUnavailable)
	if reads.Load() != 2 || strings.Contains(err.Error(), "private storage diagnostic") {
		t.Fatalf("dispatch reused authority or exposed the store error: reads=%d, err=%v", reads.Load(), err)
	}
	unavailable.Store(false)
	if err := gate.Recheck(context.Background(), "home", proof); err != nil || reads.Load() != 3 {
		t.Fatalf("unchanged authority could not be verified after recovery: reads=%d, err=%v", reads.Load(), err)
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	err = gate.Recheck(ctx, "home", proof)
	expectTenantCode(t, err, tenants.CodeUnavailable)
	if !errors.Is(err, context.DeadlineExceeded) || reads.Load() != 3 {
		t.Fatalf("expired dispatch context was not preserved: reads=%d, err=%v", reads.Load(), err)
	}
}

func TestLifecycleCancellationCannotAuthorizeDispatch(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var reads atomic.Int64
	reader := directoryReaderFunc(func(context.Context, string, string, string) (resources.Record, error) {
		reads.Add(1)
		cancel()
		return resources.Record{TenantID: tenants.PlatformNamespace, Kind: tenants.Kind, ID: "home", Revision: 1, Spec: json.RawMessage(`{"id":"home","status":"active"}`)}, nil
	})
	gate := newTestGate(t, reader, tenants.Config{})
	_, err := gate.Admit(ctx, "home")
	expectTenantCode(t, err, tenants.CodeUnavailable)
	if !errors.Is(err, context.Canceled) || reads.Load() != 1 {
		t.Fatalf("cancelled read: %v, reads=%d", err, reads.Load())
	}
	_, err = gate.Admit(ctx, "home")
	expectTenantCode(t, err, tenants.CodeUnavailable)
	if reads.Load() != 1 {
		t.Fatal("already cancelled context caused another store read")
	}
}

func TestLifecycleValidatesConfiguredAndVerifiedIdentities(t *testing.T) {
	store := resources.NewMemoryStore()
	for _, id := range []string{"", " home", "home ", "UPPER", "__platform__", "a/b", "a,b", "a\n", strings.Repeat("a", 64)} {
		if tenants.ValidID(id) {
			t.Fatalf("accepted non-canonical identity %q", id)
		}
		if id != "" {
			if _, err := tenants.NewGate(store, tenants.Config{HomeTenantID: id}); err == nil {
				t.Fatalf("accepted non-canonical configured home %q", id)
			}
		}
		gate := newTestGate(t, store, tenants.Config{HomeTenantID: "home"})
		_, err := gate.Admit(context.Background(), id)
		expectTenantCode(t, err, tenants.CodeRequired)
	}
	for _, id := range []string{"home", "team-1.example", "0", strings.Repeat("a", 63)} {
		if !tenants.ValidID(id) {
			t.Fatalf("rejected canonical identity %q", id)
		}
	}
	if _, err := tenants.NewGate(nil, tenants.Config{}); err == nil {
		t.Fatal("accepted missing reader")
	}
	var nilFunction directoryReaderFunc
	if _, err := tenants.NewGate(nilFunction, tenants.Config{}); err == nil {
		t.Fatal("accepted typed-nil reader")
	}
	var nilGate *tenants.Gate
	_, err := nilGate.Admit(context.Background(), "home")
	expectTenantCode(t, err, tenants.CodeUnavailable)
	expectTenantCode(t, nilGate.Recheck(context.Background(), "home", tenants.Admission{}), tenants.CodeUnavailable)
}
