package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
	"github.com/vamsiramakrishnan/aiplex/pkg/receipts"
)

func TestAuditCheckpointAndSignedExport(t *testing.T) {
	store := audit.NewMemoryStore(0)
	signer, err := receipts.NewEphemeralEd25519Signer("audit-test-k1")
	if err != nil {
		t.Fatalf("NewEphemeralEd25519Signer: %v", err)
	}
	tenantFn := func(r *http.Request) (string, error) { return "acme", nil }
	auditH := &AuditHandler{Store: store, Tenant: tenantFn, Signer: signer}

	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			id := &models.WIFIdentity{PrincipalID: "alice@acme.test"}
			ctx := context.WithValue(req.Context(), keyWIFIdentity, id)
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	r.Use(AuditLogWithStore(auditWriterFixture(t, store), tenantFn, changeRoute))
	r.Route("/api/v1", func(r chi.Router) {
		auditH.Mount(r)
		r.Post("/budgets", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusCreated)
		})
		r.Post("/memory/namespaces", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusCreated)
		})
	})

	// Perform two control-plane mutations to build a hash chain with CanonicalURI.
	for _, target := range []string{"/api/v1/budgets", "/api/v1/memory/namespaces"} {
		req := httptest.NewRequest(http.MethodPost, target, nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("POST %s = %d, want 201", target, rec.Code)
		}
	}

	// Verify GET /api/v1/audit/checkpoint.
	cpReq := httptest.NewRequest(http.MethodGet, "/api/v1/audit/checkpoint", nil)
	cpRec := httptest.NewRecorder()
	r.ServeHTTP(cpRec, cpReq)
	if cpRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/audit/checkpoint = %d body=%s", cpRec.Code, cpRec.Body.String())
	}
	var cp receipts.Checkpoint
	if err := json.Unmarshal(cpRec.Body.Bytes(), &cp); err != nil {
		t.Fatalf("unmarshal checkpoint: %v", err)
	}
	if cp.ChainSeq != 2 || cp.EventCount != 2 {
		t.Fatalf("checkpoint seq/count = %d/%d, want 2/2", cp.ChainSeq, cp.EventCount)
	}
	if err := receipts.VerifyCheckpoint(cp, signer.PublicKey()); err != nil {
		t.Fatalf("VerifyCheckpoint failed: %v", err)
	}

	// Verify GET /api/v1/audit/export signed stream & canonical URI stamping.
	expReq := httptest.NewRequest(http.MethodGet, "/api/v1/audit/export", nil)
	expRec := httptest.NewRecorder()
	r.ServeHTTP(expRec, expReq)
	if expRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/audit/export = %d body=%s", expRec.Code, expRec.Body.String())
	}
	report, err := receipts.VerifyNDJSONAuditStream(bytes.NewReader(expRec.Body.Bytes()), signer.PublicKey())
	if err != nil {
		t.Fatalf("VerifyNDJSONAuditStream error: %v", err)
	}
	if !report.Valid || !report.SignatureValid || len(report.BrokenLinks) > 0 || report.EventCount != 2 || report.ChainedCount != 2 {
		t.Fatalf("unexpected verification report: %+v", report)
	}

	// Check audit log entries stored in store.
	page, err := store.List(t.Context(), "acme", audit.Filter{Limit: 10})
	if err != nil || len(page.Events) != 2 {
		t.Fatalf("List = %+v, err=%v", page, err)
	}
	// Fail-closed 503 when signer is missing.
	noSignerH := &AuditHandler{Store: store, Tenant: tenantFn, Signer: nil}
	noSignerRec := httptest.NewRecorder()
	noSignerH.Checkpoint(noSignerRec, httptest.NewRequest(http.MethodGet, "/api/v1/audit/checkpoint", nil))
	if noSignerRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("Checkpoint without signer = %d, want 503", noSignerRec.Code)
	}
}

func TestAuditCanonicalURI_AllGovernanceKinds(t *testing.T) {
	cases := map[string]string{
		"elevation_request":   "aiplex://acme/approval/elev-1",
		"alert_webhook":       "aiplex://acme/alert/wh-1",
		"deployment_plan":     "aiplex://acme/deployment/plan-1",
		"deployment_intent":   "aiplex://acme/deployment/intent-1",
		"delegation":          "aiplex://acme/delegation/del-1",
		"client_registration": "aiplex://acme/client/cli-1",
	}
	for kind, want := range cases {
		id := strings.TrimPrefix(want, want[:strings.LastIndex(want, "/")+1])
		if got := auditCanonicalURI("acme", kind, id); got != want {
			t.Fatalf("auditCanonicalURI(acme, %q, %q) = %q, want %q", kind, id, got, want)
		}
	}
}

// changeRoute is the rule of a route that changes something.
func changeRoute(*http.Request) (RouteRule, bool) { return RouteRule{}, true }

func auditWriterFixture(t *testing.T, store audit.Store) *AuditWriter {
	t.Helper()
	w := NewAuditWriter(store)
	t.Cleanup(func() { w.Close(context.Background()) })
	return w
}

// contextStore fails like a database when its caller's context has ended.
type contextStore struct{ audit.Store }

func (s contextStore) Append(ctx context.Context, e audit.Event) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.Store.Append(ctx, e)
}

func TestAuditRecordsAMutationWhoseCallerLeft(t *testing.T) {
	for name, test := range map[string]struct {
		answer func(http.ResponseWriter)
		status int
	}{
		"during the answer": {func(w http.ResponseWriter) { w.WriteHeader(http.StatusOK) }, 200},
		"before an answer":  {func(http.ResponseWriter) {}, 499},
	} {
		t.Run(name, func(t *testing.T) {
			store := audit.NewMemoryStore(0)
			ctx, leave := context.WithCancel(t.Context())
			writer := NewAuditWriter(contextStore{store})
			h := AuditLogWithStore(writer, fixedTenantResolver("acme"), changeRoute)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				leave()
				test.answer(w)
			}))
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/budgets/seat/adjustments:bulk", nil))
			writer.Close(t.Context())
			page, err := store.List(t.Context(), "acme", audit.Filter{})
			if err != nil || len(page.Events) != 1 || page.Events[0].StatusCode != test.status {
				t.Fatalf("%+v %v", page.Events, err)
			}
		})
	}
}
