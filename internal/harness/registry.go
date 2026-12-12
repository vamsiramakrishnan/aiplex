package harness

import (
	"fmt"

	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// Target is a host-owned workstation writer, not a ClientPlex identity
// registration. In particular, Branchyard is a configuration target without a
// ClientPlex registration. Discovery never supplies executable planner code.
type Target struct {
	ID            string
	ConnectClient string
	command       string
	paths         func(Options) []string
	plan          func(*aiplex.AccessPointConnect, Options) (*Plan, error)
}

var writableTargets = []Target{
	{ID: "claude-code", command: "claude", paths: claudeFiles, ConnectClient: "claude-code", plan: PlanClaudeCode},
	{ID: "codex", command: "codex", paths: codexFiles, ConnectClient: "codex", plan: PlanCodex},
	{ID: "gemini-cli", command: "gemini", paths: geminiFiles, ConnectClient: "generic", plan: PlanGeminiCLI},
	{ID: "antigravity", command: "agy", paths: antigravityFiles, ConnectClient: "generic", plan: PlanAntigravity},
	{ID: "branchyard", command: "by", paths: branchyardFiles, ConnectClient: "generic", plan: PlanBranchyard},
}

func FindTarget(id string) (Target, bool) {
	for _, target := range writableTargets {
		if target.ID == id {
			return target, true
		}
	}
	return Target{}, false
}

func WritableTargets() []string {
	ids := make([]string, len(writableTargets))
	for i, target := range writableTargets {
		ids[i] = target.ID
	}
	return ids
}

func (t Target) Plan(c *aiplex.AccessPointConnect, options Options) (*Plan, error) {
	if t.plan == nil || c == nil {
		return nil, fmt.Errorf("known harness target and access point configuration required")
	}
	return t.plan(c, options)
}

// Writable is the original snapshot of supported writer IDs.
// Deprecated: use WritableTargets or FindTarget; mutating this slice does not
// register a planner or change the host's supported targets.
var Writable = WritableTargets()
