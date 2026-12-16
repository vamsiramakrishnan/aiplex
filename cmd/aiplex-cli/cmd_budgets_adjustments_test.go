package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
)

func TestBudgetsAdjustmentsListSetDeleteAndTopUp(t *testing.T) {
	adjID := budgets.AdjustmentResourceID(budgets.AdjustmentTargetBudget, "seat-default", "principal:alice")
	adjRec := `{"tenant_id":"t","kind":"budget-adjustment","id":"` + adjID + `","revision":2,"spec":{"id":"` + adjID + `","target_kind":"budget","target_id":"seat-default","scope_key":"principal:alice","entries":[{"id":"override","mode":"override_limit","unit":"cost","currency":"USD","amount":"150.00"}]}}`
	groupAdjID := budgets.AdjustmentResourceID(budgets.AdjustmentTargetOverrideGroup, "dev-pool", "principal:bob")
	groupAdjRec := `{"tenant_id":"t","kind":"budget-adjustment","id":"` + groupAdjID + `","revision":1,"spec":{"id":"` + groupAdjID + `","target_kind":"override_group","target_id":"dev-pool","scope_key":"principal:bob","entries":[{"id":"tu-1","mode":"top_up","unit":"cost","currency":"USD","amount":"25.00"}]}}`

	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/budgets/seat-default":                                                          `{"tenant_id":"t","kind":"budget","id":"seat-default","revision":1,"spec":{"id":"seat-default","limit":{"unit":"cost","currency":"USD","amount":"25.00"},"window":{"kind":"calendar","unit":"month","time_zone":"UTC"},"partition":"per_principal"}}`,
		"GET /api/v1/budgets/seat-default/adjustments":                                              "[" + adjRec + "]",
		"PUT /api/v1/budgets/seat-default/adjustments":                                              adjRec,
		"DELETE /api/v1/budgets/seat-default/adjustments/" + url.PathEscape(adjID):                  "204",
		"DELETE /api/v1/budgets/seat-default/adjustments/" + adjID:                                  "204",
		"POST /api/v1/budgets/seat-default/top-ups":                                                 adjRec,
		"GET /api/v1/budgets/override-groups/dev-pool/adjustments":                                  "[" + groupAdjRec + "]",
		"PUT /api/v1/budgets/override-groups/dev-pool/adjustments":                                  groupAdjRec,
		"POST /api/v1/budgets/override-groups/dev-pool/top-ups":                                     groupAdjRec,
		"DELETE /api/v1/budgets/override-groups/dev-pool/adjustments/" + url.PathEscape(groupAdjID): "204",
		"DELETE /api/v1/budgets/override-groups/dev-pool/adjustments/" + groupAdjID:                 "204",
	})

	// 1. list on budget ID with --scope-key query param.
	out, err := runSP(t, "", budgetsCmd(), "adjustments", "list", "seat-default", "--scope-key", "alice")
	if err != nil || !strings.Contains(out, adjID) || !strings.Contains(out, "principal:alice") {
		t.Fatalf("adjustments list failed: %v\n%s", err, out)
	}
	if last := calls[len(calls)-1]; last.method != "GET" || last.path != "/api/v1/budgets/seat-default/adjustments" || last.query != "scope_key=alice" {
		t.Fatalf("unexpected list call: %+v", last)
	}

	// 2. set inline with --override-limit (infers cost/USD from GetBudget & reads existing rev 2).
	calls = nil
	out, err = runSP(t, "", budgetsCmd(), "adjustments", "set", "seat-default", "--scope-key", "alice", "--override-limit", "150.00", "--reason", "tier bump")
	if err != nil || !strings.Contains(out, "Saved adjustment "+adjID+" (revision 2)") {
		t.Fatalf("adjustments set inline failed: %v\n%s", err, out)
	}
	var putCall spCall
	for _, c := range calls {
		if c.method == "PUT" {
			putCall = c
		}
	}
	if putCall.path != "/api/v1/budgets/seat-default/adjustments" || putCall.ifMatch != "2" {
		t.Fatalf("unexpected inline PUT call: %+v", putCall)
	}
	for _, want := range []string{`"mode":"override_limit"`, `"unit":"cost"`, `"currency":"USD"`, `"amount":"150.00"`, `"scope_key":"alice"`} {
		if !strings.Contains(putCall.body, want) {
			t.Errorf("PUT body missing %s: %s", want, putCall.body)
		}
	}

	// 3. set from YAML file on --override-group with pinned --expected-revision.
	yamlPath := filepath.Join(t.TempDir(), "adj.yaml")
	yamlContent := "scope_key: principal:bob\nentries:\n  - id: cap-bob\n    mode: override_limit\n    unit: cost\n    currency: USD\n    amount: \"80.00\"\n"
	if err := os.WriteFile(yamlPath, []byte(yamlContent), 0o600); err != nil {
		t.Fatal(err)
	}
	calls = nil
	out, err = runSP(t, "", budgetsCmd(), "adjustments", "set", "--override-group", "dev-pool", "-f", yamlPath, "--expected-revision", "3")
	if err != nil || !strings.Contains(out, "Saved adjustment "+groupAdjID) {
		t.Fatalf("adjustments set from file failed: %v\n%s", err, out)
	}
	if len(calls) != 1 || calls[0].method != "PUT" || calls[0].path != "/api/v1/budgets/override-groups/dev-pool/adjustments" || calls[0].ifMatch != "3" {
		t.Fatalf("unexpected group file PUT call: %+v", calls)
	}

	// 4. top-up on budget ID and override group.
	calls = nil
	out, err = runSP(t, "", budgetsCmd(), "top-up", "seat-default", "--scope-key", "alice", "--amount", "25.00", "--expires-in", "2h", "--reason", "oncall")
	if err != nil || !strings.Contains(out, "Granted top-up") {
		t.Fatalf("top-up failed: %v\n%s", err, out)
	}
	if len(calls) != 1 || calls[0].method != "POST" || calls[0].path != "/api/v1/budgets/seat-default/top-ups" {
		t.Fatalf("unexpected top-up call: %+v", calls)
	}
	var tuBody map[string]any
	if err := json.Unmarshal([]byte(calls[0].body), &tuBody); err != nil || tuBody["expires_in_seconds"] != float64(7200) || tuBody["amount"] != "25.00" {
		t.Fatalf("unexpected top-up payload: %s err=%v", calls[0].body, err)
	}

	calls = nil
	out, err = runSP(t, "", budgetsCmd(), "top-up", "--override-group", "dev-pool", "--scope-key", "principal:bob", "--amount", "10.00", "--expires-at", "2027-01-01T00:00:00Z")
	if err != nil || !strings.Contains(out, "Granted top-up") {
		t.Fatalf("override group top-up failed: %v\n%s", err, out)
	}
	if len(calls) != 1 || calls[0].method != "POST" || calls[0].path != "/api/v1/budgets/override-groups/dev-pool/top-ups" {
		t.Fatalf("unexpected group top-up call: %+v", calls)
	}

	// Rejects missing/conflicting expiry on top-up.
	if _, err = runSP(t, "", budgetsCmd(), "top-up", "seat-default", "--scope-key", "alice", "--amount", "10"); err == nil {
		t.Fatal("expected error when expiry missing")
	}
	if _, err = runSP(t, "", budgetsCmd(), "top-up", "seat-default", "--scope-key", "alice", "--amount", "10", "--expires-in", "1h", "--expires-at", "2027-01-01T00:00:00Z"); err == nil {
		t.Fatal("expected error when both expiries supplied")
	}

	// 5. delete requires confirmation without --yes, then deletes with If-Match.
	calls = nil
	if _, err = runSP(t, "", budgetsCmd(), "adjustments", "delete", "seat-default", "--scope-key", "alice"); err == nil {
		t.Fatal("delete without --yes ran")
	}
	for _, c := range calls {
		if c.method == "DELETE" {
			t.Fatalf("delete sent without confirmation: %+v", c)
		}
	}

	calls = nil
	out, err = runSP(t, "", budgetsCmd(), "adjustments", "delete", "seat-default", "--scope-key", "alice", "--yes")
	if err != nil || !strings.Contains(out, "Deleted adjustment "+adjID) {
		t.Fatalf("delete failed: %v\n%s", err, out)
	}
	lastDel := calls[len(calls)-1]
	if lastDel.method != "DELETE" || lastDel.ifMatch != "2" {
		t.Fatalf("unexpected delete call: %+v", lastDel)
	}

	// 6. delete on override group using --adj-id.
	calls = nil
	out, err = runSP(t, "", budgetsCmd(), "adjustments", "delete", "--override-group", "dev-pool", "--adj-id", groupAdjID, "--yes")
	if err != nil || !strings.Contains(out, "Deleted adjustment "+groupAdjID) {
		t.Fatalf("group delete failed: %v\n%s", err, out)
	}
	if last := calls[len(calls)-1]; last.method != "DELETE" || last.ifMatch != "1" {
		t.Fatalf("unexpected group delete call: %+v", last)
	}
}

