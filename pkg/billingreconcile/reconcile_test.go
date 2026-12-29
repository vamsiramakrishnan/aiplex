package billingreconcile

import (
	"math/big"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func rat(s string) *big.Rat {
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		panic(s)
	}
	return r
}

func bill(day, ap, surface, cur, cost, credits string) BilledRow {
	return BilledRow{Day: day, AccessPoint: ap, Surface: surface, Currency: cur, Cost: rat(cost), Credits: rat(credits), LineItems: 1, Unattributed: ap == "" && surface == ""}
}

func group(day, ap, surface string, records, unknown int64, costs ...usageledger.CostTotal) usageledger.SummaryGroup {
	d, err := time.Parse("2006-01-02", day)
	if err != nil {
		panic(err)
	}
	return usageledger.SummaryGroup{Key: map[string]string{"access_point_id": ap, "resource_id": surface}, BucketStart: &d, Records: records, UnknownCostRecords: unknown, Cost: costs}
}

func cost(basis, cur, amount string, scale uint8, records int64) usageledger.CostTotal {
	return usageledger.CostTotal{Basis: basis, Currency: cur, Amount: amount, Scale: scale, Records: records}
}

var now = time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)

func mustTol(t *testing.T, s string) Tolerance {
	t.Helper()
	tol, err := ParseTolerance(s)
	if err != nil {
		t.Fatal(err)
	}
	return tol
}

