package budgets

import (
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

func cost(id, parent, currency, amount string) Budget {
	return Budget{ID: id, Parent: parent, Limit: Limit{Unit: UnitCost, Currency: currency, Amount: amount}, Window: Window{Kind: WindowCalendar, Unit: "month", TimeZone: "UTC"}}
}

func TestDecodeRefusesUnknownFieldsAndIDMismatch(t *testing.T) {
	if _, err := Decode("a", []byte(`{"id":"a","limit":{"unit":"tokens","amount":"1"},"window":{"kind":"calendar","unit":"day","time_zone":"UTC"},"surprise":1}`)); err == nil {
		t.Fatal("unknown field accepted")
	}
	if _, err := Decode("a", []byte(`{"id":"b"}`)); err == nil {
		t.Fatal("id mismatch accepted")
	}
	if _, err := Decode("a", []byte(`{"id":"a"} {"id":"a"}`)); err == nil {
		t.Fatal("trailing data accepted")
	}
}

func TestPartitionedBudgetFiltersNeedMembersOnWriteOnly(t *testing.T) {
	b := cost("seat", "", "USD", "5")
	for _, partition := range []string{PartitionPerPrincipal, PartitionPerActor, PartitionPerPrincipalModel, PartitionPerPrincipalProject} {
		b.Partition = partition
		for _, filters := range []Members{
			{Providers: []string{"google"}}, {Surfaces: []string{"vertex"}},
			{Models: []string{"gemini-pro"}}, {ModelPrefixes: []string{"gemini-"}},
		} {
			b.Members = filters
			if _, err := NewTree([]Budget{b}); err != nil {
				t.Fatalf("legacy budget blocked tree load: %v", err)
			}
			var fe *FieldError
			if err := b.ValidateMemberSelection(); !errors.As(err, &fe) || fe.Field != "members" {
				t.Fatalf("accepted %s with only %+v: %v", partition, filters, err)
			}
			b.Members.AccessPoints = []string{"ide"}
			if err := b.ValidateMemberSelection(); err != nil {
				t.Fatalf("entry point with filters: %v", err)
			}
		}
		b.Members = Members{}
		if err := b.ValidateMemberSelection(); err != nil {
			t.Fatalf("empty staged budget: %v", err)
		}
	}
	b.Partition = PartitionShared
	b.Members = Members{Models: []string{"gemini-pro"}}
	if err := b.ValidateMemberSelection(); err != nil {
		t.Fatalf("shared parent: %v", err)
	}
}

func TestTextLimitsCountCharactersOnWriteOnly(t *testing.T) {
	const zwj = "\u0915\u094d\u200d\u0937" // a joiner is part of the word, not a control character
	for field, set := range map[string]struct {
		max int
		in  func(*Budget, string)
	}{
		"display_name":    {MaxDisplayNameLength, func(b *Budget, v string) { b.DisplayName = v }},
		"refusal_message": {MaxRefusalMessageLength, func(b *Budget, v string) { b.RefusalMessage = v }},
	} {
		b := cost("team", "", "USD", "5")
		for _, ok := range []string{"", "a", zwj, strings.Repeat("a", set.max), strings.Repeat("\u0915", set.max), strings.Repeat("\U0001f6d1", set.max)} {
			set.in(&b, ok)
			if err := b.ValidateText(); err != nil {
				t.Errorf("%s of %d characters in %d bytes: %v", field, utf8.RuneCountInString(ok), len(ok), err)
			}
		}
		for _, bad := range []string{strings.Repeat("a", set.max+1), strings.Repeat("\u0915", set.max+1), " a", "a ", "a\nb", "a\x7fb", "a\u0085b", "a\u2028b", "a\u2029b", "a\xffb"} {
			set.in(&b, bad)
			var fe *FieldError
			if err := b.ValidateText(); !errors.As(err, &fe) || fe.Field != field || !strings.Contains(err.Error(), strconv.Itoa(set.max)+" characters") {
				t.Errorf("%s %.12q: %v", field, bad, err)
			}
			// Saved by a version with other limits: the tenant keeps its budgets.
			if _, err := NewTree([]Budget{b}); err != nil {
				t.Errorf("a saved %s stopped the tree: %v", field, err)
			}
		}
	}
}

func TestValidateRefusesBadSpecifications(t *testing.T) {
	ok := cost("a", "", "USD", "10.00")
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(*Budget){
		"id":           func(b *Budget) { b.ID = "bad id" },
		"unit":         func(b *Budget) { b.Limit.Unit = "bytes" },
		"currency":     func(b *Budget) { b.Limit.Currency = "usd" },
		"amount":       func(b *Budget) { b.Limit.Amount = "1e3" },
		"float":        func(b *Budget) { b.Limit.Amount = "-1" },
		"tokens-dec":   func(b *Budget) { b.Limit = Limit{Unit: UnitTokens, Amount: "1.5"} },
		"rolling-zero": func(b *Budget) { b.Window = Window{Kind: "rolling"} },
		"unknown-kind": func(b *Budget) { b.Window = Window{Kind: "sliding", Hours: 24} },
		"zone":         func(b *Budget) { b.Window.TimeZone = "Mars/Base" },
		"no-zone":      func(b *Budget) { b.Window.TimeZone = "" },
		"hours-cal":    func(b *Budget) { b.Window.Hours = 3 },
		"tumbling0":    func(b *Budget) { b.Window = Window{Kind: WindowTumbling} },
		"unknown":      func(b *Budget) { b.OnUnknownCost = "guess" },
		"cost-only":    func(b *Budget) { b.Limit = Limit{Unit: UnitTokens, Amount: "5"}; b.OnUnknownCost = OnUnknownCostDeny },
		"threshold":    func(b *Budget) { b.Thresholds = []int{0} },
		"dup-group": func(b *Budget) {
			g := quotaplex.GroupRef{Source: "s", ID: "g"}
			b.Members.Groups = []quotaplex.GroupRef{g, g}
		},
		"project": func(b *Budget) { b.Members.Projects = []string{"has space"} },
		"self":    func(b *Budget) { b.Parent = "a" },
	}
	for name, mutate := range cases {
		b := ok
		mutate(&b)
		if err := b.Validate(); err == nil {
			t.Errorf("%s accepted", name)
		} else {
			var fe *FieldError
			if !errors.As(err, &fe) || fe.Field == "" {
				t.Errorf("%s: error does not name a field: %v", name, err)
			}
		}
	}
}

func TestTreeRejectsCyclesDepthAndCrossCurrency(t *testing.T) {
	if _, err := NewTree([]Budget{cost("a", "b", "USD", "1"), cost("b", "a", "USD", "1")}); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("cycle: %v", err)
	}
	if _, err := NewTree([]Budget{cost("a", "missing", "USD", "1")}); err == nil {
		t.Fatal("missing parent accepted")
	}
	chain := []Budget{cost("l1", "", "USD", "1"), cost("l2", "l1", "USD", "1"), cost("l3", "l2", "USD", "1"), cost("l4", "l3", "USD", "1")}
	if _, err := NewTree(chain); err != nil {
		t.Fatalf("depth %d must be allowed: %v", MaxDepth, err)
	}
	if _, err := NewTree(append(chain, cost("l5", "l4", "USD", "1"))); err == nil || !strings.Contains(err.Error(), "levels deep") {
		t.Fatalf("depth: %v", err)
	}
	if _, err := NewTree([]Budget{cost("p", "", "USD", "10"), cost("c", "p", "EUR", "1")}); err == nil || !strings.Contains(err.Error(), "currenc") {
		t.Fatalf("cross-currency roll-up: %v", err)
	}
	// A tokens budget between two cost budgets does not hide a currency clash.
	mid := Budget{ID: "m", Parent: "p", Limit: Limit{Unit: UnitTokens, Amount: "5"}, Window: Window{Kind: WindowTumbling, Hours: 1}}
	if _, err := NewTree([]Budget{cost("p", "", "USD", "10"), mid, cost("c", "m", "EUR", "1")}); err == nil {
		t.Fatal("currency clash across a non-cost level accepted")
	}
	// Different units under one parent are fine.
	if _, err := NewTree([]Budget{cost("p", "", "USD", "10"), mid}); err != nil {
		t.Fatal(err)
	}
}

