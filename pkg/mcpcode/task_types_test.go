package mcpcode

import "testing"

func TestTaskSpecMoney(t *testing.T) {
	for _, tc := range []struct {
		total, reserve string
		valid          bool
	}{
		{"", "", true}, {"1", "", false}, {"", "1", false}, {"0.20", "0.04", true},
		{"0.20", "0.2000", false}, {"0.19", "0.19001", false}, {"0.20", "0", false},
		{"1", "1e-2", false}, {"-1", "-2", false}, {"1", "0.000000000000000001", true},
		{"9007199254740993", "9007199254740992", true},
	} {
		s := TaskSpec{Source: "work", Verify: "check", MaxCalls: 2, VerifyCalls: 1, MaxUSD: tc.total, VerifyUSD: tc.reserve}
		if err := s.Validate(); (err == nil) != tc.valid {
			t.Errorf("total=%q reserve=%q: %v", tc.total, tc.reserve, err)
		}
	}
}
