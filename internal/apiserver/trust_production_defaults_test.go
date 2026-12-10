package apiserver

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/pkg/attestation"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/receipts"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func viewerPrincipalID(t *testing.T, srv *authzServer) string {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.handler.ServeHTTP(rec, authzRequest(http.MethodGet, "/api/v1/iam/whoami", string(callerViewer), ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("whoami viewer = %d (%s)", rec.Code, rec.Body.String())
	}
	var who struct {
		Identity struct {
			PrincipalID string `json:"principal_id"`
		} `json:"identity"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &who); err != nil || who.Identity.PrincipalID == "" {
		t.Fatalf("decode viewer principal_id: %v (%s)", err, rec.Body.String())
	}
	return who.Identity.PrincipalID
}

func apiErrorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var errBody struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &errBody)
	if errBody.Code != "" {
		return errBody.Code
	}
	return rec.Header().Get(errorcode.Header)
}

func signedAttestationBody(t *testing.T, principalID string, priv ed25519.PrivateKey, keyID, runID, reqID string, unsigned bool) []byte {
	t.Helper()
	one := 1
	seccomp := true
	draft := attestation.WorkspaceAttestation{
		TenantID:    authzHomeTenant,
		RunID:       runID,
		RequestID:   reqID,
		PrincipalID: principalID,
		Workspace: attestation.WorkspaceSnapshot{
			BeforeTreeHash: "sha256:" + string(bytes.Repeat([]byte("a"), 64)),
			AfterTreeHash:  "sha256:" + string(bytes.Repeat([]byte("b"), 64)),
			DiffDigest:     "sha256:" + string(bytes.Repeat([]byte("c"), 64)),
			ChangedFiles:   &one,
		},
		Sandbox: attestation.SandboxPosture{
			Runtime:         attestation.RuntimeBwrap,
			IsolationLevel:  attestation.IsolationKernel,
			NetworkPolicy:   attestation.NetworkDenyAll,
			SeccompEnforced: &seccomp,
		},
	}
	payload := map[string]any{
		"run_id":     draft.RunID,
		"request_id": draft.RequestID,
		"workspace":  draft.Workspace,
		"sandbox":    draft.Sandbox,
	}
	if !unsigned {
		if err := attestation.SignAttestation(&draft, keyID, priv); err != nil {
			t.Fatalf("SignAttestation: %v", err)
		}
		payload["runner_key_id"] = draft.RunnerKeyID
		payload["runner_public_key_pem"] = draft.RunnerPublicKeyPEM
		payload["runner_signature"] = draft.RunnerSignature
	}
	raw, _ := json.Marshal(payload)
	return raw
}

func TestAPIServerProductionTrustDefaults_AuditSignerAndAttestationPinning(t *testing.T) {
	pubA, privA, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey A: %v", err)
	}
	_, privB, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey B: %v", err)
	}
	pubAPEM, err := receipts.MarshalPublicKeyPEM(pubA)
	if err != nil {
		t.Fatalf("MarshalPublicKeyPEM: %v", err)
	}

	t.Run("production mode without audit key fails closed on checkpoint", func(t *testing.T) {
		t.Setenv("AIPLEX_AUDIT_SIGNING_KEY_PEM", "")
		t.Setenv("AIPLEX_AUDIT_SIGNING_KEY_FILE", "")
		t.Setenv("AIPLEX_AUDIT_ALLOW_EPHEMERAL_SIGNER", "")

		srv := newAuthzServerWithOptions(t, resources.NewMemoryStore(), serverOptions{}, func(cfg *config.Config) {
			cfg.DevelopmentMode = false
		})
		rec := httptest.NewRecorder()
		srv.handler.ServeHTTP(rec, authzRequest(http.MethodGet, "/api/v1/audit/checkpoint", string(callerAdmin), ""))
		if rec.Code != http.StatusServiceUnavailable || apiErrorCode(t, rec) != "AUDIT_CHECKPOINT_UNAVAILABLE" {
			t.Fatalf("prod checkpoint without key = %d (%s) body=%s, want 503 AUDIT_CHECKPOINT_UNAVAILABLE",
				rec.Code, apiErrorCode(t, rec), rec.Body.String())
		}
	})

	t.Run("production mode with pinned audit key signs with that key", func(t *testing.T) {
		privPEM, err := receipts.MarshalPrivateKeyPEM(privA)
		if err != nil {
			t.Fatalf("MarshalPrivateKeyPEM: %v", err)
		}
		t.Setenv("AIPLEX_AUDIT_SIGNING_KEY_ID", "prod-k1")
		t.Setenv("AIPLEX_AUDIT_SIGNING_KEY_PEM", privPEM)
		t.Setenv("AIPLEX_AUDIT_ALLOW_EPHEMERAL_SIGNER", "")

		srv := newAuthzServerWithOptions(t, resources.NewMemoryStore(), serverOptions{}, func(cfg *config.Config) {
			cfg.DevelopmentMode = false
		})
		rec := httptest.NewRecorder()
		srv.handler.ServeHTTP(rec, authzRequest(http.MethodGet, "/api/v1/audit/checkpoint", string(callerAdmin), ""))
		if rec.Code != http.StatusOK {
			t.Fatalf("prod checkpoint with key = %d (%s)", rec.Code, rec.Body.String())
		}
		var cp receipts.Checkpoint
		if err := json.Unmarshal(rec.Body.Bytes(), &cp); err != nil {
			t.Fatalf("decode checkpoint: %v", err)
		}
		if cp.KeyID != "prod-k1" {
			t.Fatalf("checkpoint key_id = %q, want prod-k1", cp.KeyID)
		}
		if err := receipts.VerifyCheckpoint(cp, pubA); err != nil {
			t.Fatalf("VerifyCheckpoint failed: %v", err)
		}
		parsedPub, err := receipts.ParseEd25519PublicKeyPEM(cp.PublicKeyPEM)
		if err != nil || !parsedPub.Equal(pubA) {
			t.Fatalf("checkpoint used unexpected public key (err=%v)", err)
		}
	})

	t.Run("production mode without pinned runner key refuses self-signed attestation but allows unsigned", func(t *testing.T) {
		t.Setenv("AIPLEX_ATTESTATION_RUNNER_PUBKEY_PEM", "")
		t.Setenv("AIPLEX_ATTESTATION_ALLOW_UNPINNED_KEY", "")

		srv := newAuthzServerWithOptions(t, resources.NewMemoryStore(), serverOptions{}, func(cfg *config.Config) {
			cfg.DevelopmentMode = false
		})
		principal := viewerPrincipalID(t, srv)

		recSigned := httptest.NewRecorder()
		srv.handler.ServeHTTP(recSigned, authzRequest(
			http.MethodPost,
			"/api/v1/attestations",
			string(callerViewer),
			string(signedAttestationBody(t, principal, privA, "rogue-key", "run-1", "req-1", false)),
		))
		if recSigned.Code != http.StatusBadRequest || apiErrorCode(t, recSigned) != "INVALID_SIGNATURE" {
			t.Fatalf("self-signed attestation in prod = %d (%s) body=%s, want 400 INVALID_SIGNATURE",
				recSigned.Code, apiErrorCode(t, recSigned), recSigned.Body.String())
		}

		recUnsigned := httptest.NewRecorder()
		srv.handler.ServeHTTP(recUnsigned, authzRequest(
			http.MethodPost,
			"/api/v1/attestations",
			string(callerViewer),
			string(signedAttestationBody(t, principal, nil, "", "run-2", "req-2", true)),
		))
		if recUnsigned.Code != http.StatusCreated {
			t.Fatalf("unsigned attestation = %d (%s), want 201", recUnsigned.Code, recUnsigned.Body.String())
		}
		var saved attestation.WorkspaceAttestation
		if err := json.Unmarshal(recUnsigned.Body.Bytes(), &saved); err != nil {
			t.Fatalf("decode unsigned attestation: %v", err)
		}
		if saved.SignatureStatus != attestation.SignatureStatusUnverified {
			t.Fatalf("unsigned signature_status = %q, want unverified", saved.SignatureStatus)
		}
	})

	t.Run("production mode with pinned runner key accepts pinned and rejects foreign key", func(t *testing.T) {
		t.Setenv("AIPLEX_ATTESTATION_RUNNER_PUBKEY_PEM", pubAPEM)
		t.Setenv("AIPLEX_ATTESTATION_ALLOW_UNPINNED_KEY", "")

		srv := newAuthzServerWithOptions(t, resources.NewMemoryStore(), serverOptions{}, func(cfg *config.Config) {
			cfg.DevelopmentMode = false
		})
		principal := viewerPrincipalID(t, srv)

		recOK := httptest.NewRecorder()
		srv.handler.ServeHTTP(recOK, authzRequest(
			http.MethodPost,
			"/api/v1/attestations",
			string(callerViewer),
			string(signedAttestationBody(t, principal, privA, "pinned-1", "run-ok", "req-ok", false)),
		))
		if recOK.Code != http.StatusCreated {
			t.Fatalf("pinned attestation = %d (%s), want 201", recOK.Code, recOK.Body.String())
		}
		var saved attestation.WorkspaceAttestation
		_ = json.Unmarshal(recOK.Body.Bytes(), &saved)
		if saved.SignatureStatus != attestation.SignatureStatusVerified {
			t.Fatalf("pinned signature_status = %q, want verified", saved.SignatureStatus)
		}

		recForeign := httptest.NewRecorder()
		srv.handler.ServeHTTP(recForeign, authzRequest(
			http.MethodPost,
			"/api/v1/attestations",
			string(callerViewer),
			string(signedAttestationBody(t, principal, privB, "foreign-1", "run-bad", "req-bad", false)),
		))
		if recForeign.Code != http.StatusBadRequest || apiErrorCode(t, recForeign) != "INVALID_SIGNATURE" {
			t.Fatalf("foreign-key attestation = %d (%s) body=%s, want 400 INVALID_SIGNATURE",
				recForeign.Code, apiErrorCode(t, recForeign), recForeign.Body.String())
		}
	})

	t.Run("development mode retains ephemeral audit signer and dev self-signed attestations", func(t *testing.T) {
		t.Setenv("AIPLEX_AUDIT_SIGNING_KEY_PEM", "")
		t.Setenv("AIPLEX_AUDIT_SIGNING_KEY_FILE", "")
		t.Setenv("AIPLEX_ATTESTATION_RUNNER_PUBKEY_PEM", "")

		srv := newAuthzServerWithOptions(t, resources.NewMemoryStore(), serverOptions{}, func(cfg *config.Config) {
			cfg.DevelopmentMode = true
		})
		principal := viewerPrincipalID(t, srv)

		recCP := httptest.NewRecorder()
		srv.handler.ServeHTTP(recCP, authzRequest(http.MethodGet, "/api/v1/audit/checkpoint", string(callerAdmin), ""))
		if recCP.Code != http.StatusOK {
			t.Fatalf("dev checkpoint = %d (%s), want 200", recCP.Code, recCP.Body.String())
		}

		recAtt := httptest.NewRecorder()
		srv.handler.ServeHTTP(recAtt, authzRequest(
			http.MethodPost,
			"/api/v1/attestations",
			string(callerViewer),
			string(signedAttestationBody(t, principal, privA, "dev-runner", "run-dev", "req-dev", false)),
		))
		if recAtt.Code != http.StatusCreated {
			t.Fatalf("dev self-signed attestation = %d (%s), want 201", recAtt.Code, recAtt.Body.String())
		}
		var saved attestation.WorkspaceAttestation
		_ = json.Unmarshal(recAtt.Body.Bytes(), &saved)
		if saved.SignatureStatus != attestation.SignatureStatusVerified {
			t.Fatalf("dev signature_status = %q, want verified", saved.SignatureStatus)
		}
	})
}