func TestResolveDrawsUpTheTreeAndExplainsWhy(t *testing.T) {
	grp := quotaplex.GroupRef{Source: "s", ID: "platform"}
	org := cost("org", "", "USD", "100")
	team := cost("team", "org", "USD", "40")
	team.Members.Groups = []quotaplex.GroupRef{grp}
	other := cost("other", "org", "USD", "40")
	other.Members.Principals = []string{"someone-else"}
	proj := cost("proj", "team", "USD", "10")
	proj.Members.Projects = []string{"apollo"}
	tree, err := NewTree([]Budget{org, team, other, proj})
	if err != nil {
		t.Fatal(err)
	}
	ids := func(ms []Match) string {
		var out []string
		for _, m := range ms {
			out = append(out, m.ID)
		}
		return strings.Join(out, ",")
	}
	got := tree.Resolve(Facts{Groups: []quotaplex.GroupRef{grp}, PrincipalID: "me"})
	if ids(got) != "team,org" || !got[0].Direct || got[1].Direct || got[1].ViaChild != "team" {
		t.Fatalf("%+v", got)
	}
	got = tree.Resolve(Facts{Groups: []quotaplex.GroupRef{grp}, Project: "apollo"})
	if ids(got) != "proj,team,org" || got[0].Reasons[0] != "project:apollo" {
		t.Fatalf("%+v", got)
	}
	if got = tree.Resolve(Facts{PrincipalID: "stranger"}); len(got) != 0 {
		t.Fatalf("a non-member draws from nothing: %+v", got)
	}
	// A group with the same id from another source is a different group.
	if got = tree.Resolve(Facts{Groups: []quotaplex.GroupRef{{Source: "other-source", ID: "platform"}}}); len(got) != 0 {
		t.Fatalf("group ids are source-qualified: %+v", got)
	}
	if !tree.DirectMember("team", Facts{Groups: []quotaplex.GroupRef{grp}}) || tree.DirectMember("org", Facts{Groups: []quotaplex.GroupRef{grp}}) {
		t.Fatal("direct membership")
	}
}

