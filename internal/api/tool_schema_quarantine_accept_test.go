package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
)

// admin calls a quarantine handler as a verified caller holding role.
func (f *quarantineFixture) admin(handler http.HandlerFunc, body, actor string, role models.IAMRole) *httptest.ResponseRecorder {
	ident := apUser("alice", "devs")
	ident.ActorID = actor
	ctx := context.WithValue(context.Background(), keyWIFIdentity, ident)
	ctx = context.WithValue(ctx, keyWIFAccess, &models.ResolvedAccess{Identity: *ident, Roles: []models.IAMRole{role}})
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)).WithContext(ctx)
	req.SetPathValue("id", "gh")
	w := httptest.NewRecorder()
	handler(w, req)
	return w
}

func (f *quarantineFixture) accept(body string) *httptest.ResponseRecorder {
	return f.admin(f.h.AcceptSchemaDigest, body, "", models.RoleAdmin)
}

func (f *quarantineFixture) spec() map[string]any {
	f.t.Helper()
	record, err := f.store.Get(context.Background(), "tenant", "tool-connection", "gh")
	if err != nil {
		f.t.Fatal(err)
	}
	var spec map[string]any
	if err := json.Unmarshal(record.Spec, &spec); err != nil {
		f.t.Fatal(err)
	}
	return spec
}

func (f *quarantineFixture) quarantine() string {
	f.t.Helper()
	w := f.admin(f.h.GetSchemaQuarantine, "", "", models.RoleViewer)
	if w.Code != http.StatusOK {
		f.t.Fatalf("get = %d %s", w.Code, w.Body.String())
	}
	return w.Body.String()
}

func acceptBody(tool, digest string) string {
	return `{"tool":"` + tool + `","digest":"` + digest + `"}`
}

func pinOf(spec map[string]any) any {
	return spec["schema_pin"].(map[string]any)["pins"].(map[string]any)["search"]
}