func TestInlineOverridePreservesGrantsAndOtherSelectors(t *testing.T) {
	id := budgets.AdjustmentResourceID(budgets.AdjustmentTargetBudget, "class", "principal:alice")
	adjustment := `{"id":"` + id + `","kind":"budget-adjustment","revision":7,"spec":{"id":"` + id + `","target_kind":"budget","target_id":"class","scope_key":"principal:alice","principal_id":"alice","entries":[
		{"id":"portal-42","mode":"top_up","unit":"cost","currency":"USD","amount":"6.00","expires_at":"2099-01-01T00:00:00Z","granted_by":"portal"},
		{"id":"base","mode":"override_limit","unit":"cost","currency":"USD","amount":"10.00"},
		{"id":"special","mode":"override_limit","unit":"cost","currency":"USD","amount":"3.00","model":"special"}
	]}}`
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/budgets/class/adjustments": "[" + adjustment + "]",
		"PUT /api/v1/budgets/class/adjustments": adjustment,
	})
	set := func(args ...string) error {
		calls = nil
		base := []string{"adjustments", "set", "class", "--scope-key", "alice", "--unit", "cost", "--currency", "USD", "--override-limit"}
		_, err := runSP(t, "", budgetsCmd(), append(base, args...)...)
		return err
	}
	for _, flags := range [][]string{{"12.00"}, {"12.00", "--expected-revision", "7", "--entry-id", "base"}} {
		if err := set(flags...); err != nil {
			t.Fatal(err)
		}
		if len(calls) != 2 || calls[0].query != "scope_key=alice" || calls[1].method != "PUT" || calls[1].ifMatch != "7" {
			t.Fatalf("unsafe write: %+v", calls)
		}
		var adj budgets.Adjustment
		if err := json.Unmarshal([]byte(calls[1].body), &adj); err != nil || adj.ID != id || len(adj.Entries) != 3 || adj.PrincipalID != "alice" ||
			adj.Entries[0].ID != "portal-42" || adj.Entries[0].GrantedBy != "portal" || adj.Entries[0].ExpiresAt == nil ||
			adj.Entries[1].ID != "base" || adj.Entries[1].Amount != "12.00" ||
			adj.Entries[2].Model != "special" || adj.Entries[2].Amount != "3.00" {
			t.Fatalf("incorrect merged record: %s err=%v", calls[1].body, err)
		}
	}
	if err := set("9.00", "--entry-id", "model-b", "--model", "model-b"); err != nil || len(calls) != 2 ||
		!strings.Contains(calls[1].body, "portal-42") || !strings.Contains(calls[1].body, "model-b") {
		t.Fatalf("inserting a selector: %v %+v", err, calls)
	}
	for _, flags := range [][]string{
		{"0.00"},
		{"12", "--expected-revision", "6"},
		{"12", "--expected-revision", "0"},
		{"12", "--entry-id", "portal-42", "--model", "model-b"},
		{"12", "--entry-id", "special"},
	} {
		if err := set(flags...); err == nil || exitCodeOf(err) != exitConflict || len(calls) != 1 || calls[0].method != "GET" {
			t.Fatalf("unsafe %v: err=%v calls=%+v", flags, err, calls)
		}
	}
}

func TestInlineAdjustmentDoesNotRetryWithANewerRevision(t *testing.T) {
	var methods []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method+" "+r.Header.Get("If-Match"))
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte("[]"))
			return
		}
		// A portal grant committed between the read and create.
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"code":"REVISION_CONFLICT","message":"resource revision changed"}`))
	}))
	defer srv.Close()
	oldURL := apiURL
	apiURL = srv.URL
	defer func() { apiURL = oldURL }()
	_, err := runSP(t, "", budgetsCmd(), "adjustments", "set", "switch", "--scope-key", "alice", "--unit", "requests", "--override-limit", "0")
	if err == nil || explain(nil, nil, err).code != exitConflict || strings.Join(methods, ",") != "GET ,PUT 0" {
		t.Fatalf("concurrent create was not protected: %v calls=%v", err, methods)
	}
}