func TestEmptyMembersMatchNobodyDirectly(t *testing.T) {
	tree, _ := NewTree([]Budget{cost("lonely", "", "USD", "1")})
	if got := tree.Resolve(Facts{PrincipalID: "x", AccessPointID: "y"}); len(got) != 0 {
		t.Fatal("a budget with no members must not match everyone")
	}
}

func TestAmountsAreExact(t *testing.T) {
	cases := []struct {
		in    string
		scale uint8
		want  int64
		bad   bool
	}{
		{"250.00", 6, 250000000, false},
		{"0.000001", 6, 1, false},
		{"0.0000001", 6, 0, true}, // finer than the meter
		{"100", 0, 100, false},
		{"1.5", 0, 0, true},
		{"9223372036854775807", 0, 9223372036854775807, false},
		{"9223372036854775808", 0, 0, true},
		{"00.5", 6, 0, true},
		{"", 0, 0, true},
	}
	for _, c := range cases {
		got, err := ParseAmount(c.in, c.scale)
		if (err != nil) != c.bad || (!c.bad && got != c.want) {
			t.Errorf("%q/%d: %d %v", c.in, c.scale, got, err)
		}
	}
	if FormatAmount(250000000, 6) != "250.000000" || FormatAmount(1, 6) != "0.000001" || FormatAmount(5, 0) != "5" {
		t.Fatal(FormatAmount(1, 6))
	}
}

func TestCalendarWindowsFollowTheConfiguredZone(t *testing.T) {
	b := cost("a", "", "USD", "1")
	b.Window = Window{Kind: WindowCalendar, Unit: "month", TimeZone: "Australia/Melbourne"}
	p, err := b.Period()
	if err != nil {
		t.Fatal(err)
	}
	// 2026-02-28 20:00 UTC is 2026-03-01 07:00 in Melbourne (UTC+11): March.
	w, err := p.Resolve(time.Date(2026, 2, 28, 20, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 2, 28, 13, 0, 0, 0, time.UTC); !w.Start.Equal(want) {
		t.Fatalf("month starts at local midnight: %v", w.Start)
	}
	w2, _ := p.Resolve(time.Date(2026, 2, 28, 12, 59, 0, 0, time.UTC)) // still February locally
	if !w2.End.Equal(w.Start) {
		t.Fatalf("windows are adjacent at the zone boundary: %v %v", w2.End, w.Start)
	}
	// Weeks start Monday.
	b.Window = Window{Kind: WindowCalendar, Unit: "week", TimeZone: "UTC"}
	p, _ = b.Period()
	w, _ = p.Resolve(time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)) // a Wednesday
	if w.Start.Weekday() != time.Monday || w.Start.Day() != 9 {
		t.Fatalf("week: %v", w.Start)
	}
	// Tumbling windows are consecutive N-hour buckets from the UTC anchor.
	b.Window = Window{Kind: WindowTumbling, Hours: 6}
	p, _ = b.Period()
	w, _ = p.Resolve(time.Date(2026, 11, 11, 7, 30, 0, 0, time.UTC))
	if w.Start.Hour() != 6 || w.End.Sub(w.Start) != 6*time.Hour {
		t.Fatalf("tumbling: %v", w)
	}
}