func TestAcceptSchemaDigestLiftsQuarantine(t *testing.T) {
	f := newQuarantineFixture(t)
	if got := f.quarantine(); !strings.Contains(got, `"tools":{}`) {
		t.Fatalf("empty quarantine = %s", got)
	}
	f.driftedList()
	digest := computeTestToolPins(t, quarantineDriftedTool)["search"]
	if got := f.quarantine(); !strings.Contains(got, digest) {
		t.Fatalf("quarantine = %s", got)
	}
	before := f.spec()
	w := f.accept(acceptBody("search", digest))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"tools":{}`) {
		t.Fatalf("accept = %d %s", w.Code, w.Body.String())
	}
	after := f.spec()
	if pinOf(after) != digest {
		t.Fatalf("pin = %v, want %s", pinOf(after), digest)
	}
	delete(before, "schema_pin")
	delete(after, "schema_pin")
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("other fields changed: %v != %v", after, before)
	}
	if _, err := f.store.Get(context.Background(), "tenant", toolSchemaQuarantineKind, "gh"); err == nil {
		t.Fatal("empty quarantine record was kept")
	}
	if w := f.post("/ap/ide/mcp/gh", `{"jsonrpc":"2.0","id":3,"method":"tools/list"}`); w.Code != http.StatusOK {
		t.Fatalf("list = %d %s", w.Code, w.Body.String())
	}
	f.wantCalled("after accept")
}

func TestAcceptCurrentPinAfterRevert(t *testing.T) {
	f := newQuarantineFixture(t)
	f.driftedList()
	f.drifted.Store(false)
	before := f.spec()
	pin := computeTestToolPins(t, quarantinePinnedTool)["search"]
	if w := f.accept(acceptBody("search", pin)); w.Code != http.StatusOK {
		t.Fatalf("accept = %d %s", w.Code, w.Body.String())
	}
	if after := f.spec(); !reflect.DeepEqual(before, after) {
		t.Fatalf("connection changed: %v != %v", after, before)
	}
	f.wantCalled("after accepting the pin")
}

func TestAcceptSchemaDigestRefusals(t *testing.T) {
	f := newQuarantineFixture(t)
	f.driftedList()
	digest := computeTestToolPins(t, quarantineDriftedTool)["search"]
	good := acceptBody("search", digest)
	spec, quarantine := f.spec(), f.quarantine()
	for _, tc := range []struct {
		name, body, actor string
		role              models.IAMRole
		status            int
		code              string
	}{
		{"wrong digest", acceptBody("search", "sha256:"+strings.Repeat("0", 64)), "", models.RoleAdmin, 409, "SCHEMA_DIGEST_CHANGED"},
		{"operator", good, "", models.RoleViewer, 403, "FORBIDDEN"},
		{"delegated actor", good, "principal-agent", models.RoleAdmin, 403, "FORBIDDEN"},
		{"unknown tool", acceptBody("other", digest), "", models.RoleAdmin, 404, "NOT_FOUND"},
		{"unknown field", `{"tool":"search","digest":"` + digest + `","tenant":"globex"}`, "", models.RoleAdmin, 400, "INVALID_REQUEST"},
		{"both forms", `{"tool":"search","digest":"` + digest + `","all":true}`, "", models.RoleAdmin, 400, "INVALID_REQUEST"},
		{"no digest", `{"tool":"search"}`, "", models.RoleAdmin, 400, "INVALID_REQUEST"},
		{"too large", acceptBody(strings.Repeat("a", maxAcceptBodyBytes), digest), "", models.RoleAdmin, 400, "INVALID_REQUEST"},
	} {
		w := f.admin(f.h.AcceptSchemaDigest, tc.body, tc.actor, tc.role)
		if w.Code != tc.status || !strings.Contains(w.Body.String(), `"`+tc.code+`"`) {
			t.Errorf("%s: %d %s", tc.name, w.Code, w.Body.String())
		}
		if !reflect.DeepEqual(spec, f.spec()) || f.quarantine() != quarantine {
			t.Errorf("%s: state changed", tc.name)
		}
		f.wantRefused(tc.name, 0, "TOOL_SCHEMA_QUARANTINED")
	}
	f.store.failGet.Store(true)
	if w := f.accept(good); w.Code != http.StatusServiceUnavailable {
		t.Errorf("unreadable quarantine: %d %s", w.Code, w.Body.String())
	}
}

func TestAcceptSchemaDigestKeepsToolWhenRemovalFails(t *testing.T) {
	f := newQuarantineFixture(t)
	f.driftedList()
	digest := computeTestToolPins(t, quarantineDriftedTool)["search"]
	// A second entry makes the removal a write rather than a delete.
	if err := f.h.recordSchemaDrift(context.Background(), "tenant", "gh", []toolexec.SchemaDrift{quarantineDrift("other", "sha256:a")}); err != nil {
		t.Fatal(err)
	}
	f.store.failPut.Store(true)
	w := f.accept(acceptBody("search", digest))
	if w.Code != http.StatusServiceUnavailable || pinOf(f.spec()) != digest {
		t.Fatalf("accept = %d %s", w.Code, w.Body.String())
	}
	f.wantRefused("removal failed", 0, "TOOL_SCHEMA_QUARANTINED")
	f.store.failPut.Store(false)
	if w := f.accept(acceptBody("search", digest)); w.Code != http.StatusOK {
		t.Fatalf("repeated accept = %d %s", w.Code, w.Body.String())
	}
	f.wantCalled("after the repeated accept")
}

// afterConnectionPutStore runs a hook once a tool connection has been written.
type afterConnectionPutStore struct {
	resources.Store
	after func()
}

func (s afterConnectionPutStore) Put(ctx context.Context, record resources.Record, revision uint64) (resources.Record, error) {
	saved, err := s.Store.Put(ctx, record, revision)
	if err == nil && record.Kind == "tool-connection" {
		s.after()
	}
	return saved, err
}

func TestAcceptSchemaDigestKeepsNewerDrift(t *testing.T) {
	f := newQuarantineFixture(t)
	f.driftedList()
	digest := computeTestToolPins(t, quarantineDriftedTool)["search"]
	newer := "sha256:" + strings.Repeat("1", 64)
	f.h.Store = afterConnectionPutStore{Store: f.store, after: func() {
		if err := f.h.recordSchemaDrift(context.Background(), "tenant", "gh", []toolexec.SchemaDrift{quarantineDrift("search", newer)}); err != nil {
			t.Error(err)
		}
	}}
	w := f.accept(acceptBody("search", digest))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"SCHEMA_DIGEST_CHANGED"`) {
		t.Fatalf("accept = %d %s", w.Code, w.Body.String())
	}
	if got := f.quarantine(); !strings.Contains(got, newer) {
		t.Fatalf("quarantine = %s", got)
	}
	if pinOf(f.spec()) != digest {
		t.Fatalf("pin = %v, want %s", pinOf(f.spec()), digest)
	}
	f.wantRefused("newer drift", 0, "TOOL_SCHEMA_QUARANTINED")
}

func TestAcceptAllClearsOnlyTheFlag(t *testing.T) {
	f := newQuarantineFixture(t)
	record := resources.Record{TenantID: "tenant", Kind: toolSchemaQuarantineKind, ID: "gh", Spec: json.RawMessage(`{"tools":{"other":{"actual_digest":"sha256:a"}},"all":true}`)}
	if _, err := f.store.Put(context.Background(), record, 0); err != nil {
		t.Fatal(err)
	}
	f.wantRefused("all set", 0, "TOOL_SCHEMA_QUARANTINED")
	w := f.accept(`{"all":true}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"all":false`) || !strings.Contains(w.Body.String(), `"other"`) {
		t.Fatalf("accept all = %d %s", w.Code, w.Body.String())
	}
	f.wantCalled("flag cleared")
}
