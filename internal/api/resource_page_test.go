package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/pagination"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func TestResourceListPageKeepsLegacyResponseAndTenantScope(t *testing.T) {
	s := resources.NewMemoryStore()
	for _, tenant := range []string{"trusted", "other"} {
		for _, id := range []string{"a", "b", "c"} {
			_, err := s.Put(context.Background(), resources.Record{TenantID: tenant, Kind: "test", ID: id, Spec: json.RawMessage(`{}`)}, 0)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	h := NewConnectedHandler(s, nil, func(*http.Request) (string, error) { return "trusted", nil }, nil, true)
	call := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.Resources("test")(w, httptest.NewRequest("GET", path, nil))
		return w
	}
	w := call("/resources?tenant_id=other")
	var legacy []resources.Record
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &legacy) != nil || len(legacy) != 3 {
		t.Fatalf("legacy: %d %s", w.Code, w.Body.String())
	}
	w = call("/resources?limit=2&tenant_id=other")
	var page resources.Page
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Records) != 2 || page.NextCursor == "" {
		t.Fatalf("page: %d %s", w.Code, w.Body.String())
	}
	for _, record := range page.Records {
		if record.TenantID != "trusted" {
			t.Fatal("query changed tenant", record)
		}
	}
	w = call("/resources?limit=2&cursor=" + url.QueryEscape(page.NextCursor))
	page = resources.Page{}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Records) != 1 || page.Records[0].ID != "c" || page.NextCursor != "" {
		t.Fatalf("last: %d %s", w.Code, w.Body.String())
	}
	for _, query := range []string{"limit=0", "limit=1001", "limit=1&limit=2", "limit=%zz", "limit=1&cursor=%zz", "cursor=broken", "cursor=" + resources.EncodeCursor("other", "test", "a")} {
		if w := call("/resources?" + query); w.Code != 400 {
			t.Fatalf("bad query %s: %d", query, w.Code)
		}
	}
}

func TestBudgetListPagePreservesOperatorGuard(t *testing.T) {
	h := NewConnectedHandler(resources.NewMemoryStore(), nil, func(*http.Request) (string, error) { return "trusted", nil }, nil, false)
	w := httptest.NewRecorder()
	h.budgetList(w, httptest.NewRequest("GET", "/budgets?limit=1", nil))
	if w.Code != 403 {
		t.Fatalf("paged budget bypassed operator guard: %d", w.Code)
	}
	h.Development = true
	w = httptest.NewRecorder()
	h.budgetList(w, httptest.NewRequest("GET", "/budgets?limit=1", nil))
	var page resources.Page
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || page.Records == nil {
		t.Fatalf("budget page: %d %s", w.Code, w.Body.String())
	}
}

func TestVisibleAccessPointPagesDoNotExposeDeniedIDs(t *testing.T) {
	f := newAPFixture(t)
	user := apUser("visible")
	f.as(user)
	f.access.Roles = nil
	f.h.Development = false
	if err := f.store.Delete(context.Background(), "tenant", AccessPointKind, "ide", 1); err != nil {
		t.Fatal(err)
	}
	// Fixture entries do not admit this identity. Add two visible entries with
	// a denied entry sorted between them to exercise cursor confidentiality.
	for i, id := range []string{"visible-a", "visible-c"} {
		f.put(AccessPointKind, id, AccessPoint{ID: id, DisplayName: fmt.Sprint(i), CallerKinds: []string{CallerUser}, Subjects: AccessPointSubjects{Principals: []string{user.PrincipalID}}})
	}
	f.put(AccessPointKind, "visible-b-secret", AccessPoint{ID: "visible-b-secret", CallerKinds: []string{CallerUser}, Subjects: AccessPointSubjects{Principals: []string{"someone-else"}}})
	w := f.do("GET", "/api/v1/access-points?limit=1", "")
	var page pagination.Page[AccessPointCallerView]
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Records) != 1 || page.Records[0].ID != "visible-a" || page.NextCursor == "" {
		t.Fatalf("visible page: %d %s", w.Code, w.Body.String())
	}
	decoded, _ := base64.RawURLEncoding.DecodeString(page.NextCursor)
	if strings.Contains(string(decoded), "secret") || page.Scanned != 0 {
		t.Fatalf("denied resource metadata exposed: %s %+v", decoded, page)
	}
	w = f.do("GET", "/api/v1/access-points?limit=1&cursor="+url.QueryEscape(page.NextCursor), "")
	page = pagination.Page[AccessPointCallerView]{}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Records) != 1 || page.Records[0].ID != "visible-c" || page.NextCursor != "" {
		t.Fatalf("visible last page: %d %s", w.Code, w.Body.String())
	}
}
