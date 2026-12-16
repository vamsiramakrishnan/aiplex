package main

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

func readScenarios(t *testing.T) []scenario {
	t.Helper()
	b, err := os.ReadFile("scenarios.json")
	if err != nil {
		t.Fatal(err)
	}
	var ss []scenario
	if err := decodeScenarios(b, &ss); err != nil {
		t.Fatal(err)
	}
	return ss
}

func TestSensitivityExpected(t *testing.T) {
	ss := readScenarios(t)
	// Independent known-value oracle, not a comparison of the implementation
	// with itself. 8000*1.25 + 8000*.125 + 2048*10 = 31480.
	want := []struct{ hold, parallel, serial, stranded int64 }{
		{1000, 200, 866, 820},
		{31480, 6, 26, 27750},
		{105440, 1, 15, 100625},
		{301340, 0, 0, 200000},
		{4358144, 0, 0, 0},
		{42176, 4, 19, 36600},
		{14280, 14, 66, 11900},
		{28560, 7, 31, 23300},
		{27960, 7, 32, 24800},
		{74560, 2, 9, 68600},
	}
	if len(ss) != len(want) {
		t.Fatal("scenario count changed")
	}
	for i, s := range ss {
		t.Run(s.Name, func(t *testing.T) {
			r, err := evaluate(s, 200000)
			w := want[i]
			if err != nil || r.HoldMicros != w.hold || r.ConcurrentHolds != w.parallel {
				t.Fatalf("%+v, %v", r, err)
			}
			if s.Observed != nil && (r.SerialCalls == nil || *r.SerialCalls != w.serial || *r.StrandedMicros != w.stranded) {
				t.Fatalf("%+v", r)
			}
		})
	}
}

func TestSensitivityBoundaries(t *testing.T) {
	s := readScenarios(t)[1]
	for _, tc := range []struct{ budget, want int64 }{{31479, 0}, {31480, 1}, {62959, 1}, {62960, 2}} {
		r, err := evaluate(s, tc.budget)
		if err != nil || r.ConcurrentHolds != tc.want {
			t.Fatalf("budget %d result %+v %v", tc.budget, r, err)
		}
	}
	var u egresscallout.ObservedUsage
	if err := json.Unmarshal([]byte(`{"input_tokens":8001,"cached_tokens":3000,"output_tokens":1,"total_tokens":8002}`), &u); err != nil {
		t.Fatal(err)
	}
	s.Observed = &u
	if r, err := evaluate(s, 200000); err != nil || r.Status != "bound_violation" || r.SerialCalls != nil {
		t.Fatalf("%+v %v", r, err)
	}
	*s.Observed.TotalTokens = 8003
	if r, err := evaluate(s, 200000); err != nil || r.Status != "unknown_usage_retain_hold" || r.SettledMicros != nil {
		t.Fatalf("%+v %v", r, err)
	}
	s.Prices[1].Numerator = 11
	if _, err := evaluate(s, 200000); err == nil {
		t.Fatal("premium cache accepted")
	}
}

func TestSyntheticScenarioMatchesExample(t *testing.T) {
	// The checked-in sample remains synthetic; the sensitivity fixture must
	// not silently diverge from the actual sample's rates and ceilings.
	b, err := os.ReadFile("../../../examples/baic-native/quota.json")
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Host struct {
			Tenants []struct {
				BusinessAI struct {
					Tariffs []struct {
						Bounds map[string]int64 `json:"bounds"`
					} `json:"native_tariffs"`
				} `json:"business_ai_code"`
				Policy struct {
					PriceBooks []struct {
						Prices []quotaplex.UnitPrice `json:"prices"`
					} `json:"price_books"`
				} `json:"policy"`
			} `json:"tenants"`
		} `json:"host"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Host.Tenants) != 1 || len(cfg.Host.Tenants[0].BusinessAI.Tariffs) != 1 || len(cfg.Host.Tenants[0].Policy.PriceBooks) != 1 {
		t.Fatal("example shape changed")
	}
	tenant := cfg.Host.Tenants[0]
	s := readScenarios(t)[0]
	if !reflect.DeepEqual(map[string]int64(s.Bounds), tenant.BusinessAI.Tariffs[0].Bounds) || !reflect.DeepEqual(s.Prices, tenant.Policy.PriceBooks[0].Prices) {
		t.Fatal("synthetic sensitivity must track the example")
	}
}

func TestReferencePriceTierAndRounding(t *testing.T) {
	// AIPlex does not switch a native book at this threshold. Exercise the
	// separately selected public reference rates and exact rational rounding.
	s := readScenarios(t)[1]
	s.Bounds = quotaplex.Vector{"uncached_input_tokens": 200000, "cached_tokens": 1, "output_tokens": 1, "thought_tokens": 1}
	s.Observed = nil
	r, err := evaluate(s, 200000)
	if err != nil || r.HoldMicros != 250021 || r.ConcurrentHolds != 0 {
		t.Fatalf("low tier %+v: %v", r, err)
	}
	s.Bounds["uncached_input_tokens"]++
	s.Prices[0].Numerator, s.Prices[0].Denominator = 5, 2
	s.Prices[1].Numerator, s.Prices[1].Denominator = 1, 4
	s.Prices[2].Numerator, s.Prices[3].Numerator = 15, 15
	r, err = evaluate(s, 200000)
	if err != nil || r.HoldMicros != 500033 || r.ConcurrentHolds != 0 {
		t.Fatalf("high tier %+v: %v", r, err)
	}
	s = readScenarios(t)[1]
	var u egresscallout.ObservedUsage
	if err := json.Unmarshal([]byte(`{"input_tokens":1,"output_tokens":0,"total_tokens":1}`), &u); err != nil {
		t.Fatal(err)
	}
	s.Observed = &u
	r, err = evaluate(s, 200000)
	if err != nil || r.SettledMicros == nil || *r.SettledMicros != 2 {
		t.Fatalf("rounding %+v: %v", r, err)
	}
}