func TestDrawConversion(t *testing.T) {
	b := cost("a", "", "USD", "2.50")
	d, err := b.Draw(6)
	if err != nil || d.Limit != 2500000 || d.Currency != "USD" || d.Scale != 6 || d.OnUnknownCost != "deny" || len(d.Thresholds) != 3 {
		t.Fatalf("%+v %v", d, err)
	}
	if _, err = b.Draw(1); err == nil {
		t.Fatal("an amount finer than the meter scale must be refused, not rounded")
	}
	b.OnUnknownCost = OnUnknownCostAllowAndFlag
	if d, _ = b.Draw(6); d.OnUnknownCost != "allow_and_flag" {
		t.Fatal(d)
	}
	tok := Budget{ID: "t", Limit: Limit{Unit: UnitTokens, Amount: "1000"}, Window: Window{Kind: WindowTumbling, Hours: 1}}
	if d, err = tok.Draw(0); err != nil || d.Limit != 1000 || d.Unit != "tokens" {
		t.Fatalf("%+v %v", d, err)
	}
	if err = quotaplex.ValidateDraw(d); err != nil {
		t.Fatal(err)
	}
}

func TestAppliesByPlane(t *testing.T) {
	req := Budget{Limit: Limit{Unit: UnitRequests}}
	tok := Budget{Limit: Limit{Unit: UnitTokens}}
	if !req.Applies("mcplex") || tok.Applies("mcplex") || !tok.Applies("llmplex") {
		t.Fatal("token and cost budgets count model traffic only")
	}
}

// A budget saved before include_tool_calls existed has no such field. It must
// decode, validate and behave exactly as before: model traffic only.
func TestStoredBudgetWithoutIncludeToolCallsCountsModelsOnly(t *testing.T) {
	old := []byte(`{"id":"spend","display_name":"Finance spend","limit":{"unit":"cost","currency":"USD","amount":"0.004"},"window":{"kind":"calendar","unit":"month","time_zone":"UTC"},"members":{"groups":[{"source":"source-x","id":"finance"}]},"on_unknown_cost":"deny"}`)
	b, err := Decode("spend", old)
	if err != nil {
		t.Fatal(err)
	}
	if err = b.Validate(); err != nil {
		t.Fatal(err)
	}
	if b.IncludeToolCalls || b.Applies("mcplex") || b.Applies("a2aplex") || !b.Applies("llmplex") {
		t.Fatalf("a budget that did not opt in must count model traffic only: %+v", b)
	}
	before, _ := cost("spend", "", "USD", "0.004").Draw(6)
	after, err := b.Draw(6)
	if err != nil || quotaplex.DrawShape(before) != quotaplex.DrawShape(after) {
		t.Fatalf("the draw of an old budget changed: %+v %v", after, err)
	}
}

func TestIncludeToolCallsIsACostBudgetOptIn(t *testing.T) {
	b := cost("spend", "", "USD", "10.00")
	b.IncludeToolCalls = true
	if err := b.Validate(); err != nil {
		t.Fatal(err)
	}
	if !b.Applies("llmplex") || !b.Applies("mcplex") || b.Applies("a2aplex") || b.Applies("skillsplex") {
		t.Fatal("an opted-in cost budget counts model and tool calls, nothing else")
	}
	if b.AppliesToDeploymentAction() || !(Budget{Limit: Limit{Unit: UnitRequests}}).AppliesToDeploymentAction() {
		t.Fatal("deployment actions are counted by request budgets only, never through include_tool_calls")
	}
	// Opting in keeps the counter: the field is not part of the draw's shape.
	d1, _ := cost("spend", "", "USD", "10.00").Draw(6)
	d2, _ := b.Draw(6)
	if quotaplex.DrawShape(d1) != quotaplex.DrawShape(d2) {
		t.Fatal("turning include_tool_calls on must not start a new counter")
	}
	for name, l := range map[string]Limit{"requests": {Unit: UnitRequests, Amount: "5"}, "tokens": {Unit: UnitTokens, Amount: "5"}} {
		nb := b
		nb.Limit = l
		err := nb.Validate()
		var fe *FieldError
		if err == nil || !errors.As(err, &fe) || fe.Field != "include_tool_calls" {
			t.Fatalf("%s: include_tool_calls accepted or unnamed: %v", name, err)
		}
		if name == "requests" && !strings.Contains(err.Error(), "every plane") {
			t.Fatalf("the refusal says why: %v", err)
		}
		if name == "tokens" && !strings.Contains(err.Error(), "token") {
			t.Fatalf("the refusal says why: %v", err)
		}
	}
	raw := []byte(`{"id":"spend","limit":{"unit":"cost","currency":"USD","amount":"1"},"window":{"kind":"calendar","unit":"day","time_zone":"UTC"},"include_tool_calls":true}`)
	if d, err := Decode("spend", raw); err != nil || !d.IncludeToolCalls {
		t.Fatalf("%+v %v", d, err)
	}
}

