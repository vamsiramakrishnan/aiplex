package egresscallout

import "github.com/vamsiramakrishnan/aiplex/pkg/modelapi"

// IsBAICGeneration also recognizes Business AI Code behind Antigravity Web.
func (t ExtractedTarget) IsBAICGeneration() bool {
	return t.Provider == modelapi.ProviderBusinessAICode && !t.ControlOp
}

// BAICPrincipalTokenTariff pins settlement semantics on the reservation. It
// cannot be supplied by a client and must survive a proxy or policy restart.
const BAICPrincipalTokenTariff = "baic-principal-tokens-v1"

func isBAICWire(wire string) bool {
	return wire == WireBusinessAICode || wire == WireAntigravityWeb
}

func (u *ObservedUsage) hasCacheWrite() bool {
	return u != nil && u.CacheWriteTokens != nil && *u.CacheWriteTokens != 0
}

// CompleteBAICTokens requires independent prompt and candidate counts and a
// matching terminal total. Missing thoughts are only safe when no tokens are
// left over. Do not silently distribute tool or other unclassified tokens.
func (u *ObservedUsage) CompleteBAICTokens() bool {
	if u == nil || u.UsageUnknown || u.InputTokens == nil || u.OutputTokens == nil ||
		u.TotalTokens == nil || *u.TotalTokens <= 0 || u.Validate() != nil ||
		u.hasCacheWrite() {
		return false
	}
	total := *u.InputTokens + *u.OutputTokens
	if u.ThoughtTokens != nil {
		total += *u.ThoughtTokens
	}
	return total == *u.TotalTokens
}
