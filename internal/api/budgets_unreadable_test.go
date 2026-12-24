package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

const seatBudget = `"limit":{"unit":"cost","currency":"USD","amount":"25.00"},"window":{"kind":"calendar","unit":"month","time_zone":"UTC"}`

func putBudgetAt(t *testing.T, b *budgetAPIFixture, id, body, revision string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/api/v1/budgets/"+id, strings.NewReader(body))
	r.Header.Set("If-Match", revision)
	w := httptest.NewRecorder()
	b.api.ServeHTTP(w, r)
	return w
}

// A release that does not know a field refuses every call of the tenant, so a
// field at its default must leave the record.
func TestBudgetFieldsAtTheirDefaultAreNotStored(t *testing.T) {
	b := budgetAPINew(t, true)
	b.role(models.RoleAdmin)
	stored := func() map[string]json.RawMessage {
		t.Helper()
		rec, err := b.h.Store.Get(t.Context(), "tenant", budgets.Kind, "seat")
		if err != nil {
			t.Fatal(err)
		}
		var spec map[string]json.RawMessage
		if err := json.Unmarshal(rec.Spec, &spec); err != nil {
			t.Fatal(err)
		}
		return spec
	}
	for i, step := range []struct{ fields, topUp, message string }{
		{`"self_service_topup":false,"refusal_message":"Ask the platform team"`, "false", `"Ask the platform team"`},
		{`"self_service_topup":true,"refusal_message":"","include_skill_calls":false,"precedence":0`, "", ""},
	} {
		if w := putBudgetAt(t, b, "seat", `{"id":"seat",`+seatBudget+`,`+step.fields+`}`, string(rune('0'+i))); w.Code != http.StatusOK {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		spec := stored()
		if string(spec["self_service_topup"]) != step.topUp || string(spec["refusal_message"]) != step.message {
			t.Fatalf("stored %s", spec)
		}
	}
	for _, field := range []string{"self_service_topup", "refusal_message", "include_skill_calls", "precedence"} {
		if raw, ok := stored()[field]; ok {
			t.Errorf("%s is stored as %s", field, raw)
		}
	}
	// limit and window are absent, not empty, when a budget has several windows.
	if w := putBudgetAt(t, b, "seat", `{"id":"seat","windows":[{"id":"month",`+seatBudget+`}]}`, "2"); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if spec := stored(); len(spec) != 2 || spec["id"] == nil || spec["windows"] == nil {
		t.Fatalf("stored %s", spec)
	}
}

// Budgets saved by a newer release stop all calls. They have to be repairable
// with this one.
func TestUnreadableBudgetsCanBeRepaired(t *testing.T) {
	b := budgetAPINew(t, true)
	b.role(models.RoleAdmin)
	save := func(id, extra string) {
		t.Helper()
		if _, err := b.h.Store.Put(t.Context(), resources.Record{TenantID: "tenant", Kind: budgets.Kind, ID: id, Spec: []byte(`{"id":"` + id + `",` + seatBudget + extra + `}`)}, 0); err != nil {
			t.Fatal(err)
		}
	}
	save("team", `,"from_a_newer_release":1`)
	save("child", `,"parent":"team","from_a_newer_release":1`)
	save("other", "")

	readable := func() bool {
		b.h.budgetCache().Invalidate("tenant")
		_, err := b.h.budgetCache().Tree(t.Context(), "tenant")
		return err == nil
	}
	if readable() {
		t.Fatal("budgets with unknown fields were used")
	}
	refused := func(w *httptest.ResponseRecorder, code int, want string) {
		t.Helper()
		if w.Code != code || !strings.Contains(w.Body.String(), want) {
			t.Fatalf("%d %s, want %d with %q", w.Code, w.Body, code, want)
		}
	}
	refused(putBudgetAt(t, b, "other", `{"id":"other",`+seatBudget+`}`, "1"), http.StatusBadRequest, `another saved budget is invalid`)
	refused(putBudgetAt(t, b, "child", `{"id":"child","parent":"team",`+seatBudget+`}`, "1"), http.StatusBadRequest, `Repair another budget first: saved budget \"team\"`)

	r := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/api/v1/budgets/team", nil)
	r.Header.Set("If-Match", "1")
	w := httptest.NewRecorder()
	b.api.ServeHTTP(w, r)
	refused(w, http.StatusConflict, "BUDGET_HAS_CHILDREN")

	if w := putBudgetAt(t, b, "team", `{"id":"team",`+seatBudget+`}`, "1"); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if readable() {
		t.Fatal("one unreadable budget is left")
	}
	if w := putBudgetAt(t, b, "child", `{"id":"child","parent":"team",`+seatBudget+`}`, "1"); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if !readable() {
		t.Fatal("all budgets are repaired and still refused")
	}
}

func TestDiagnosticsNameUnreadableBudgets(t *testing.T) {
	f := newOverviewFixture(t)
	f.roles = []models.IAMRole{models.RoleAdmin}
	warnings := func() []OperatorWarning {
		t.Helper()
		w := f.get("/api/v1/overview/diagnostics")
		var diag OverviewDiagnostics
		if err := json.Unmarshal(w.Body.Bytes(), &diag); err != nil || w.Code != http.StatusOK {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		return diag.Warnings
	}
	put := func(id, extra string) {
		t.Helper()
		if _, err := f.h.Store.Put(t.Context(), resources.Record{TenantID: "tenant", Kind: budgets.Kind, ID: id, Spec: []byte(`{"id":"` + id + `",` + seatBudget + extra + `}`)}, 0); err != nil {
			t.Fatal(err)
		}
	}
	put("orphan", `,"parent":"gone"`)
	if got := warnings(); len(got) != 1 || got[0].Code != WarningCodeBudgetsUnreadable || !strings.Contains(got[0].Message, `parent "gone" does not exist`) {
		t.Fatalf("%+v", got)
	}
	put("seat", `,"from_a_newer_release":1`)
	got := warnings()
	if len(got) != 1 || got[0].BudgetID != "seat" || !strings.Contains(got[0].Message, `unknown field "from_a_newer_release"`) {
		t.Fatalf("%+v", got)
	}
	// Who replaces a budget has to see its limit and members first.
	if _, rest, found := strings.Cut(got[0].Remediation, "aiplex budgets get seat -o yaml"); !found || !strings.Contains(rest, "aiplex budgets update seat -f") {
		t.Errorf("the advice is %q", got[0].Remediation)
	}
}
