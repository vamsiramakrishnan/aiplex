package api

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/attestation"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func TestAttestationHandlerAndExplainCorrelation(t *testing.T) {
	resStore := resources.NewMemoryStore()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	attStore := attestation.NewStore(resStore, attestation.WithPinnedPublicKey(pub))
	tenantFn := func(r *http.Request) (string, error) { return "acme", nil }
	attH := NewAttestationHandler(attStore, tenantFn, false)

	ledger := usageledger.NewMemoryStore()
	usageH := NewUsageHandler(ledger, tenantFn, false)
	usageH.Attestations = attStore

	withIdentity := func(principal, actor string, roles []models.IAMRole, h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			id := &models.WIFIdentity{PrincipalID: principal, ActorID: actor}
			acc := &models.ResolvedAccess{Identity: *id, Roles: roles}
			ctx := context.WithValue(context.WithValue(r.Context(), keyWIFIdentity, id), keyWIFAccess, acc)
			h(w, r.WithContext(ctx))
		}
	}

	router := chi.NewRouter()
	router.Route("/api/v1", func(r chi.Router) {
		r.Post("/attestations", withIdentity("alice@acme.test", "", nil, attH.Create))
		r.Get("/attestations", withIdentity("alice@acme.test", "", nil, attH.List))
		r.Get("/attestations/{id}", withIdentity("bob@acme.test", "", nil, attH.Get))
		r.Get("/usage/requests/{id}/explanation", withIdentity("alice@acme.test", "", nil, usageH.ExplainRequest))
	})

	// Build a signed attestation for alice.
	oneFile := 1
	seccomp := true
	draft := attestation.WorkspaceAttestation{
		TenantID:      "acme",
		RunID:         "run-abc",
		RequestID:     "req-root-1",
		AccessPointID: "local",
		PrincipalID:   "alice@acme.test",
		Workspace: attestation.WorkspaceSnapshot{
			BeforeTreeHash: "sha256:" + string(bytes.Repeat([]byte("a"), 64)),
			AfterTreeHash:  "sha256:" + string(bytes.Repeat([]byte("b"), 64)),
			DiffDigest:     "sha256:" + string(bytes.Repeat([]byte("c"), 64)),
			ChangedFiles:   &oneFile,
		},
		Sandbox: attestation.SandboxPosture{
			Runtime:         attestation.RuntimeBwrap,
			IsolationLevel:  attestation.IsolationKernel,
			NetworkPolicy:   attestation.NetworkDenyAll,
			SeccompEnforced: &seccomp,
		},
		RunnerKeyID: "runner-1",
	}
	if err := attestation.SignAttestation(&draft, "runner-1", priv); err != nil {
		t.Fatalf("SignAttestation: %v", err)
	}
	body, _ := json.Marshal(createAttestationRequest{
		RunID:              draft.RunID,
		RequestID:          draft.RequestID,
		AccessPointID:      draft.AccessPointID,
		CanonicalURI:       draft.CanonicalURI,
		Workspace:          draft.Workspace,
		Sandbox:            draft.Sandbox,
		RunnerKeyID:        draft.RunnerKeyID,
		RunnerPublicKeyPEM: draft.RunnerPublicKeyPEM,
		RunnerSignature:    draft.RunnerSignature,
	})
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/attestations", bytes.NewReader(body)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /attestations = %d body=%s", rec.Code, rec.Body.String())
	}
	var created attestation.WorkspaceAttestation
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created: %v", err)
	}
	if created.SignatureStatus != attestation.SignatureStatusVerified {
		t.Fatalf("signature_status = %q, want verified", created.SignatureStatus)
	}
	if created.PrincipalID != "alice@acme.test" {
		t.Fatalf("principal_id = %q, want alice@acme.test", created.PrincipalID)
	}

	// Bob cannot read Alice's attestation (must receive 404, no existence oracle).
	bobRec := httptest.NewRecorder()
	router.ServeHTTP(bobRec, httptest.NewRequest(http.MethodGet, "/api/v1/attestations/"+created.ID, nil))
	if bobRec.Code != http.StatusNotFound {
		t.Fatalf("GET other user's attestation = %d, want 404", bobRec.Code)
	}

	// Reject tampered signature fail-closed with 400.
	badBody, _ := json.Marshal(createAttestationRequest{
		RunID:           draft.RunID,
		RequestID:       draft.RequestID,
		Workspace:       draft.Workspace,
		Sandbox:         draft.Sandbox,
		RunnerKeyID:     "runner-1",
		RunnerSignature: "AAAA",
	})
	badRec := httptest.NewRecorder()
	router.ServeHTTP(badRec, httptest.NewRequest(http.MethodPost, "/api/v1/attestations", bytes.NewReader(badBody)))
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("POST tampered attestation = %d, want 400", badRec.Code)
	}

	// Also seed another principal's attestation on the same request_id to confirm explanation filters by visibility.
	_, err = attStore.Create(context.Background(), attestation.WorkspaceAttestation{
		TenantID:    "acme",
		RequestID:   "req-root-1",
		PrincipalID: "bob@acme.test",
		Workspace:   draft.Workspace,
		Sandbox:     attestation.SandboxPosture{},
	})
	if err != nil {
		t.Fatalf("seed bob attestation: %v", err)
	}

	now := time.Now().UTC()
	// Seed a usage record for alice under req-root-1.
	if err := ledger.Append(context.Background(), usageledger.Record{
		ID:          "rec-1",
		TenantID:    "acme",
		RequestID:   "req-root-1",
		PrincipalID: "alice@acme.test",
		Plane:       usageledger.PlaneLLM,
		Operation:   "chat.completions",
		Status:      usageledger.StatusOK,
		Source:      usageledger.SourceManaged,
		Cost:        usageledger.UnknownCost(),
		StartedAt:   now,
		FinishedAt:  now,
	}); err != nil {
		t.Fatalf("ledger.Append: %v", err)
	}

	expRec := httptest.NewRecorder()
	router.ServeHTTP(expRec, httptest.NewRequest(http.MethodGet, "/api/v1/usage/requests/req-root-1/explanation", nil))
	if expRec.Code != http.StatusOK {
		t.Fatalf("GET explanation = %d body=%s", expRec.Code, expRec.Body.String())
	}
	var exp usageledger.Explanation
	if err := json.Unmarshal(expRec.Body.Bytes(), &exp); err != nil {
		t.Fatalf("decode explanation: %v", err)
	}
	if len(exp.Attestations) != 1 || exp.Attestations[0].ID != created.ID {
		t.Fatalf("expected only alice's attestation %q, got %+v", created.ID, exp.Attestations)
	}
}
