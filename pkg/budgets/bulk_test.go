package budgets

import (
	"maps"
	"testing"
)

func TestRepeatedBulkRows(t *testing.T) {
	for _, tc := range []struct {
		name, mode string
		rows       []BulkRow
		want       map[int]int
	}{
		{"different people", AdjustmentModeTopUp, []BulkRow{{"a", ""}, {"b", ""}}, map[int]int{}},
		{"one person twice", AdjustmentModeTopUp, []BulkRow{{"a", ""}, {"b", ""}, {"a", ""}, {"a", ""}}, map[int]int{2: 0, 3: 0}},
		{"two approvals", AdjustmentModeTopUp, []BulkRow{{"a", "e-1"}, {"a", "e-2"}}, map[int]int{}},
		{"one approval twice", AdjustmentModeTopUp, []BulkRow{{"a", "e-1"}, {"a", "e-2"}, {"a", "e-2"}}, map[int]int{2: 1}},
		{"an ID on the second row only", AdjustmentModeTopUp, []BulkRow{{"a", ""}, {"a", "e-1"}, {"a", "e-2"}}, map[int]int{1: 0, 2: 0}},
		{"an ID on the first row only", AdjustmentModeTopUp, []BulkRow{{"a", "e-1"}, {"a", ""}, {"a", "e-2"}}, map[int]int{1: 0}},
		{"one ID for two people", AdjustmentModeTopUp, []BulkRow{{"a", "e-1"}, {"b", "e-1"}}, map[int]int{}},
		{"a scope has one limit", AdjustmentModeOverrideLimit, []BulkRow{{"a", "e-1"}, {"a", "e-2"}}, map[int]int{1: 0}},
		{"rows without a scope", AdjustmentModeTopUp, []BulkRow{{"", ""}, {"", ""}}, map[int]int{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := RepeatedBulkRows(tc.mode, tc.rows); !maps.Equal(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}
