package accesspolicy

import (
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestPolicyYAMLRoundTripSnakeCaseFields(t *testing.T) {
	expires := time.Date(2027, 1, 15, 12, 0, 0, 0, time.UTC)
	srcYAML := `id: corp-governance
description: Enterprise multi-plane controls
scope:
  kind: access_point
  id: ide-default
planes:
  - model
  - tool
mode: enforce
default_effect: deny
expires_at: 2027-01-15T12:00:00Z
subjects:
  groups:
    - source: okta
      id: engineering
rules:
  - id: allow-residency-and-read-tools
    description: Allow EU models and read-only tools for engineers
    planes:
      - model
      - tool
    effect: allow
    subjects:
      groups:
        - source: okta
          id: engineering
      roles:
        - developer
    except:
      workloads:
        - untrusted-bot
    targets:
      models:
        - claude-sonnet-*
      native_models:
        - claude-sonnet-4-5
      model_labels:
        residency:
          - eu
        tier:
          - standard
      tool_sets:
        - read-only
      access_points:
        - ide-default
    when: request.tenant_id != "" && caller.workload != "blocked"
    reason: allowed_by_policy
    message: permitted for engineering EU workloads
`

	var decoded Policy
	if err := yaml.Unmarshal([]byte(srcYAML), &decoded); err != nil {
		t.Fatalf("yaml.Unmarshal failed: %v", err)
	}
	if decoded.ID != "corp-governance" {
		t.Fatalf("ID = %q, want corp-governance", decoded.ID)
	}
	if decoded.DefaultEffect != EffectDeny {
		t.Fatalf("DefaultEffect = %q, want %q", decoded.DefaultEffect, EffectDeny)
	}
	if decoded.ExpiresAt == nil || !decoded.ExpiresAt.Equal(expires) {
		t.Fatalf("ExpiresAt = %v, want %v", decoded.ExpiresAt, expires)
	}
	if len(decoded.Rules) != 1 {
		t.Fatalf("len(Rules) = %d, want 1", len(decoded.Rules))
	}
	r := decoded.Rules[0]
	if len(r.Targets.NativeModels) != 1 || r.Targets.NativeModels[0] != "claude-sonnet-4-5" {
		t.Fatalf("NativeModels = %+v", r.Targets.NativeModels)
	}
	if len(r.Targets.ModelLabels["residency"]) != 1 || r.Targets.ModelLabels["residency"][0] != "eu" {
		t.Fatalf("ModelLabels = %+v", r.Targets.ModelLabels)
	}
	if len(r.Targets.ToolSets) != 1 || r.Targets.ToolSets[0] != "read-only" {
		t.Fatalf("ToolSets = %+v", r.Targets.ToolSets)
	}
	if len(r.Targets.AccessPoints) != 1 || r.Targets.AccessPoints[0] != "ide-default" {
		t.Fatalf("AccessPoints = %+v", r.Targets.AccessPoints)
	}

	cp, err := CompilePolicy(decoded)
	if err != nil {
		t.Fatalf("CompilePolicy after YAML unmarshal failed: %v", err)
	}
	if len(cp.rules) != 1 || len(cp.Policy.Rules) != 1 {
		t.Fatalf("compiled rule count = %d/%d, want 1", len(cp.rules), len(cp.Policy.Rules))
	}

	marshaled, err := yaml.Marshal(decoded)
	if err != nil {
		t.Fatalf("yaml.Marshal failed: %v", err)
	}
	var roundTripped Policy
	if err := yaml.Unmarshal(marshaled, &roundTripped); err != nil {
		t.Fatalf("round-trip yaml.Unmarshal failed: %v", err)
	}
	if roundTripped.DefaultEffect != EffectDeny ||
		roundTripped.ExpiresAt == nil || !roundTripped.ExpiresAt.Equal(expires) ||
		len(roundTripped.Rules) != 1 ||
		len(roundTripped.Rules[0].Targets.NativeModels) != 1 ||
		len(roundTripped.Rules[0].Targets.ModelLabels["residency"]) != 1 ||
		len(roundTripped.Rules[0].Targets.ToolSets) != 1 ||
		len(roundTripped.Rules[0].Targets.AccessPoints) != 1 {
		t.Fatalf("YAML round-trip lost snake_case fields: %+v", roundTripped)
	}
	if _, err := CompilePolicy(roundTripped); err != nil {
		t.Fatalf("CompilePolicy after round-trip failed: %v", err)
	}
}

func TestCompileRawPolicy(t *testing.T) {
	raw := []byte(`{
		"id": "raw-pol",
		"scope": {"kind": "tenant"},
		"planes": ["model"],
		"mode": "enforce",
		"default_effect": "deny",
		"rules": [{
			"id": "allow-sonnet",
			"effect": "allow",
			"subjects": {"any": true},
			"targets": {"models": ["claude-sonnet-*"]}
		}]
	}`)
	pol, cp, err := CompileRawPolicy(raw)
	if err != nil {
		t.Fatalf("CompileRawPolicy failed: %v", err)
	}
	if pol.ID != "raw-pol" || cp == nil || len(cp.rules) != 1 {
		t.Fatalf("unexpected compiled result: pol=%+v cp=%+v", pol, cp)
	}
	if _, _, err := CompileRawPolicy([]byte(`{"id":"bad","mode":"invalid"}`)); err == nil {
		t.Fatal("expected error for invalid raw policy")
	}
}

func TestPolicyYAMLApprovalAndMemoryRoundTrip(t *testing.T) {
	srcYAML := `id: memory-approval-policy
scope:
  kind: tenant
planes:
  - memory
mode: enforce
rules:
  - id: approve-memory-write
    planes:
      - memory
    effect: require_approval
    approval:
      ttl_seconds: 180
      max_uses: 3
      approver_roles:
        - admin
        - deployer
      approver_groups:
        - source: okta
          id: sec-ops
      require_justification: true
    subjects:
      any: true
    targets:
      any: true
    when: memory.namespace == "prod" && memory.operation == "write"
    message: production memory writes require approval
`
	var decoded Policy
	if err := yaml.Unmarshal([]byte(srcYAML), &decoded); err != nil {
		t.Fatalf("yaml.Unmarshal failed: %v", err)
	}
	cp, err := CompilePolicy(decoded)
	if err != nil {
		t.Fatalf("CompilePolicy failed: %v", err)
	}
	if len(cp.Policy.Rules) != 1 || cp.Policy.Rules[0].Approval == nil {
		t.Fatalf("expected compiled approval spec, got %+v", cp.Policy.Rules)
	}
	app := cp.Policy.Rules[0].Approval
	if app.TTLSeconds != 180 || app.MaxUses != 3 || !app.RequireJustification || len(app.ApproverRoles) != 2 || len(app.ApproverGroups) != 1 {
		t.Fatalf("unexpected decoded approval spec: %+v", app)
	}

	marshaled, err := yaml.Marshal(decoded)
	if err != nil {
		t.Fatalf("yaml.Marshal failed: %v", err)
	}
	var roundTripped Policy
	if err := yaml.Unmarshal(marshaled, &roundTripped); err != nil {
		t.Fatalf("round-trip yaml.Unmarshal failed: %v", err)
	}
	if _, err := CompilePolicy(roundTripped); err != nil {
		t.Fatalf("CompilePolicy after round-trip failed: %v", err)
	}
}
