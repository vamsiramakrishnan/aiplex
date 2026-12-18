package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/attestation"
	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
	"github.com/vamsiramakrishnan/aiplex/pkg/receipts"
)

func execCLICapture(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	root := newTestRootCmd(t)
	var out bytes.Buffer
	var errBuf bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errBuf)
	root.SetIn(strings.NewReader(stdin))
	root.SetArgs(args)
	err := root.Execute()
	return out.String() + errBuf.String(), err
}

func TestAuditCheckpointAndOfflineVerifyCLI(t *testing.T) {
	signer, err := receipts.NewEphemeralEd25519Signer("audit-k1")
	if err != nil {
		t.Fatal(err)
	}

	ctx := t.Context()
	store := audit.NewMemoryStore(20)
	base := time.Now().UTC().Add(-2 * time.Minute)
	if err := store.Append(ctx, audit.Event{
		Timestamp:    base,
		TenantID:     "acme",
		Action:       "create",
		ResourceKind: "budget",
		ResourceID:   "b1",
		StatusCode:   201,
		CanonicalURI: "aiplex://acme/budget/b1",
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Append(ctx, audit.Event{
		Timestamp:    base.Add(time.Second),
		TenantID:     "acme",
		Action:       "upsert",
		ResourceKind: "memory_namespace",
		ResourceID:   "ns1",
		StatusCode:   200,
		CanonicalURI: "aiplex://acme/memory/ns1",
	}); err != nil {
		t.Fatal(err)
	}
	page, err := store.List(ctx, "acme", audit.Filter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	var ndjson bytes.Buffer
	written, err := audit.WriteSignedExportNDJSON(ctx, store, "acme", audit.Filter{}, page, &ndjson, signer)
	if err != nil {
		t.Fatal(err)
	}
	head, err := store.ChainHead(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}

	tmpDir := t.TempDir()
	exportPath := filepath.Join(tmpDir, "audit.ndjson")
	pubPath := filepath.Join(tmpDir, "audit-pub.pem")
	if err := os.WriteFile(exportPath, ndjson.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pubPath, []byte(signer.PublicKeyPEM()), 0o600); err != nil {
		t.Fatal(err)
	}

	out, err := execCLICapture(t, "", "audit", "verify", exportPath, "--pubkey-pem", pubPath, "--url", "http://127.0.0.1:1")
	if err != nil {
		t.Fatalf("audit verify failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Signature OK: true") {
		t.Fatalf("unexpected audit verify output: %s", out)
	}

	// Tampering with an event must fail closed.
	tampered := strings.Replace(ndjson.String(), `"b1"`, `"b2"`, 1)
	tamperedPath := filepath.Join(tmpDir, "tampered.ndjson")
	if err := os.WriteFile(tamperedPath, []byte(tampered), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := execCLICapture(t, "", "audit", "verify", tamperedPath, "--pubkey-pem", pubPath); err == nil {
		t.Fatal("expected tampered audit stream to fail verification")
	}

	// Verify online audit checkpoint endpoint output.
	cp, err := signer.SignCheckpoint(receipts.Checkpoint{
		TenantID:   "acme",
		ChainSeq:   head.ChainSeq,
		HeadHash:   head.HeadHash,
		EventCount: uint64(written),
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/audit/checkpoint" {
			_ = json.NewEncoder(w).Encode(cp)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	cpOut, err := execCLICapture(t, "", "audit", "checkpoint", "--url", srv.URL, "--token", "tok")
	if err != nil {
		t.Fatalf("audit checkpoint failed: %v\n%s", err, cpOut)
	}
	if !strings.Contains(cpOut, head.HeadHash) {
		t.Fatalf("checkpoint output missing head hash: %s", cpOut)
	}
}

func TestApprovalsMemoryAndAttestationsCLI(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	att := attestation.WorkspaceAttestation{
		ID:        "att_0123456789abcdef01234567",
		TenantID:  "acme",
		RunID:     "run-1",
		RequestID: "req-1",
		Workspace: attestation.WorkspaceSnapshot{BeforeTreeHash: "sha256:" + strings.Repeat("a", 64)},
		Sandbox:   attestation.SandboxPosture{Runtime: attestation.RuntimeBwrap, IsolationLevel: attestation.IsolationKernel, NetworkPolicy: attestation.NetworkDenyAll},
	}
	if err := attestation.SignAttestation(&att, "runner-k1", priv); err != nil {
		t.Fatal(err)
	}
	pubDER, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	pubPEM := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER})
	tmpDir := t.TempDir()
	attPath := filepath.Join(tmpDir, "att.json")
	pubPath := filepath.Join(tmpDir, "runner.pem")
	rawAtt, _ := json.Marshal(att)
	if err := os.WriteFile(attPath, rawAtt, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pubPath, pubPEM, 0o600); err != nil {
		t.Fatal(err)
	}

	verifyOut, err := execCLICapture(t, "", "attestations", "verify", attPath, "--pubkey-pem", pubPath)
	if err != nil {
		t.Fatalf("attestations verify failed: %v\n%s", err, verifyOut)
	}
	if !strings.Contains(verifyOut, "Verified attestation") {
		t.Fatalf("unexpected attestations verify output: %s", verifyOut)
	}
	tamperedAtt := strings.Replace(string(rawAtt), `"run-1"`, `"run-2"`, 1)
	tamperedPath := filepath.Join(tmpDir, "att-bad.json")
	if err := os.WriteFile(tamperedPath, []byte(tamperedAtt), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := execCLICapture(t, "", "attestations", "verify", tamperedPath, "--pubkey-pem", pubPath); err == nil {
		t.Fatal("expected tampered attestation to fail verification")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/approvals":
			_, _ = w.Write([]byte(`{"approvals":[{"id":"elev_0123456789abcdef01234567","tenant_id":"acme","plane":"tool","status":"pending","principal_id":"alice","canonical_uri":"aiplex://acme/tool/github/delete","max_uses":1}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/approvals/elev_0123456789abcdef01234567/approve":
			_, _ = w.Write([]byte(`{"id":"elev_0123456789abcdef01234567","tenant_id":"acme","plane":"tool","status":"approved","decision_reason":"INC-1"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/memory/namespaces":
			_, _ = w.Write([]byte(`{"namespaces":[{"id":"team-notes","visibility":"tenant","max_entries":100,"max_value_bytes":4096,"max_ttl_seconds":3600,"revision":1}]}`))
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/memory/namespaces/team-notes/entries/runbook/deploy":
			_, _ = w.Write([]byte(`{"namespace":"team-notes","key":"runbook/deploy","text":"canary","revision":1}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/memory/namespaces/team-notes/search":
			_, _ = w.Write([]byte(`{"results":[{"score":0.88,"entry":{"namespace":"team-notes","key":"runbook/deploy","text":"canary","revision":1}}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/marketplace":
			if got := r.URL.Query().Get("plane"); got != "memory" {
				t.Fatalf("marketplace plane = %q, want memory", got)
			}
			_, _ = w.Write([]byte(`{"entries":[{"id":"team-notes","plane":"memory","resource_kind":"memory-namespace","name":"Team Notes","visibility":"tenant"}],"total":1,"limit":50,"offset":0}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/attestations":
			serverAtt := att
			serverAtt.SignatureStatus = attestation.SignatureStatusVerified
			_ = json.NewEncoder(w).Encode(map[string]any{"attestations": []attestation.WorkspaceAttestation{serverAtt}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"approvals", "list"}, "elev_0123456789abcdef01234567"},
		{[]string{"approvals", "approve", "elev_0123456789abcdef01234567", "--reason", "INC-1"}, "approved"},
		{[]string{"memory", "namespaces", "list"}, "team-notes"},
		{[]string{"memory", "entries", "put", "team-notes", "runbook/deploy", "--text", "canary"}, "runbook/deploy"},
		{[]string{"memory", "search", "team-notes", "--query", "canary"}, "0.880"},
		{[]string{"marketplace", "list", "--plane", "memory"}, "team-notes"},
		{[]string{"attestations", "list"}, "verified"},
	} {
		args := append(tc.args, "--url", srv.URL, "--token", "tok")
		got, err := execCLICapture(t, "", args...)
		if err != nil {
			t.Fatalf("%v failed: %v\n%s", tc.args, err, got)
		}
		if !strings.Contains(got, tc.want) {
			t.Fatalf("%v output %q missing %q", tc.args, got, tc.want)
		}
	}
}
