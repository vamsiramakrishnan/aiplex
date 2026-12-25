package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/elevation"
	"github.com/vamsiramakrishnan/aiplex/pkg/marketplace"
	"github.com/vamsiramakrishnan/aiplex/pkg/memplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func TestMemPlexControlAPMCPAndMarketplace(t *testing.T) {
	store := resources.NewMemoryStore()
	ledger := usageledger.NewMemoryStore()
	recorder := usageledger.NewRecorder(ledger)
	memSvc := memplex.NewService(store, memplex.WithHook(DefaultMemPlexHook()))
	elevStore := elevation.NewStore(store)
	tenantFn := func(r *http.Request) (string, error) { return "acme", nil }

	h := NewConnectedHandler(store, nil, tenantFn, nil, true)
	h.EnabledModules = map[string]bool{"memplex": true}
	h.MemPlex = memSvc
	h.Elevations = elevStore
	h.Ledger = recorder

	memH := NewMemPlexHandler(h)
	mktH := NewMarketplaceHandler(h, ledger)

	apSpec, _ := json.Marshal(map[string]any{
		"id":                "local",
		"caller_kinds":      []string{"user", "agent", "client"},
		"subjects":          map[string]any{},
		"memory_namespaces": []string{"team-notes"},
	})
	if _, err := store.Put(context.Background(), resources.Record{TenantID: "acme", Kind: AccessPointKind, ID: "local", Spec: apSpec}, 0); err != nil {
		t.Fatalf("put access point: %v", err)
	}

	withCaller := func(principal string, roles []models.IAMRole, next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := &models.WIFIdentity{PrincipalID: principal}
			acc := &models.ResolvedAccess{Identity: *id, Roles: roles, Scopes: []string{"*"}}
			ctx := context.WithValue(context.WithValue(r.Context(), keyWIFIdentity, id), keyWIFAccess, acc)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}

	router := chi.NewRouter()
	router.Route("/api/v1", func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler { return withCaller("alice@acme.test", nil, next) })
		memH.MountControlPlane(r)
		mktH.MountAPI(r)
	})
	router.Group(func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler { return withCaller("alice@acme.test", nil, next) })
		h.MountAccessPointEndpoints(r, memH.MountAccessPoint)
	})

	// 1. Create namespace with tenant visibility.
	createReq := `{"id":"team-notes","display_name":"Team notes","visibility":"tenant","tags":{"env":"dev"}}`
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/memory/namespaces", strings.NewReader(createReq)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /memory/namespaces = %d body=%s", rec.Code, rec.Body.String())
	}

	// 2. DefaultMemPlexHook blocks high-risk secret write.
	secretPut := `{"text":"leaked key AKIAIOSFODNN7EXAMPLE"}`
	secRec := httptest.NewRecorder()
	router.ServeHTTP(secRec, httptest.NewRequest(http.MethodPut, "/api/v1/memory/namespaces/team-notes/entries/creds/leaked", strings.NewReader(secretPut)))
	if secRec.Code != http.StatusForbidden {
		t.Fatalf("PUT secret entry = %d, want 403 body=%s", secRec.Code, secRec.Body.String())
	}

	// 3. DefaultMemPlexHook masks PII (email) before storage.
	piiPut := `{"text":"reach alice@example.com for deploy notes","tags":{"topic":"runbook"}}`
	piiRec := httptest.NewRecorder()
	router.ServeHTTP(piiRec, httptest.NewRequest(http.MethodPut, "/api/v1/memory/namespaces/team-notes/entries/runbook/deploy", strings.NewReader(piiPut)))
	if piiRec.Code != http.StatusOK {
		t.Fatalf("PUT PII entry = %d body=%s", piiRec.Code, piiRec.Body.String())
	}
	if !strings.Contains(piiRec.Body.String(), "[EMAIL]") || strings.Contains(piiRec.Body.String(), "alice@example.com") {
		t.Fatalf("expected PII email redacted in entry, got %s", piiRec.Body.String())
	}

	// 4. AP MCP tools/list exposes the 5 aiplex_memory__* tools even when mcplex is disabled.
	listReq := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	listHTTPReq := httptest.NewRequest(http.MethodPost, "/ap/local/mcp", strings.NewReader(listReq))
	listHTTPReq.Header.Set("Content-Type", "application/json")
	listRec := httptest.NewRecorder()
	router.ServeHTTP(listRec, listHTTPReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("MCP tools/list = %d body=%s", listRec.Code, listRec.Body.String())
	}
	for _, wantTool := range []string{"aiplex_memory__get", "aiplex_memory__put", "aiplex_memory__delete", "aiplex_memory__list", "aiplex_memory__search"} {
		if !strings.Contains(listRec.Body.String(), wantTool) {
			t.Fatalf("expected MCP tool %q in %s", wantTool, listRec.Body.String())
		}
	}

	// 5. MCP tools/call aiplex_memory__search finds the stored entry and records PlaneMemory in ledger.
	searchCall := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"aiplex_memory__search","arguments":{"namespace":"team-notes","query":"deploy notes"}}}`
	searchHTTPReq := httptest.NewRequest(http.MethodPost, "/ap/local/mcp", strings.NewReader(searchCall))
	searchHTTPReq.Header.Set("Content-Type", "application/json")
	searchRec := httptest.NewRecorder()
	router.ServeHTTP(searchRec, searchHTTPReq)
	if searchRec.Code != http.StatusOK || !strings.Contains(searchRec.Body.String(), "runbook/deploy") {
		t.Fatalf("MCP memory search = %d body=%s", searchRec.Code, searchRec.Body.String())
	}

	// 6. Access point REST GET and unattached namespace denial.
	apGetRec := httptest.NewRecorder()
	router.ServeHTTP(apGetRec, httptest.NewRequest(http.MethodGet, "/ap/local/memory/team-notes/entries/runbook/deploy", nil))
	if apGetRec.Code != http.StatusOK || !strings.Contains(apGetRec.Body.String(), "[EMAIL]") {
		t.Fatalf("AP GET entry = %d body=%s", apGetRec.Code, apGetRec.Body.String())
	}

	unattachedRec := httptest.NewRecorder()
	router.ServeHTTP(unattachedRec, httptest.NewRequest(http.MethodGet, "/ap/local/memory/other-ns/entries", nil))
	if unattachedRec.Code != http.StatusNotFound {
		t.Fatalf("AP GET unattached namespace = %d, want 404", unattachedRec.Code)
	}

	// 7. Marketplace discovery returns memory namespace under ?plane=memory.
	mktRec := httptest.NewRecorder()
	router.ServeHTTP(mktRec, httptest.NewRequest(http.MethodGet, "/api/v1/marketplace?plane="+marketplace.PlaneMemory, nil))
	if mktRec.Code != http.StatusOK || !strings.Contains(mktRec.Body.String(), "team-notes") {
		t.Fatalf("GET /marketplace?plane=memory = %d body=%s", mktRec.Code, mktRec.Body.String())
	}

	// 8. Access policy require_approval works on PlaneMemory writes.
	polSpec, _ := json.Marshal(accesspolicy.Policy{
		ID:     "mem-delete-stepup",
		Mode:   accesspolicy.ModeEnforce,
		Scope:  accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes: []string{accesspolicy.PlaneMemory},
		Rules: []accesspolicy.Rule{{
			ID:     "delete-stepup",
			Planes: []string{accesspolicy.PlaneMemory},
			Effect: accesspolicy.EffectRequireApproval,
			When:   `memory.operation == "memory.delete"`,
			Approval: &accesspolicy.ApprovalSpec{
				ApproverRoles: []string{string(models.RoleAdmin)},
				MaxUses:       1,
			},
		}},
	})
	if _, err := store.Put(context.Background(), resources.Record{TenantID: "acme", Kind: AccessPolicyKind, ID: "mem-delete-stepup", Spec: polSpec}, 0); err != nil {
		t.Fatalf("put mem policy: %v", err)
	}
	delRec := httptest.NewRecorder()
	router.ServeHTTP(delRec, httptest.NewRequest(http.MethodDelete, "/ap/local/memory/team-notes/entries/runbook/deploy", nil))
	if delRec.Code != http.StatusForbidden || delRec.Header().Get(elevationHeaderID) == "" {
		t.Fatalf("expected 403 APPROVAL_REQUIRED on memory.delete, got %d headers=%v body=%s", delRec.Code, delRec.Header(), delRec.Body.String())
	}

	recorder.Flush()
	page, err := ledger.List(context.Background(), "acme", usageledger.Query{Filter: usageledger.Filter{Plane: usageledger.PlaneMemory}, Limit: 20})
	if err != nil || len(page.Records) < 3 {
		t.Fatalf("expected at least 3 PlaneMemory usage records, got %+v err=%v", page.Records, err)
	}
}

func TestDefaultMemoryRulesRefuseSecretsAndMaskPersonalData(t *testing.T) {
	svc := memplex.NewService(resources.NewMemoryStore(), memplex.WithHook(DefaultMemPlexHook()))
	ann := sharing.Caller{TenantID: "t1", PrincipalID: "ann"}
	if _, err := svc.CreateNamespace(t.Context(), ann, memplex.NamespaceSpec{ID: "notes"}); err != nil {
		t.Fatal(err)
	}
	put := func(text, value string) (*memplex.Entry, error) {
		return svc.PutEntry(t.Context(), ann, memplex.PutEntryInput{Namespace: "notes", Key: "k", Text: text, Value: json.RawMessage(value)})
	}
	token := "ghp_" + strings.Repeat("a", 36)
	escaped := `\u0067` + token[1:]
	for _, entry := range [][2]string{
		{"see " + token, ""},
		{"", `{"a":[1,"see ` + token + `"]}`},
		{"", `["` + escaped + `"]`},
		{"", `"see\n` + token + `"`},
		{"", `{"a":{"` + token + `":1}}`},
		{"", `{"a":[1,{"` + token + `":1}]}`},
		{"", `{"` + escaped + `":1}`},
	} {
		if _, err := put(entry[0], entry[1]); !errors.Is(err, memplex.ErrHookDenied) || strings.Contains(err.Error(), token) {
			t.Errorf("%s: %v, want a refusal without the token", entry, err)
		}
	}

	entry, err := put("ann@example.com pays from GB82 WEST 1234 5698 7654 32", `{"started_at":1766653201116,"card":"4111 1111 1111 1111","ssn":"123-45-6789","number":4111111111111111}`)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"started_at":1766653201116,"card":"[CREDIT_CARD]","ssn":"[US_SSN]","number":4111111111111111}`; entry.Text != "[EMAIL] pays from [IBAN]" || string(entry.Value) != want {
		t.Errorf("stored %q and %s, want %s", entry.Text, entry.Value, want)
	}
}
