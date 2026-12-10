package api

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/attestation"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func TestAttestationInterrogateSignaturesNilPreservationAndIsolation(t *testing.T) {
	resStore := resources.NewMemoryStore()
	trustedPub, trustedPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey trusted: %v", err)
	}
	_, attackerPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey attacker: %v", err)
	}

	attStore := attestation.NewStore(resStore, attestation.WithPinnedPublicKey(trustedPub))
	tenantFn := func(r *http.Request) (string, error) {
		if tv := r.Header.Get("X-Test-Tenant"); tv != "" {
			return tv, nil
		}
		return "acme", nil
	}
	attH := NewAttestationHandler(attStore, tenantFn, false)
	ledger := usageledger.NewMemoryStore()
	usageH := NewUsageHandler(ledger, tenantFn, false)
	usageH.Attestations = attStore

	withHeaderCaller := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			principal := r.Header.Get("X-Test-Principal")
			if principal == "" {
				principal = "alice@acme.test"
			}
			id := &models.WIFIdentity{PrincipalID: principal}
			acc := &models.ResolvedAccess{Identity: *id}
			ctx := context.WithValue(context.WithValue(r.Context(), keyWIFIdentity, id), keyWIFAccess, acc)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}

	r := chi.NewRouter()
	r.Route("/api/v1", func(r chi.Router) {
		r.Use(withHeaderCaller)
		r.Post("/attestations", attH.Create)
		r.Get("/attestations", attH.List)
		r.Get("/attestations/{id}", attH.Get)
		r.Get("/usage/requests/{id}/explanation", usageH.ExplainRequest)
	})

	postAtt := func(req createAttestationRequest, principal, tenant string) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(req)
		httpReq := httptest.NewRequest(http.MethodPost, "/api/v1/attestations", bytes.NewReader(raw))
		httpReq.Header.Set("Content-Type", "application/json")
		if principal != "" {
			httpReq.Header.Set("X-Test-Principal", principal)
		}
		if tenant != "" {
			httpReq.Header.Set("X-Test-Tenant", tenant)
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httpReq)
		return rec
	}

	valid := attestation.WorkspaceAttestation{
		TenantID:      "acme",
		RunID:         "run-1",
		RequestID:     "req-1",
		AccessPointID: "local",
		PrincipalID:   "alice@acme.test",
		Workspace: attestation.WorkspaceSnapshot{
			BeforeTreeHash: "sha256:" + strings.Repeat("a", 64),
			AfterTreeHash:  "sha256:" + strings.Repeat("b", 64),
		},
		Sandbox: attestation.SandboxPosture{
			Runtime:        attestation.RuntimeBwrap,
			IsolationLevel: attestation.IsolationKernel,
			NetworkPolicy:  attestation.NetworkDenyAll,
		},
		RunnerKeyID: "runner-1",
	}
	if err := attestation.SignAttestation(&valid, "runner-1", trustedPriv); err != nil {
		t.Fatalf("SignAttestation valid: %v", err)
	}

	// Submitting Alice's runner-signed attestation under Eve's identity must fail closed!
	if rec := postAtt(createAttestationRequest{
		RunID: valid.RunID, RequestID: valid.RequestID, AccessPointID: valid.AccessPointID,
		Workspace: valid.Workspace, Sandbox: valid.Sandbox,
		RunnerKeyID: valid.RunnerKeyID, RunnerPublicKeyPEM: valid.RunnerPublicKeyPEM, RunnerSignature: valid.RunnerSignature,
	}, "eve@acme.test", "acme"); rec.Code != http.StatusBadRequest {
		t.Fatalf("cross-principal signature replay = %d, want 400 body=%s", rec.Code, rec.Body.String())
	}

	// 1. Tampered field after SignAttestation rejected with 400.
	tampered := valid
	tampered.Workspace.AfterTreeHash = "sha256:" + strings.Repeat("f", 64)
	if rec := postAtt(createAttestationRequest{
		RunID: tampered.RunID, RequestID: tampered.RequestID, AccessPointID: tampered.AccessPointID,
		Workspace: tampered.Workspace, Sandbox: tampered.Sandbox,
		RunnerKeyID: tampered.RunnerKeyID, RunnerPublicKeyPEM: tampered.RunnerPublicKeyPEM, RunnerSignature: tampered.RunnerSignature,
	}, "alice@acme.test", "acme"); rec.Code != http.StatusBadRequest {
		t.Fatalf("tampered field after sign = %d, want 400 body=%s", rec.Code, rec.Body.String())
	}

	// 2. Pinned public key mismatch rejected even when embedded runner_public_key_pem matches attacker's own signature.
	attackerAtt := valid
	if err := attestation.SignAttestation(&attackerAtt, "attacker-key", attackerPriv); err != nil {
		t.Fatalf("SignAttestation attacker: %v", err)
	}
	if rec := postAtt(createAttestationRequest{
		RunID: attackerAtt.RunID, RequestID: attackerAtt.RequestID, AccessPointID: attackerAtt.AccessPointID,
		Workspace: attackerAtt.Workspace, Sandbox: attackerAtt.Sandbox,
		RunnerKeyID: attackerAtt.RunnerKeyID, RunnerPublicKeyPEM: attackerAtt.RunnerPublicKeyPEM, RunnerSignature: attackerAtt.RunnerSignature,
	}, "alice@acme.test", "acme"); rec.Code != http.StatusBadRequest {
		t.Fatalf("attacker self-signed key mismatch = %d, want 400 body=%s", rec.Code, rec.Body.String())
	}

	// 3. Forged/corrupted signature rejected fail-closed.
	if rec := postAtt(createAttestationRequest{
		RunID: valid.RunID, RequestID: valid.RequestID, Workspace: valid.Workspace, Sandbox: valid.Sandbox,
		RunnerKeyID: "runner-1", RunnerSignature: "not-valid-base64!!!",
	}, "alice@acme.test", "acme"); rec.Code != http.StatusBadRequest {
		t.Fatalf("corrupt signature = %d, want 400 body=%s", rec.Code, rec.Body.String())
	}

	// 4. Negative file count rejected with 400.
	negOne := -1
	negWS := valid.Workspace.Clone()
	negWS.ChangedFiles = &negOne
	if rec := postAtt(createAttestationRequest{
		RunID: valid.RunID, RequestID: valid.RequestID, Workspace: negWS, Sandbox: valid.Sandbox,
	}, "alice@acme.test", "acme"); rec.Code != http.StatusBadRequest {
		t.Fatalf("negative changed_files = %d, want 400 body=%s", rec.Code, rec.Body.String())
	}

	// 5. Valid signed attestation with omitted file counts & sandbox booleans preserves nil (never coerced to 0/false).
	okRec := postAtt(createAttestationRequest{
		RunID: valid.RunID, RequestID: valid.RequestID, AccessPointID: valid.AccessPointID,
		Workspace: valid.Workspace, Sandbox: valid.Sandbox,
		RunnerKeyID: valid.RunnerKeyID, RunnerPublicKeyPEM: valid.RunnerPublicKeyPEM, RunnerSignature: valid.RunnerSignature,
	}, "alice@acme.test", "acme")
	if okRec.Code != http.StatusCreated {
		t.Fatalf("valid attestation create = %d body=%s", okRec.Code, okRec.Body.String())
	}
	var created attestation.WorkspaceAttestation
	if err := json.Unmarshal(okRec.Body.Bytes(), &created); err != nil {
		t.Fatalf("unmarshal created: %v", err)
	}
	if created.Workspace.ChangedFiles != nil || created.Workspace.AddedFiles != nil || created.Sandbox.SeccompEnforced != nil || created.Sandbox.ReadOnlyBase != nil {
		t.Fatalf("omitted counts/booleans coerced instead of nil: workspace=%+v sandbox=%+v", created.Workspace, created.Sandbox)
	}
	if strings.Contains(okRec.Body.String(), `"changed_files":0`) || strings.Contains(okRec.Body.String(), `"seccomp_enforced":false`) {
		t.Fatalf("raw JSON coerced omitted unknown values to 0/false: %s", okRec.Body.String())
	}

	// 6. Cross-principal and cross-tenant visibility denial.
	bobReq := httptest.NewRequest(http.MethodGet, "/api/v1/attestations/"+created.ID, nil)
	bobReq.Header.Set("X-Test-Principal", "bob@acme.test")
	bobRec := httptest.NewRecorder()
	r.ServeHTTP(bobRec, bobReq)
	if bobRec.Code != http.StatusNotFound {
		t.Fatalf("cross-principal GET = %d, want 404 body=%s", bobRec.Code, bobRec.Body.String())
	}

	foreignReq := httptest.NewRequest(http.MethodGet, "/api/v1/attestations/"+created.ID, nil)
	foreignReq.Header.Set("X-Test-Principal", "alice@acme.test")
	foreignReq.Header.Set("X-Test-Tenant", "other-tenant")
	foreignRec := httptest.NewRecorder()
	r.ServeHTTP(foreignRec, foreignReq)
	if foreignRec.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant GET = %d, want 404 body=%s", foreignRec.Code, foreignRec.Body.String())
	}

	// 7. Correlation in requests explain returns only visible attestations for the request.
	bobAtt := valid
	bobAtt.PrincipalID = "bob@acme.test"
	bobAtt.RequestID = "req-1"
	bobAtt.RunID = "run-1"
	if err := attestation.SignAttestation(&bobAtt, "runner-1", trustedPriv); err != nil {
		t.Fatalf("SignAttestation bob: %v", err)
	}
	if rec := postAtt(createAttestationRequest{
		RunID: bobAtt.RunID, RequestID: bobAtt.RequestID, AccessPointID: bobAtt.AccessPointID, Workspace: bobAtt.Workspace, Sandbox: bobAtt.Sandbox,
		RunnerKeyID: bobAtt.RunnerKeyID, RunnerPublicKeyPEM: bobAtt.RunnerPublicKeyPEM, RunnerSignature: bobAtt.RunnerSignature,
	}, "bob@acme.test", "acme"); rec.Code != http.StatusCreated {
		t.Fatalf("create bob attestation = %d body=%s", rec.Code, rec.Body.String())
	}

	now := time.Now().UTC()
	if err := ledger.Append(context.Background(), usageledger.Record{
		ID: "rec-1", TenantID: "acme", RequestID: "req-1", PrincipalID: "alice@acme.test",
		Plane: usageledger.PlaneMCP, Operation: "tools/call", Status: usageledger.StatusOK,
		Source: usageledger.SourceManaged, Cost: usageledger.UnknownCost(), StartedAt: now, FinishedAt: now,
	}); err != nil {
		t.Fatalf("ledger.Append: %v", err)
	}

	expReq := httptest.NewRequest(http.MethodGet, "/api/v1/usage/requests/req-1/explanation", nil)
	expReq.Header.Set("X-Test-Principal", "alice@acme.test")
	expRec := httptest.NewRecorder()
	r.ServeHTTP(expRec, expReq)
	if expRec.Code != http.StatusOK {
		t.Fatalf("explanation = %d body=%s", expRec.Code, expRec.Body.String())
	}
	var exp usageledger.Explanation
	if err := json.Unmarshal(expRec.Body.Bytes(), &exp); err != nil {
		t.Fatalf("unmarshal explanation: %v", err)
	}
	if len(exp.Attestations) != 1 || exp.Attestations[0].ID != created.ID {
		t.Fatalf("explanation leaked or omitted attestations: got %+v, want only %s", exp.Attestations, created.ID)
	}
}