func TestMeteringBasisValidation(t *testing.T) {
	for _, basis := range []string{"", MeteringBasisNet, MeteringBasisGross} {
		b := cost("spend", "", "USD", "10.00")
		b.MeteringBasis = basis
		if err := b.Validate(); err != nil {
			t.Fatalf("cost budget with metering_basis=%q failed validation: %v", basis, err)
		}
	}

	mwCost := Budget{
		ID:            "mw-cost",
		MeteringBasis: MeteringBasisGross,
		Windows: []WindowSpec{
			{ID: "daily", Limit: Limit{Unit: UnitCost, Currency: "USD", Amount: "5.00"}, Window: Window{Kind: WindowCalendar, Unit: "day", TimeZone: "UTC"}},
		},
	}
	if err := mwCost.Validate(); err != nil {
		t.Fatalf("multi-window cost budget with metering_basis=gross failed validation: %v", err)
	}

	// Reject unknown metering_basis values.
	for _, badBasis := range []string{"NET", "gross ", "discounted", "unknown"} {
		b := cost("spend", "", "USD", "10.00")
		b.MeteringBasis = badBasis
		err := b.Validate()
		var fe *FieldError
		if err == nil || !errors.As(err, &fe) || fe.Field != "metering_basis" {
			t.Errorf("bad metering_basis %q: expected FieldError(metering_basis), got %v", badBasis, err)
		}
	}

	// Reject metering_basis on non-cost budgets (tokens, requests, and multi-window tokens).
	nonCostCases := []Budget{
		{ID: "tok", MeteringBasis: MeteringBasisNet, Limit: Limit{Unit: UnitTokens, Amount: "100"}, Window: Window{Kind: WindowTumbling, Hours: 1}},
		{ID: "req", MeteringBasis: MeteringBasisGross, Limit: Limit{Unit: UnitRequests, Amount: "10"}, Window: Window{Kind: WindowTumbling, Hours: 1}},
		{ID: "mw-tok", MeteringBasis: MeteringBasisNet, Windows: []WindowSpec{{ID: "d", Limit: Limit{Unit: UnitTokens, Amount: "100"}, Window: Window{Kind: WindowTumbling, Hours: 1}}}},
	}
	for _, b := range nonCostCases {
		err := b.Validate()
		var fe *FieldError
		if err == nil || !errors.As(err, &fe) || fe.Field != "metering_basis" {
			t.Errorf("%s: expected FieldError(metering_basis), got %v", b.ID, err)
		}
	}

	raw := []byte(`{"id":"spend","limit":{"unit":"cost","currency":"USD","amount":"10.00"},"window":{"kind":"calendar","unit":"day","time_zone":"UTC"},"metering_basis":"gross"}`)
	dec, err := Decode("spend", raw)
	if err != nil || dec.MeteringBasis != MeteringBasisGross {
		t.Fatalf("Decode metering_basis failed: %+v err=%v", dec, err)
	}
	if d, err := dec.Draw(6); err != nil || d.MeteringBasis != MeteringBasisGross {
		t.Fatalf("Draw did not copy MeteringBasis: %+v err=%v", d, err)
	}
	if draws, err := mwCost.Draws(6, ""); err != nil || len(draws) != 1 || draws[0].MeteringBasis != MeteringBasisGross {
		t.Fatalf("Draws did not copy MeteringBasis: %+v err=%v", draws, err)
	}
}

func TestScopeKeyUsesVerifiedModel(t *testing.T) {
	b := Budget{ID: "paid", Partition: PartitionPerPrincipalModel}
	f := Facts{PrincipalID: "alex", ModelProvider: "vertex", CanonicalModel: "model/1", Model: "latest"}
	key, err := b.ScopeKey(f)
	if err != nil || key == "" {
		t.Fatalf("verified scope: %q %v", key, err)
	}
	f.Model = "another-alias"
	if alias, err := b.ScopeKey(f); err != nil || alias != key {
		t.Fatalf("alias changed counter: %q %v", alias, err)
	}
	for _, field := range []*string{&f.PrincipalID, &f.ModelProvider, &f.CanonicalModel} {
		original := *field
		*field = original + "-other"
		if other, err := b.ScopeKey(f); err != nil || other == key || other == "" {
			t.Fatalf("distinct dimension merged: %q %v", other, err)
		}
		*field = ""
		if missing, err := b.ScopeKey(f); err == nil || missing != "" {
			t.Fatalf("missing dimension accepted: %q %v", missing, err)
		}
		*field = original
	}
}
