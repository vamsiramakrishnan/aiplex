package quotaplex

import (
	"reflect"
	"strings"
	"testing"
)

func TestCompoundBudgetScopeKey(t *testing.T) {
	keys := map[string]bool{}
	for _, dimensions := range [][]string{
		{"a/b", "c", "d"}, {"a", "b/c", "d"}, {"a", "b", "c/d"},
		{"a%2Fb", "c", "d"}, {"principal:a", "c", "d"}, {"a", "c", "d"},
		{"主 体", "c", "d"},
	} {
		key, err := CompoundBudgetScopeKey(PartitionPerPrincipalModel, dimensions...)
		if err != nil || keys[key] {
			t.Fatalf("encoding %q: %q %v", dimensions, key, err)
		}
		keys[key] = true
		values, err := ParseCompoundBudgetScopeKey(PartitionPerPrincipalModel, key)
		if err != nil || !reflect.DeepEqual(values, dimensions) {
			t.Fatalf("round trip %q: %q %v", key, values, err)
		}
	}
	for _, key := range []string{
		"principal:alice", "principal-project:alice/model",
		"principal-model:alice/google/", "principal-model:/google/model",
		"principal-model:alice//model", "principal-model:alice/google/%2f",
		"principal-model:alice/google/%0A", "principal-model:%20/google/model",
		"principal-model:alice/google/model/extra", "principal-model:alice/google/" + strings.Repeat("a", 1024),
	} {
		if _, err := ParseCompoundBudgetScopeKey(PartitionPerPrincipalModel, key); err == nil {
			t.Errorf("accepted malformed scope key %q", key)
		}
	}
	for _, dimensions := range [][]string{{"", "dev"}, {"alice", "\t"}, {" alice", "dev"}, {"alice", strings.Repeat("a", 1024)}, {"alice"}} {
		if _, err := CompoundBudgetScopeKey(PartitionPerPrincipalProject, dimensions...); err == nil {
			t.Errorf("accepted invalid dimensions %q", dimensions)
		}
	}
}
