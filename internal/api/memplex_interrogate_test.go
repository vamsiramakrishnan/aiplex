package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/memplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func TestMemPlexInterrogateACLQuotaTTLAndConcurrency(t *testing.T) {
	store := resources.NewMemoryStore()

	nowMu := &sync.Mutex{}
	nowVal := time.Date(2026, 12, 9, 14, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return nowVal
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		nowVal = nowVal.Add(d)
		nowMu.Unlock()
	}

	memSvc := memplex.NewService(store, memplex.WithClock(clock), memplex.WithHook(DefaultMemPlexHook()))
	tenantFn := func(r *http.Request) (string, error) {
		if tv := r.Header.Get("X-Test-Tenant"); tv != "" {
			return tv, nil
		}
		return "acme", nil
	}
	h := NewConnectedHandler(store, nil, tenantFn, nil, true)
	h.EnabledModules = map[string]bool{"memplex": true}
	h.MemPlex = memSvc
	memH := NewMemPlexHandler(h)

	apSpec, _ := json.Marshal(map[string]any{
		"id":                "local",
		"caller_kinds":      []string{"user"},
		"subjects":          map[string]any{},
		"memory_namespaces": []string{"shared-eng"},
	})
	if _, err := store.Put(context.Background(), resources.Record{TenantID: "acme", Kind: AccessPointKind, ID: "local", Spec: apSpec}, 0); err != nil {
		t.Fatalf("put access point: %v", err)
	}

	// Dynamic caller middleware driven by headers so one router can test multiple callers cleanly.
	withHeaderCaller := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			principal := r.Header.Get("X-Test-Principal")
			if principal == "" {
				principal = "alice@acme.test"
			}
			var groups []string
			if rawGrp := r.Header.Get("X-Test-Groups"); rawGrp != "" {
				groups = strings.Split(rawGrp, ",")
			}
			groupsKnown := r.Header.Get("X-Test-Groups-Known") == "true"
			id := &models.WIFIdentity{
				PrincipalID: principal,
				IsWorkforce: true,
				Groups:      groups,
				GroupsKnown: groupsKnown,
			}
			if r.Header.Get("X-Test-Unverified-Evidence") == "true" {
				id.VerifiedEvidence = &models.IdentityEvidence{GroupsPresent: false, GroupsValid: false}
			}
			acc := &models.ResolvedAccess{
				Identity: *id,
				Scopes:   []string{"*"},
			}
			ctx := context.WithValue(context.WithValue(r.Context(), keyWIFIdentity, id), keyWIFAccess, acc)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}

	r := chi.NewRouter()
	r.Route("/api/v1", func(r chi.Router) {
		r.Use(withHeaderCaller)
		memH.MountControlPlane(r)
	})
	r.Group(func(r chi.Router) {
		r.Use(withHeaderCaller)
		h.MountAccessPointEndpoints(r, memH.MountAccessPoint)
	})

	doReq := func(method, path, body, principal string, groupsKnown bool, groups string, tenant string, headers ...string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if principal != "" {
			req.Header.Set("X-Test-Principal", principal)
		}
		if groupsKnown {
			req.Header.Set("X-Test-Groups-Known", "true")
		}
		if groups != "" {
			req.Header.Set("X-Test-Groups", groups)
		}
		if tenant != "" {
			req.Header.Set("X-Test-Tenant", tenant)
		}
		for i := 0; i+1 < len(headers); i += 2 {
			req.Header.Set(headers[i], headers[i+1])
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	// 1. Create private namespace as Alice with tight quotas (max_entries=2, max_value_bytes=64, max_ttl_seconds=60).
	privNS := `{"id":"alice-priv","visibility":"private","max_entries":2,"max_value_bytes":64,"max_ttl_seconds":60}`
	if rec := doReq(http.MethodPost, "/api/v1/memory/namespaces", privNS, "alice@acme.test", true, "eng", "acme"); rec.Code != http.StatusCreated {
		t.Fatalf("create alice-priv = %d body=%s", rec.Code, rec.Body.String())
	}

	// Cross-principal and cross-tenant isolation on private namespace (zero-oracle 404).
	if rec := doReq(http.MethodGet, "/api/v1/memory/namespaces/alice-priv", "", "bob@acme.test", true, "eng", "acme"); rec.Code != http.StatusNotFound {
		t.Fatalf("bob read private ns = %d, want 404 body=%s", rec.Code, rec.Body.String())
	}
	if rec := doReq(http.MethodPut, "/api/v1/memory/namespaces/alice-priv/entries/k1", `{"text":"hi"}`, "bob@acme.test", true, "eng", "acme"); rec.Code != http.StatusNotFound {
		t.Fatalf("bob write private ns = %d, want 404 body=%s", rec.Code, rec.Body.String())
	}
	if rec := doReq(http.MethodGet, "/api/v1/memory/namespaces/alice-priv", "", "alice@acme.test", true, "eng", "foreign-tenant"); rec.Code != http.StatusNotFound {
		t.Fatalf("foreign tenant private ns = %d, want 404 body=%s", rec.Code, rec.Body.String())
	}

	// Read-only grant allows read (200) but denies write with 403 Forbidden.
	roNS := `{"id":"shared-ro","visibility":"shared","grants":[{"subject_kind":"group","subject":"eng","verbs":["read"]}]}`
	if rec := doReq(http.MethodPost, "/api/v1/memory/namespaces", roNS, "alice@acme.test", true, "eng", "acme"); rec.Code != http.StatusCreated {
		t.Fatalf("create shared-ro = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doReq(http.MethodGet, "/api/v1/memory/namespaces/shared-ro", "", "bob@acme.test", true, "eng", "acme"); rec.Code != http.StatusOK {
		t.Fatalf("bob read shared-ro = %d, want 200 body=%s", rec.Code, rec.Body.String())
	}
	if rec := doReq(http.MethodPut, "/api/v1/memory/namespaces/shared-ro/entries/k0", `{"text":"denied"}`, "bob@acme.test", true, "eng", "acme"); rec.Code != http.StatusForbidden {
		t.Fatalf("bob write shared-ro = %d, want 403 body=%s", rec.Code, rec.Body.String())
	}

	// 2. Reject invalid verb with 400 INVALID_REQUEST (sharing.ErrInvalid), then create group-shared namespace and verify GroupsKnown=false fails closed.
	badVerbNS := `{"id":"bad-verb","visibility":"shared","grants":[{"subject_kind":"group","subject":"eng","verbs":["write"]}]}`
	if rec := doReq(http.MethodPost, "/api/v1/memory/namespaces", badVerbNS, "alice@acme.test", true, "eng", "acme"); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid sharing verb = %d, want 400 body=%s", rec.Code, rec.Body.String())
	}
	sharedNS := `{"id":"shared-eng","visibility":"shared","grants":[{"subject_kind":"group","subject":"eng","verbs":["read","use"]}],"max_ttl_seconds":60}`
	if rec := doReq(http.MethodPost, "/api/v1/memory/namespaces", sharedNS, "alice@acme.test", true, "eng", "acme"); rec.Code != http.StatusCreated {
		t.Fatalf("create shared-eng = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doReq(http.MethodPut, "/api/v1/memory/namespaces/shared-eng/entries/k0", `{"text":"no"}`, "bob@acme.test", false, "eng", "acme", "X-Test-Unverified-Evidence", "true"); rec.Code != http.StatusNotFound {
		t.Fatalf("bob groupsKnown=false (unverified evidence) = %d, want 404 zero-oracle body=%s", rec.Code, rec.Body.String())
	}
	if rec := doReq(http.MethodPut, "/api/v1/memory/namespaces/shared-eng/entries/k0", `{"text":"no"}`, "bob@acme.test", false, "", "acme"); rec.Code != http.StatusNotFound {
		t.Fatalf("bob groupsKnown=false (no groups) = %d, want 404 zero-oracle body=%s", rec.Code, rec.Body.String())
	}
	if rec := doReq(http.MethodPut, "/api/v1/memory/namespaces/shared-eng/entries/k0", `{"text":"ok"}`, "bob@acme.test", true, "eng", "acme"); rec.Code != http.StatusOK {
		t.Fatalf("bob groupsKnown=true = %d body=%s", rec.Code, rec.Body.String())
	}

	// 3. DefaultMemPlexHook blocks AWS secrets and redacts email PII.
	if rec := doReq(http.MethodPut, "/api/v1/memory/namespaces/alice-priv/entries/secret", `{"text":"AKIAIOSFODNN7EXAMPLE"}`, "alice@acme.test", true, "eng", "acme"); rec.Code != http.StatusForbidden {
		t.Fatalf("secret hook = %d, want 403 body=%s", rec.Code, rec.Body.String())
	}
	piiRec := doReq(http.MethodPut, "/api/v1/memory/namespaces/alice-priv/entries/contact", `{"text":"ping alice@acme.test please"}`, "alice@acme.test", true, "eng", "acme")
	if piiRec.Code != http.StatusOK {
		t.Fatalf("PII redaction = %d body=%s", piiRec.Code, piiRec.Body.String())
	}
	var piiEntry memplex.Entry
	if err := json.Unmarshal(piiRec.Body.Bytes(), &piiEntry); err != nil {
		t.Fatalf("unmarshal PII entry: %v", err)
	}
	if piiEntry.Text != "ping [EMAIL] please" {
		t.Fatalf("PII redaction text = %q, want %q", piiEntry.Text, "ping [EMAIL] please")
	}

	// 4. Entry TTL > max_ttl_seconds rejected fail-closed; expired entries hidden after clock advances.
	if rec := doReq(http.MethodPut, "/api/v1/memory/namespaces/alice-priv/entries/too-long", `{"text":"hi","ttl_seconds":999}`, "alice@acme.test", true, "eng", "acme"); rec.Code != http.StatusBadRequest {
		t.Fatalf("ttl > max_ttl_seconds = %d, want 400 body=%s", rec.Code, rec.Body.String())
	}
	if rec := doReq(http.MethodPut, "/api/v1/memory/namespaces/alice-priv/entries/temp", `{"text":"ephemeral secret note","ttl_seconds":30}`, "alice@acme.test", true, "eng", "acme"); rec.Code != http.StatusOK {
		t.Fatalf("put short-lived entry = %d body=%s", rec.Code, rec.Body.String())
	}

	// 5. Capacity limits: max_entries=2 rejects 3rd distinct key; max_value_bytes=64 rejects oversized text.
	if rec := doReq(http.MethodPut, "/api/v1/memory/namespaces/alice-priv/entries/third", `{"text":"overflow"}`, "alice@acme.test", true, "eng", "acme"); rec.Code == http.StatusOK {
		t.Fatalf("expected 3rd key exceeding max_entries=2 to fail, got 200")
	}
	oversize := `{"text":"` + strings.Repeat("x", 80) + `"}`
	if rec := doReq(http.MethodPut, "/api/v1/memory/namespaces/alice-priv/entries/contact", oversize, "alice@acme.test", true, "eng", "acme"); rec.Code == http.StatusOK {
		t.Fatalf("expected oversize text (>64B) to fail, got 200")
	}

	// Advance clock past temp TTL=30s -> entry must vanish from get, list, and search!
	advance(45 * time.Second)
	if rec := doReq(http.MethodGet, "/api/v1/memory/namespaces/alice-priv/entries/temp", "", "alice@acme.test", true, "eng", "acme"); rec.Code != http.StatusNotFound {
		t.Fatalf("expired entry GET = %d, want 404 body=%s", rec.Code, rec.Body.String())
	}
	listRec := doReq(http.MethodGet, "/api/v1/memory/namespaces/alice-priv/entries", "", "alice@acme.test", true, "eng", "acme")
	if listRec.Code != http.StatusOK || strings.Contains(listRec.Body.String(), `"temp"`) {
		t.Fatalf("expired entry appeared in list: %s", listRec.Body.String())
	}
	searchRec := doReq(http.MethodPost, "/api/v1/memory/namespaces/alice-priv/search", `{"query":"ephemeral"}`, "alice@acme.test", true, "eng", "acme")
	if searchRec.Code != http.StatusOK || strings.Contains(searchRec.Body.String(), `"temp"`) {
		t.Fatalf("expired entry appeared in search: %s", searchRec.Body.String())
	}

	// 6. Unexposed namespace denied over /ap/local/mcp and /ap/local/memory/{ns}.
	mcpUnexposed := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"aiplex_memory__get","arguments":{"namespace":"alice-priv","key":"contact"}}}`
	if rec := doReq(http.MethodPost, "/ap/local/mcp", mcpUnexposed, "alice@acme.test", true, "eng", "acme"); rec.Code == http.StatusOK && !strings.Contains(rec.Body.String(), "not") && !strings.Contains(rec.Body.String(), "error") {
		t.Fatalf("expected unexposed namespace via AP MCP to fail, got %s", rec.Body.String())
	}

	// 7. Optimistic concurrency If-Match revision mismatch -> 409 Conflict.
	shareBadRev := `{"visibility":"tenant"}`
	if rec := doReq(http.MethodPut, "/api/v1/memory/namespaces/alice-priv/shares", shareBadRev, "alice@acme.test", true, "eng", "acme", "If-Match", `"99"`); rec.Code != http.StatusConflict {
		t.Fatalf("shares If-Match mismatch = %d, want 409 body=%s", rec.Code, rec.Body.String())
	}
	if rec := doReq(http.MethodPut, "/api/v1/memory/namespaces/alice-priv/entries/contact", `{"text":"update"}`, "alice@acme.test", true, "eng", "acme", "If-Match", `"99"`); rec.Code != http.StatusConflict {
		t.Fatalf("entry If-Match mismatch = %d, want 409 body=%s", rec.Code, rec.Body.String())
	}
}