func TestParseTolerance(t *testing.T) {
	for _, bad := range []string{"", "-1%", "101%", "abc", "-0.5", "%"} {
		if _, err := ParseTolerance(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	tol := mustTol(t, "2%")
	if !tol.Within(rat("100"), rat("2")) || !tol.Within(rat("100"), rat("-2")) || tol.Within(rat("100"), rat("2.000001")) {
		t.Error("relative tolerance is wrong")
	}
	if tol.Within(rat("0"), rat("0.01")) || !tol.Within(rat("0"), rat("0")) {
		t.Error("relative tolerance of a zero bill must allow only zero")
	}
	abs := mustTol(t, "0.50")
	if !abs.Within(rat("1000"), rat("0.5")) || abs.Within(rat("1000"), rat("0.51")) {
		t.Error("absolute tolerance is wrong")
	}
}

func TestLabelValue(t *testing.T) {
	for in, want := range map[string]string{"ide": "ide", "Team.IDE/1": "team_ide_1", "a-b_c": "a-b_c"} {
		if got := LabelValue(in); got != want {
			t.Errorf("LabelValue(%q) = %q, want %q", in, got, want)
		}
	}
	long := LabelValue(string(make([]byte, 100)))
	if len(long) != 63 {
		t.Errorf("label value not cut to 63: %d", len(long))
	}
}

func byKey(rows []Row) map[string]Row {
	out := map[string]Row{}
	for _, r := range rows {
		out[r.Day+"|"+r.AccessPoint+"|"+r.Surface+"|"+r.Currency] = r
	}
	return out
}

func TestCompare(t *testing.T) {
	billed := []BilledRow{
		bill("2026-12-25", "ide", "vertex-main", "USD", "10.00", "-1.00"),  // ok: AIPlex 10.10
		bill("2026-12-25", "batch", "vertex-main", "USD", "5.00", "0"),     // outside: AIPlex 4.00
		bill("2026-12-25", "", "", "USD", "7.00", "-0.50"),                 // unattributed
		bill("2026-12-26", "ide", "vertex-main", "USD", "3.00", "0"),       // unverified: unknowns
		bill("2026-12-26", "eu", "vertex-eu", "EUR", "2.00", "0"),          // currency mismatch
		bill("2026-12-27", "ghost", "vertex-main", "USD", "1.00", "0"),     // billed, no AIPlex
		bill("2026-12-28", "ide", "vertex-main", "USD", "1.00", "0"),       // incomplete (yesterday)
		bill("2026-12-29", "ide", "vertex-main", "USD", "0.10", "0"),       // incomplete (today)
		bill("2026-12-25", "Team.IDE", "vertex-main", "USD", "1.00", "0"),  // matched after label normalization
		bill("2026-12-25", "team_ide", "vertex-main", "USD", "0.00", "0"),  // same label value, summed
		bill("2026-12-25", "net", "vertex-main", "USD", "10.00", "-10.00"), // compared gross by default
	}
	ledger := []usageledger.SummaryGroup{
		group("2026-12-25", "ide", "vertex-main", 4, 0, cost("settled", "USD", "1010", 2, 3), cost("estimated", "USD", "0", 2, 1)),
		group("2026-12-25", "batch", "vertex-main", 2, 0, cost("estimated", "USD", "4000000", 6, 2)),
		group("2026-12-26", "ide", "vertex-main", 5, 2, cost("estimated", "USD", "300", 2, 3)),
		group("2026-12-26", "eu", "vertex-eu", 1, 0, cost("estimated", "USD", "200", 2, 1)),
		group("2026-12-27", "only-aiplex", "vertex-main", 1, 0, cost("settled", "USD", "50", 2, 1)),
		group("2026-12-28", "ide", "vertex-main", 1, 0, cost("settled", "USD", "1", 2, 1)),
		group("2026-12-25", "Team.IDE", "vertex-main", 1, 0, cost("settled", "USD", "100", 2, 1)),
		group("2026-12-25", "net", "vertex-main", 1, 0, cost("settled", "USD", "1000", 2, 1)),
		group("2026-12-27", "unpriced", "vertex-main", 3, 3),
	}
	rep, err := Compare(billed, ledger, Options{Tolerance: mustTol(t, "2%"), Compare: CompareGross, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	rows := byKey(rep.Rows)
	want := map[string]string{
		"2026-12-25|ide|vertex-main|USD":         StatusOK,
		"2026-12-25|batch|vertex-main|USD":       StatusOutside,
		"2026-12-26|ide|vertex-main|USD":         StatusUnverified,
		"2026-12-26|eu|vertex-eu|EUR":            StatusCurrencyMismatch,
		"2026-12-26|eu|vertex-eu|USD":            StatusCurrencyMismatch,
		"2026-12-27|ghost|vertex-main|USD":       StatusOutside,
		"2026-12-27|only-aiplex|vertex-main|USD": StatusOutside,
		"2026-12-27|unpriced|vertex-main|":       StatusUnverified,
		"2026-12-28|ide|vertex-main|USD":         StatusIncomplete,
		"2026-12-29|ide|vertex-main|USD":         StatusIncomplete,
		"2026-12-25|team_ide|vertex-main|USD":    StatusOK,
		"2026-12-25|net|vertex-main|USD":         StatusOK,
	}
	if len(rows) != len(want) {
		t.Errorf("%d rows, want %d: %+v", len(rows), len(want), rep.Rows)
	}
	for k, status := range want {
		r, ok := rows[k]
		if !ok {
			t.Errorf("no row %s", k)
			continue
		}
		if r.Status != status {
			t.Errorf("%s: status %s, want %s (%+v)", k, r.Status, status, r)
		}
	}
	if r := rows["2026-12-25|ide|vertex-main|USD"]; r.Billed != "10.000000" || r.AIPlexCost != "10.100000" || r.Difference != "0.100000" || r.BilledCredits != "-1.000000" || r.AIPlexSettled != "10.100000" {
		t.Errorf("ok row = %+v", r)
	}
	if r := rows["2026-12-25|batch|vertex-main|USD"]; r.Difference != "-1.000000" {
		t.Errorf("outside row = %+v", r)
	}
	// Unknown stays unknown: counted, never added as zero cost, and marked.
	if r := rows["2026-12-26|ide|vertex-main|USD"]; r.AIPlexUnknownCostRecords != 2 || r.AIPlexCost != "3.000000" {
		t.Errorf("unverified row = %+v", r)
	}
	if r := rows["2026-12-27|unpriced|vertex-main|"]; r.AIPlexUnknownCostRecords != 3 || r.AIPlexRecords != 3 {
		t.Errorf("unpriced row = %+v", r)
	}
	if r := rows["2026-12-28|ide|vertex-main|USD"]; !r.Incomplete {
		t.Errorf("yesterday not incomplete: %+v", r)
	}
	if rep.IncompleteFrom != "2026-12-28" {
		t.Errorf("incomplete from %s", rep.IncompleteFrom)
	}
	if rep.AIPlexUnknownCostRecords != 5 {
		t.Errorf("report unknown = %d", rep.AIPlexUnknownCostRecords)
	}
	if rep.Failures != 7 || rep.OK {
		t.Errorf("failures = %d ok = %v", rep.Failures, rep.OK)
	}
	if len(rep.Unattributed) != 1 || rep.Unattributed[0].Gross != "7.000000" || rep.Unattributed[0].Credits != "-0.500000" {
		t.Errorf("unattributed = %+v", rep.Unattributed)
	}
	var usd *Total
	for i := range rep.Totals {
		if rep.Totals[i].Currency == "USD" {
			usd = &rep.Totals[i]
		}
	}
	if usd == nil || !usd.IncludesUnknown || !usd.IncludesIncomplete || usd.Unattributed != "7.000000" || usd.AIPlexUnknownCostRecords != 2 {
		t.Errorf("USD total = %+v", usd)
	}
}

func TestCompareNet(t *testing.T) {
	billed := []BilledRow{bill("2026-12-25", "net", "vertex-main", "USD", "10.00", "-10.00")}
	ledger := []usageledger.SummaryGroup{group("2026-12-25", "net", "vertex-main", 1, 0, cost("settled", "USD", "1000", 2, 1))}
	rep, err := Compare(billed, ledger, Options{Tolerance: mustTol(t, "2%"), Compare: CompareNet, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Rows[0].Status != StatusOutside || rep.Rows[0].Billed != "0.000000" || rep.OK {
		t.Errorf("net row = %+v", rep.Rows[0])
	}
}

func TestCompareAllIncompleteIsOK(t *testing.T) {
	billed := []BilledRow{bill("2026-12-28", "ide", "s", "USD", "100", "0")}
	rep, err := Compare(billed, nil, Options{Tolerance: mustTol(t, "0%"), Compare: CompareGross, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK || rep.Rows[0].Status != StatusIncomplete {
		t.Errorf("report = %+v", rep)
	}
}

func TestCompareRefusesBadInput(t *testing.T) {
	if _, err := Compare(nil, nil, Options{Compare: CompareGross, Now: now}); err == nil {
		t.Error("missing tolerance accepted")
	}
	if _, err := Compare(nil, nil, Options{Tolerance: mustTol(t, "1%"), Compare: "list", Now: now}); err == nil {
		t.Error("bad compare accepted")
	}
	g := group("2026-12-25", "a", "s", 1, 0)
	g.BucketStart = nil
	if _, err := Compare(nil, []usageledger.SummaryGroup{g}, Options{Tolerance: mustTol(t, "1%"), Compare: CompareGross, Now: now}); err == nil {
		t.Error("group without a day accepted")
	}
}
