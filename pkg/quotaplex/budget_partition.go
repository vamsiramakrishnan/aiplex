package quotaplex

import (
	"fmt"
	"net/url"
	"strings"
)

const (
	PartitionPerPrincipalModel   = "per_principal_model"
	PartitionPerPrincipalProject = "per_principal_project"
)

func compoundPartitionFormat(partition string) (prefix string, dimensions int) {
	switch partition {
	case PartitionPerPrincipalModel:
		return "principal-model:", 3
	case PartitionPerPrincipalProject:
		return "principal-project:", 2
	}
	return "", 0
}

// CompoundBudgetScopeKey encodes exact, ordered dimensions. Model partitions
// use principal, provider and canonical model. Project partitions use principal
// and the configured project. Path escaping keeps separators unambiguous.
func CompoundBudgetScopeKey(partition string, values ...string) (string, error) {
	prefix, dimensions := compoundPartitionFormat(partition)
	if dimensions == 0 || len(values) != dimensions {
		return "", fmt.Errorf("invalid compound budget partition dimensions")
	}
	escaped := make([]string, len(values))
	for i, value := range values {
		if policyText(value, false) != nil || strings.TrimSpace(value) != value {
			return "", fmt.Errorf("compound budget partition requires non-empty bounded dimensions")
		}
		escaped[i] = url.PathEscape(value)
	}
	key := prefix + strings.Join(escaped, "/")
	if policyText(key, false) != nil {
		return "", fmt.Errorf("compound budget scope_key exceeds its storage bound")
	}
	return key, nil
}

// ParseCompoundBudgetScopeKey accepts only the canonical, reversible spelling.
func ParseCompoundBudgetScopeKey(partition, key string) ([]string, error) {
	prefix, dimensions := compoundPartitionFormat(partition)
	if dimensions == 0 || !strings.HasPrefix(key, prefix) || policyText(key, false) != nil {
		return nil, fmt.Errorf("invalid scope_key for %s", partition)
	}
	values := strings.Split(key[len(prefix):], "/")
	if len(values) != dimensions {
		return nil, fmt.Errorf("scope_key for %s requires %d dimensions", partition, dimensions)
	}
	for i, part := range values {
		value, err := url.PathUnescape(part)
		if err != nil || policyText(value, false) != nil || strings.TrimSpace(value) != value || url.PathEscape(value) != part {
			return nil, fmt.Errorf("invalid scope_key dimension for %s", partition)
		}
		values[i] = value
	}
	return values, nil
}
