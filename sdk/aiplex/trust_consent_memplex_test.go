package aiplex_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func TestTrustConsentMemPlexAndAttestationClients(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.RequestURI()+"|"+r.Header.Get("If-Match"))
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/audit/checkpoint":
			_, _ = w.Write([]byte(`{"tenant_id":"acme","event_count":3,"head_hash":"sha256:abc","key_id":"k1","signature":"sig"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/approvals":
			_, _ = w.Write([]byte(`{"approvals":[{"id":"elev_1","tenant_id":"acme","plane":"tool","status":"pending"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/approvals/elev_1":
			_, _ = w.Write([]byte(`{"id":"elev_1","tenant_id":"acme","plane":"tool","status":"pending"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/approvals/elev_1/approve":
			_, _ = w.Write([]byte(`{"id":"elev_1","tenant_id":"acme","plane":"tool","status":"approved"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/approvals/elev_1/deny":
			_, _ = w.Write([]byte(`{"id":"elev_1","tenant_id":"acme","plane":"tool","status":"denied"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/approvals/elev_1/revoke":
			_, _ = w.Write([]byte(`{"id":"elev_1","tenant_id":"acme","plane":"tool","status":"revoked"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/memory/namespaces":
			_, _ = w.Write([]byte(`{"namespaces":[{"id":"team-notes","visibility":"tenant","max_entries":100,"max_value_bytes":1024,"max_ttl_seconds":3600,"revision":1}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/memory/namespaces":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"team-notes","visibility":"tenant","max_entries":100,"max_value_bytes":1024,"max_ttl_seconds":3600,"revision":1}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/memory/namespaces/team-notes":
			_, _ = w.Write([]byte(`{"id":"team-notes","visibility":"tenant","max_entries":100,"max_value_bytes":1024,"max_ttl_seconds":3600,"revision":1}`))
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/memory/namespaces/team-notes":
			_, _ = w.Write([]byte(`{"id":"team-notes","visibility":"tenant","max_entries":200,"max_value_bytes":1024,"max_ttl_seconds":3600,"revision":2}`))
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/memory/namespaces/team-notes/shares":
			_, _ = w.Write([]byte(`{"id":"team-notes","visibility":"shared","max_entries":200,"max_value_bytes":1024,"max_ttl_seconds":3600,"revision":3}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/memory/namespaces/team-notes":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/memory/namespaces/team-notes/entries":
			_, _ = w.Write([]byte(`{"namespace":"team-notes","entries":[{"namespace":"team-notes","key":"runbook/deploy","text":"ok","revision":1}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/memory/namespaces/team-notes/entries/runbook/deploy":
			_, _ = w.Write([]byte(`{"namespace":"team-notes","key":"runbook/deploy","text":"ok","revision":1}`))
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/memory/namespaces/team-notes/entries/runbook/deploy":
			_, _ = w.Write([]byte(`{"namespace":"team-notes","key":"runbook/deploy","text":"updated","revision":2}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/memory/namespaces/team-notes/entries/runbook/deploy":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/memory/namespaces/team-notes/search":
			_, _ = w.Write([]byte(`{"results":[{"score":0.9,"entry":{"namespace":"team-notes","key":"runbook/deploy","text":"ok","revision":1}}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/attestations":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"att_1","tenant_id":"acme","run_id":"run-1","principal_id":"alice","signature_status":"unsigned"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/attestations":
			_, _ = w.Write([]byte(`{"attestations":[{"id":"att_1","tenant_id":"acme","run_id":"run-1","principal_id":"alice","signature_status":"unsigned"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/attestations/att_1":
			_, _ = w.Write([]byte(`{"id":"att_1","tenant_id":"acme","run_id":"run-1","principal_id":"alice","signature_status":"unsigned"}`))
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.RequestURI())
		}
	}))
	defer srv.Close()

	c := aiplex.NewClient(srv.URL, aiplex.WithToken("tok"))
	ctx := context.Background()

	cp, err := c.GetAuditCheckpoint(ctx)
	if err != nil || cp.HeadHash != "sha256:abc" {
		t.Fatalf("GetAuditCheckpoint: %+v %v", cp, err)
	}
	apps, err := c.ListApprovals(ctx, &aiplex.ApprovalListOptions{Status: "pending", Plane: "tool", Limit: 10})
	if err != nil || len(apps) != 1 || apps[0].ID != "elev_1" {
		t.Fatalf("ListApprovals: %+v %v", apps, err)
	}
	if _, err := c.GetApproval(ctx, "elev_1"); err != nil {
		t.Fatalf("GetApproval: %v", err)
	}
	if a, err := c.ApproveRequest(ctx, "elev_1", "ticket-1"); err != nil || a.Status != "approved" {
		t.Fatalf("ApproveRequest: %+v %v", a, err)
	}
	if a, err := c.DenyRequest(ctx, "elev_1", "no"); err != nil || a.Status != "denied" {
		t.Fatalf("DenyRequest: %+v %v", a, err)
	}
	if a, err := c.RevokeApproval(ctx, "elev_1", "done"); err != nil || a.Status != "revoked" {
		t.Fatalf("RevokeApproval: %+v %v", a, err)
	}

	nss, err := c.ListMemoryNamespaces(ctx, &aiplex.ListMemoryNamespacesOptions{Visibility: "tenant"})
	if err != nil || len(nss) != 1 {
		t.Fatalf("ListMemoryNamespaces: %+v %v", nss, err)
	}
	if _, err := c.CreateMemoryNamespace(ctx, aiplex.CreateMemoryNamespaceRequest{ID: "team-notes", Visibility: sharing.VisibilityTenant}); err != nil {
		t.Fatalf("CreateMemoryNamespace: %v", err)
	}
	if _, err := c.GetMemoryNamespace(ctx, "team-notes"); err != nil {
		t.Fatalf("GetMemoryNamespace: %v", err)
	}
	maxEntries := 200
	if _, err := c.UpdateMemoryNamespace(ctx, "team-notes", aiplex.UpdateMemoryNamespaceInput{MaxEntries: &maxEntries}, 1); err != nil {
		t.Fatalf("UpdateMemoryNamespace: %v", err)
	}
	if _, err := c.UpdateMemoryNamespaceShares(ctx, "team-notes", aiplex.UpdateMemorySharesRequest{Visibility: sharing.VisibilityShared}, 2); err != nil {
		t.Fatalf("UpdateMemoryNamespaceShares: %v", err)
	}
	if page, err := c.ListMemoryEntries(ctx, "team-notes", &aiplex.ListMemoryEntriesOptions{Prefix: "runbook/", Limit: 10}); err != nil || len(page.Entries) != 1 {
		t.Fatalf("ListMemoryEntries: %+v %v", page, err)
	}
	if _, err := c.GetMemoryEntry(ctx, "team-notes", "runbook/deploy"); err != nil {
		t.Fatalf("GetMemoryEntry: %v", err)
	}
	if _, err := c.PutMemoryEntry(ctx, "team-notes", "runbook/deploy", aiplex.PutMemoryEntryRequest{Text: "updated"}, 1); err != nil {
		t.Fatalf("PutMemoryEntry: %v", err)
	}
	if res, err := c.SearchMemory(ctx, "team-notes", aiplex.SearchMemoryRequest{Query: "deploy"}); err != nil || len(res) != 1 {
		t.Fatalf("SearchMemory: %+v %v", res, err)
	}
	if err := c.DeleteMemoryEntry(ctx, "team-notes", "runbook/deploy", 2); err != nil {
		t.Fatalf("DeleteMemoryEntry: %v", err)
	}
	if err := c.DeleteMemoryNamespace(ctx, "team-notes", 3); err != nil {
		t.Fatalf("DeleteMemoryNamespace: %v", err)
	}

	if _, err := c.GetMemoryEntry(ctx, "team-notes", "../escape"); err == nil {
		t.Fatal("expected traversal memory key to be rejected client-side")
	}

	att, err := c.CreateAttestation(ctx, aiplex.CreateAttestationRequest{
		RunID:     "run-1",
		Workspace: aiplex.WorkspaceSnapshot{AfterTreeHash: "sha256:0000000000000000000000000000000000000000000000000000000000000000"},
	})
	if err != nil || att.ID != "att_1" {
		t.Fatalf("CreateAttestation: %+v %v", att, err)
	}
	if list, err := c.ListAttestations(ctx, &aiplex.AttestationListOptions{RunID: "run-1"}); err != nil || len(list) != 1 {
		t.Fatalf("ListAttestations: %+v %v", list, err)
	}
	if _, err := c.GetAttestation(ctx, "att_1"); err != nil {
		t.Fatalf("GetAttestation: %v", err)
	}

	ap := aiplex.AccessPoint{ID: "local", CallerKinds: []string{"user"}, MemoryNamespaces: []string{"dev-team-notes"}}
	raw, err := json.Marshal(ap)
	if err != nil {
		t.Fatalf("Marshal AP: %v", err)
	}
	var decoded aiplex.AccessPoint
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("Unmarshal AP: %v", err)
	}
	if !reflect.DeepEqual(decoded.MemoryNamespaces, []string{"dev-team-notes"}) {
		t.Fatalf("MemoryNamespaces round-trip = %v, seen=%v", decoded.MemoryNamespaces, seen)
	}
}
