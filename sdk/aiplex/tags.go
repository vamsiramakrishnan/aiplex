package aiplex

import (
	"sort"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// Standard request headers and well-known correlation tag keys used across
// AIPlex, Branchyard, and Straitjacket.
const (
	// HeaderTags carries caller-supplied correlation tags ("key=value,key=value").
	HeaderTags = "X-AIPlex-Tags"
	// HeaderClientRequestID carries the caller's own request or call identifier
	// for exact join with AIPlex's usage ledger (1..128 of [A-Za-z0-9._:-]).
	HeaderClientRequestID = "X-Client-Request-Id"

	// Well-known correlation tag keys for multi-agent swarms and DAGs.
	TagByDAG      = "by_dag"
	TagByBranch   = "by_branch"
	TagByTurn     = "by_turn"
	TagByTenant   = "by_tenant"
	TagByHarness  = "by_harness"
	TagBySkillSet = "by_skill_set"
	TagBySkills   = "by_skills"
	TagSJRun      = "sj_run"

	maxTagsHeaderBytes = 512
)

// FormatTags validates and encodes correlation tags for the X-AIPlex-Tags
// header in deterministic sorted-key order. Returns an empty string for an
// empty map, or *InputError if any key/value violates usage-ledger tag rules,
// exceeds 16 entries, or exceeds the 512-byte header budget.
func FormatTags(tags map[string]string) (string, error) {
	if len(tags) == 0 {
		return "", nil
	}
	if len(tags) > usageledger.MaxTags {
		return "", inputErr("at most %d tags are allowed", usageledger.MaxTags)
	}
	keys := make([]string, 0, len(tags))
	for k := range tags {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		if !usageledger.ValidTagKey(k) {
			return "", inputErr("invalid tag key %q ([a-z][a-z0-9_.-]{0,31})", k)
		}
		v := tags[k]
		if !usageledger.ValidTagValue(v) || v == usageledger.TagOverflowValue {
			return "", inputErr("invalid tag value for key %q", k)
		}
		parts = append(parts, k+"="+v)
	}
	out := strings.Join(parts, ",")
	if len(out) > maxTagsHeaderBytes {
		return "", inputErr("formatted %s header exceeds %d bytes", HeaderTags, maxTagsHeaderBytes)
	}
	return out, nil
}

func validateClientRequestID(id string) error {
	if id == "" {
		return nil
	}
	if len(id) > 128 {
		return inputErr("client request ID must be at most 128 characters")
	}
	for i := 0; i < len(id); i++ {
		b := id[i]
		if (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '.' || b == '_' || b == ':' || b == '-' {
			continue
		}
		return inputErr("client request ID contains invalid character %q", b)
	}
	return nil
}
