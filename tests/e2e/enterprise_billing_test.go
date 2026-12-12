//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/devstack"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// Match a provider's synthetic input marker to the client request, server
// request, and settled attempt. The mock statement uses the provider fixture's
// token counts and test tariff, independently of the gateway's calculation.
// The included pool's internal test tariff is not a real provider charge.
func checkEnterpriseStatement(t *testing.T, e *env, pid string, requests map[string]string, captures []baicVertexCapture) {
	t.Helper()
	records := waitRecords(t, e, "ap-enterprise", 4)
	if len(records) != 4 || len(captures) != 3 {
		t.Fatalf("want four exchanges and three provider calls, got %d and %d", len(records), len(captures))
	}
	group := sharing.QualifyGroup(auth.MembershipSource(e.stack.IssuerURL, devstack.DevPoolID), "eng")
	byMarker := map[string]usageledger.Record{}
	for _, rec := range records {
		marker := requests[rec.RequestID]
		if marker == "" || rec.ClientRequestID != marker || byMarker[marker].ID != "" || rec.ID == "" ||
			rec.PrincipalID != pid || rec.TenantID != devstack.DevTenant || rec.CallerKind != "user" ||
			rec.Source != usageledger.SourceManaged || !slices.Equal(rec.CallerGroups, []string{group}) {
			t.Fatalf("missing, duplicate or misattributed record for %q", marker)
		}
		byMarker[marker] = rec
	}
	denied := byMarker["exhausted"]
	if denied.Status != usageledger.StatusDenied || denied.HTTPStatus != 429 || denied.Usage != nil ||
		denied.Cost.Basis != usageledger.BasisUnknown || len(denied.BudgetIDs) != 0 ||
		attemptOutcomes(denied) != "baic-primary:quota_denied,vertex-payg:quota_denied" {
		t.Fatalf("unexpected exhaustion record: %s", mustMarshalJSONString(t, denied))
	}

	seen := make(map[string]bool)
	var quota bytes.Buffer
	expected := []struct {
		marker, backend, route, tier, budget, net string
		micros                                    int64
	}{
		{"pool", "baic-primary", "baic-primary:ok", usageledger.BillingTierIncludedPool, "pool-1p", "0.001000", 1000},
		{"spillover", "vertex-payg", "baic-primary:quota_denied,vertex-payg:ok", usageledger.BillingTier1PPAYG, "payg-1p", "0.000800", 800},
		{"topup", "vertex-payg", "baic-primary:quota_denied,vertex-payg:ok", usageledger.BillingTier1PPAYG, "payg-1p", "0.000800", 800},
	}
	for i, want := range expected {
		call := captures[i]
		rec := byMarker[call.marker]
		if call.marker != want.marker || call.backend != want.backend || rec.Status != usageledger.StatusOK ||
			rec.Backend == nil || rec.Backend.SurfaceRef != call.backend || attemptOutcomes(rec) != want.route ||
			rec.EffectiveBillingTier() != want.tier || !slices.Equal(rec.BudgetIDs, []string{want.budget}) ||
			rec.Cost.Basis != usageledger.BasisSettled || rec.Cost.Currency != "USD" || rec.QuotaAttemptID == "" ||
			rec.GrossCostUSD != "0.001000" || rec.NetCostUSD != want.net || rec.Usage == nil || rec.UsageBound != "" {
			t.Fatalf("%s: provider %v and settlement disagree: %s", want.marker, call, mustMarshalJSONString(t, rec))
		}
		amount, err := strconv.ParseInt(rec.Cost.Amount, 10, 64)
		if err != nil || amount != want.micros || rec.Cost.Scale != 6 || seen[rec.QuotaAttemptID] ||
			rec.ModelVersion != "gemini-2.5-pro-001" || rec.Usage.InputTokens == nil || *rec.Usage.InputTokens != 10 ||
			rec.Usage.OutputTokens == nil || *rec.Usage.OutputTokens != 4 || rec.Usage.TotalTokens == nil || *rec.Usage.TotalTokens != 14 {
			t.Fatalf("%s: duplicate settlement or mismatch with provider statement", call.marker)
		}
		seen[rec.QuotaAttemptID] = true
		if err := json.NewEncoder(&quota).Encode(map[string]any{
			"tenant_id": rec.TenantID, "attempt_id": rec.QuotaAttemptID, "model_version": rec.ModelVersion,
			"counters": map[string]*int64{"input_tokens": rec.Usage.InputTokens, "output_tokens": rec.Usage.OutputTokens, "total_tokens": rec.Usage.TotalTokens},
			"money":    map[string]any{rec.Cost.Currency: map[string]any{"scale": rec.Cost.Scale, "amount": amount}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	t.Log("Three settled attempts matched the synthetic statement.")
	// The general binary E2E suite needs only Go. Enterprise qualification
	// additionally exercises the operator's offline comparison command.
	if os.Getenv("AIPLEX_REQUIRE_BILLING_COMPARE") != "1" {
		return
	}
	quotaFile := writeFile(t, "quota.jsonl", quota.Bytes())
	compare := func(extraMicros int64, wantCode int) {
		t.Helper()
		var statement bytes.Buffer
		for _, line := range expected {
			charge := line.micros
			if line.marker == "spillover" {
				charge += extraMicros
			}
			if err := json.NewEncoder(&statement).Encode(map[string]any{
				"tenant_id": devstack.DevTenant, "attempt_id": byMarker[line.marker].QuotaAttemptID,
				"evidence_ref": "mock/" + line.marker, "model_version": "gemini-2.5-pro-001",
				"counters": map[string]int{"input_tokens": 10, "output_tokens": 4, "total_tokens": 14},
				"money":    map[string]any{"USD": map[string]any{"scale": 6, "amount": charge}},
			}); err != nil {
				t.Fatal(err)
			}
		}
		providerFile := writeFile(t, "provider.jsonl", statement.Bytes())
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "python3", "-I", "-B", filepath.Join(repoDir, "tools/qualification/compare_billing.py"),
			"--quota", quotaFile, "--provider", providerFile)
		out, err := cmd.CombinedOutput()
		var report struct {
			Matched     bool `json:"matched"`
			Quota       int  `json:"quota_attempts"`
			Provider    int  `json:"provider_attempts"`
			Differences []struct {
				Attempt string `json:"attempt_id"`
				Reason  string `json:"reason"`
			} `json:"differences"`
		}
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != wantCode || json.Unmarshal(out, &report) != nil ||
			report.Quota != 3 || report.Provider != 3 || report.Matched != (wantCode == 0) ||
			len(report.Differences) != wantCode || wantCode == 1 && (report.Differences[0].Reason != "amount_mismatch" ||
			report.Differences[0].Attempt != byMarker["spillover"].QuotaAttemptID) {
			t.Fatalf("synthetic billing comparison delta=%d: %v %s", extraMicros, err, out)
		}
	}
	compare(0, 0)
	compare(1, 1)
	t.Log("The billing comparator accepted the matching statement and rejected a $0.000001 spillover discrepancy.")
}

func checkEnterpriseExport(t *testing.T, r httpResp) {
	t.Helper()
	rows, err := csv.NewReader(strings.NewReader(r.Body)).ReadAll()
	if err != nil || len(rows) != 3 || r.Header.Get("X-Aiplex-Export-Status") != "complete" {
		t.Fatalf("want complete two-seat CSV: %v, %d rows", err, len(rows))
	}
	seen := make(map[string]bool)
	unused := 0
	for _, row := range rows[1:] {
		cell := func(name string) string {
			i := slices.Index(rows[0], name)
			if i < 0 {
				t.Fatalf("missing export column %q", name)
			}
			return row[i]
		}
		id := cell("principal_id")
		if !strings.HasPrefix(id, "finops_") || seen[id] {
			t.Fatal("expected distinct masked seat identifiers")
		}
		seen[id] = true
		if cell("zero_usage_seat") == "true" {
			unused++
			if cell("records") != "0" || cell("requests") != "0" {
				t.Fatal("unused seat was charged")
			}
			continue
		}
		for name, want := range map[string]string{
			"records": "4", "denied": "1", "input_tokens": "30", "output_tokens": "12", "total_tokens": "42",
			"gross_cost_usd": "0.003000", "net_cost_usd": "0.002600", "unknown_gross_cost_records": "1", "unknown_net_cost_records": "1",
		} {
			if got := cell(name); got != want {
				t.Fatalf("FinOps %s = %q, want %q", name, got, want)
			}
		}
	}
	if unused != 1 {
		t.Fatalf("want one zero usage seat, got %d", unused)
	}
}
