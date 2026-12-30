package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/fleet"
	"github.com/vamsiramakrishnan/aiplex/pkg/hooks"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// fleetDenySummary is a hook summary of one denying result.
func fleetDenySummary(id, typ, phase string, revision uint64, rule string) *usageledger.HookSummary {
	s := &usageledger.HookSummary{Results: []usageledger.HookResult{{ID: id, Type: typ, Phase: phase, Decision: usageledger.HookDeny, PolicyRevision: revision, Rules: []usageledger.HookRuleCount{{ID: rule, Count: 1}}}}}
	s.Summarize()
	return s
}

// seedHookPolicy stores a hook policy with one Model Armor hook, "armor", on
// the given phases, and returns its revision.
func (f *fleetFx) seedHookPolicy(tenant, id string, phases ...string) uint64 {
	f.t.Helper()
	return f.seedHookPolicyMode(tenant, id, "", phases...)
}

// seedHookPolicyMode is seedHookPolicy with the policy in the given mode.
func (f *fleetFx) seedHookPolicyMode(tenant, id, mode string, phases ...string) uint64 {
	f.t.Helper()
	spec, err := json.Marshal(hooks.Policy{ID: id, Mode: mode, Scope: hooks.Scope{Kind: hooks.ScopeTenant}, Hooks: []hooks.Hook{{
		ID: "armor", Type: hooks.TypeSizeLimit, Phases: phases, SizeLimit: &hooks.SizeLimitConfig{MaxChars: 10},
	}}})
	if err != nil {
		f.t.Fatal(err)
	}
	rec, err := f.store.Put(context.Background(), resources.Record{TenantID: tenant, Kind: hooks.Kind, ID: id, Spec: spec}, 0)
	if err != nil {
		f.t.Fatal(err)
	}
	return rec.Revision
}

func namedRolloutBody(id string, rule map[string]any) map[string]any {
	b := rolloutBody(id, "canary", "early")
	b["required_evidence"] = []string{"files", "sign_in", "content_policy"}
	b["content_policy"] = rule
	return b
}

func TestFleetRolloutContentPolicyCreateCheck(t *testing.T) {
	f := newFleetFx(t)
	f.seedAccessPoint("ta", "eng")
	for _, id := range []string{"canary", "early"} {
		f.want(f.do("ta-admin", "PUT", "/rings/"+id, ringBody(id, 100, 1, 0), ""), 200, "")
	}
	revision := f.seedHookPolicy("ta", "dlp", hooks.PhaseRequest)
	rule := func(mod func(map[string]any)) map[string]any {
		m := map[string]any{"hook": "dlp/armor", "policy_revision": revision, "phase": "request", "rule": "sdp_match"}
		if mod != nil {
			mod(m)
		}
		return m
	}
	unknown := func(id string, r map[string]any, reason string) {
		t.Helper()
		res := f.want(f.do("ta-admin", "PUT", "/rollouts/"+id, namedRolloutBody(id, r), ""), 409, "FLEET_CONTENT_POLICY_UNKNOWN")
		if res.details()["reason"] != reason {
			t.Errorf("%s: details %v, want reason %s", id, res.details(), reason)
		}
		if f.rolloutExists("ta", id) {
			t.Errorf("%s: a refused rollout was stored", id)
		}
	}
	unknown("r-nopolicy", rule(func(m map[string]any) { m["hook"] = "missing/armor" }), "policy_not_found")
	unknown("r-revision", rule(func(m map[string]any) { m["policy_revision"] = revision + 1 }), "revision_mismatch")
	unknown("r-nohook", rule(func(m map[string]any) { m["hook"] = "dlp/other" }), "hook_not_found")
	unknown("r-phase", rule(func(m map[string]any) { m["phase"] = "response" }), "phase_not_configured")

	// A policy of another tenant does not count.
	f.seedHookPolicy("tb", "tbonly", hooks.PhaseRequest)
	unknown("r-tenant", rule(func(m map[string]any) { m["hook"] = "tbonly/armor" }), "policy_not_found")

	// Field errors come before the policy lookup.
	bad := f.want(f.do("ta-admin", "PUT", "/rollouts/r-bad", namedRolloutBody("r-bad", rule(func(m map[string]any) { m["phase"] = "stream" })), ""), 400, "INVALID_SPEC")
	if bad.details()["field"] != "content_policy.phase" {
		t.Errorf("details %v", bad.details())
	}

	// A matching rule creates the rollout and the rule is stored and read back.
	f.want(f.do("ta-admin", "PUT", "/rollouts/r-named", namedRolloutBody("r-named", rule(nil)), ""), 200, "")
	got := f.want(f.do("ta-admin", "GET", "/rollouts/r-named", nil, ""), 200, "")
	var stored resources.Record
	var ro fleet.Rollout
	if err := json.Unmarshal(got.body, &stored); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(stored.Spec, &ro); err != nil || ro.ContentPolicy == nil || *ro.ContentPolicy != (fleet.ContentPolicyRule{Hook: "dlp/armor", PolicyRevision: revision, Phase: "request", Rule: "sdp_match"}) {
		t.Fatalf("stored rule: %+v %v", ro.ContentPolicy, err)
	}
	// The rule cannot change once created, even by an update that otherwise works.
	changed := namedRolloutBody("r-named", rule(func(m map[string]any) { m["rule"] = "model_armor_match" }))
	f.want(f.do("ta-admin", "PUT", "/rollouts/r-named", changed, rev(got.revision())), 409, "FLEET_ROLLOUT_IMMUTABLE")

	// A hook policy that fails to read leaves the check unavailable.
	restore := f.variant(func(h *ConnectedHandler) { h.Store = failingListStore{h.Store} })
	f.want(f.do("ta-admin", "PUT", "/rollouts/r-down", namedRolloutBody("r-down", rule(nil)), ""), 503, "FLEET_UNAVAILABLE")
	restore()
	if f.rolloutExists("ta", "r-down") {
		t.Error("an unchecked rollout was stored")
	}
}

func TestFleetRejectsShadowContentPolicy(t *testing.T) {
	f := newFleetFx(t)
	f.seedAccessPoint("ta", "eng")
	for _, id := range []string{"canary", "early"} {
		f.want(f.do("ta-admin", "PUT", "/rings/"+id, ringBody(id, 100, 1, 0), ""), 200, "")
	}
	create := func(id, policy string, revision uint64) fleetResp {
		return f.do("ta-admin", "PUT", "/rollouts/"+id, namedRolloutBody(id, map[string]any{"hook": policy + "/armor", "policy_revision": revision, "phase": "request", "rule": "sdp_match"}), "")
	}

	shadow := f.seedHookPolicyMode("ta", "watch", hooks.ModeShadow, hooks.PhaseRequest)
	res := f.want(create("r-shadow", "watch", shadow), 409, "FLEET_CONTENT_POLICY_UNKNOWN")
	if res.details()["reason"] != "policy_is_shadow" {
		t.Errorf("details %v, want reason policy_is_shadow", res.details())
	}
	if f.rolloutExists("ta", "r-shadow") {
		t.Error("a rollout naming a shadow policy was stored")
	}

	enforce := f.seedHookPolicyMode("ta", "dlp", hooks.ModeEnforce, hooks.PhaseRequest)
	f.want(create("r-enforce", "dlp", enforce), 200, "")
}

type failingListStore struct{ resources.Store }

func (failingListStore) List(context.Context, string, string) ([]resources.Record, error) {
	return nil, fmt.Errorf("store down")
}

func TestFleetNamedRehearsalReceipts(t *testing.T) {
	f := newFleetFx(t)
	f.seedAccessPoint("ta", "eng")
	for _, id := range []string{"canary", "early"} {
		f.want(f.do("ta-admin", "PUT", "/rings/"+id, ringBody(id, 100, 1, 0), ""), 200, "")
	}
	revision := f.seedHookPolicy("ta", "dlp", hooks.PhaseRequest)
	f.want(f.do("ta-admin", "PUT", "/rollouts/r1", namedRolloutBody("r1", map[string]any{"hook": "dlp/armor", "policy_revision": revision, "phase": "request", "rule": "sdp_match"}), ""), 200, "")
	id := f.enroll("ta-admin", 1, "canary")
	code := f.presence(f.want(f.do("ta-device1", "POST", "/receipts", f.filesReceipt("files-0001", fleetDigest("a")), ""), 200, ""))
	f.advance(time.Minute)
	f.want(f.do("ta-dev1", "POST", "/receipts", f.developerReceipt("sign_in", "sign-0001", id, code, signInBody()), ""), 200, "")
	dev1 := f.callers["ta-dev1"].identity.PrincipalID

	llm, managed := usageledger.PlaneLLM, usageledger.SourceManaged
	denied := usageledger.StatusDenied
	f.ledgerRecord("ta", "l1", "req-match", dev1, "eng", llm, managed, denied, fleetDenySummary("dlp/armor", "model_armor", "request", revision, "sdp_match"))
	f.ledgerRecord("ta", "l2", "req-size", dev1, "eng", llm, managed, denied, fleetDenySummary("p/size", "size_limit", "request", revision, "max_chars"))
	f.ledgerRecord("ta", "l3", "req-norev", dev1, "eng", llm, managed, denied, fleetDenySummary("dlp/armor", "model_armor", "request", 0, "sdp_match"))
	f.ledgerRecord("ta", "l4", "req-oldrev", dev1, "eng", llm, managed, denied, fleetDenySummary("dlp/armor", "model_armor", "request", revision+1, "sdp_match"))
	f.ledgerRecord("ta", "l5", "req-omitted", dev1, "eng", llm, managed, denied, nil)

	seq := 0
	receipt := func(request string) (fleet.ReceiptResult, fleetResp) {
		seq++
		f.advance(time.Second)
		r := f.want(f.do("ta-dev1", "POST", "/receipts", f.developerReceipt("content_policy", fmt.Sprintf("cpx-%04d", seq), id, code, map[string]any{"content_policy": map[string]any{"request_id": request, "harness": "codex"}}), ""), http.StatusOK, "")
		return decodeResult(t, r), r
	}
	status := func() fleet.EvidenceStatus {
		t.Helper()
		var rep struct {
			Report fleet.DeviceReport `json:"report"`
		}
		r := f.want(f.do("ta-admin", "GET", "/devices/"+id, nil, ""), 200, "")
		if err := json.Unmarshal(r.body, &rep); err != nil {
			t.Fatal(err)
		}
		for _, s := range rep.Report.Evidence {
			if s.Kind == fleet.EvidenceContentPolicy {
				return s
			}
		}
		t.Fatalf("no content_policy status in %s", r.body)
		return fleet.EvidenceStatus{}
	}

	f.advance(time.Second)
	matchBody := f.developerReceipt("content_policy", "cpx-match", id, code, map[string]any{"content_policy": map[string]any{"request_id": "req-match", "harness": "codex"}})
	res := decodeResult(t, f.want(f.do("ta-dev1", "POST", "/receipts", matchBody, ""), http.StatusOK, ""))
	if res.Outcome != fleet.OutcomeEnforced || res.Reason != "" || res.Claim != fleet.ClaimRuleMatched || res.Hook != "dlp/armor" {
		t.Fatalf("named match: %+v", res)
	}
	// A replay repeats the claim the first answer gave.
	if again := decodeResult(t, f.want(f.do("ta-dev1", "POST", "/receipts", matchBody, ""), http.StatusOK, "")); !again.Replayed || again.Claim != fleet.ClaimRuleMatched || again.Hook != "dlp/armor" {
		t.Fatalf("named match replay: %+v", again)
	}
	if s := status(); s.Claim != fleet.ClaimRuleMatched || s.Hook != "dlp/armor" || s.RecordID != "l1" {
		t.Fatalf("named match status: %+v", s)
	}
	for request, reason := range map[string]string{
		"req-size":    fleet.ReasonUnrelatedDeny,
		"req-norev":   fleet.ReasonPolicyRevisionUnknown,
		"req-oldrev":  fleet.ReasonPolicyRevisionMismatch,
		"req-omitted": fleet.ReasonHookResultMissing,
	} {
		// Each later receipt is a new exchange of the same device; newer
		// evidence replaces older, so read the status after each.
		res, _ := receipt(request)
		if res.Outcome != fleet.OutcomeUnverified || res.Reason != reason {
			t.Errorf("%s: %+v, want unverified %s", request, res, reason)
		}
		if s := status(); s.Claim != "" || s.Hook != "" || s.Reason != reason {
			t.Errorf("%s: status %+v", request, s)
		}
	}
}

func TestFleetGenericRehearsalClaim(t *testing.T) {
	f := newFleetFx(t)
	f.setup("canary", "early")
	id := f.enroll("ta-admin", 1, "canary")
	code := f.presence(f.want(f.do("ta-device1", "POST", "/receipts", f.filesReceipt("files-0001", fleetDigest("a")), ""), 200, ""))
	f.advance(time.Minute)
	f.want(f.do("ta-dev1", "POST", "/receipts", f.developerReceipt("sign_in", "sign-0001", id, code, signInBody()), ""), 200, "")
	dev1 := f.callers["ta-dev1"].identity.PrincipalID
	f.ledgerRecord("ta", "l1", "req-size", dev1, "eng", usageledger.PlaneLLM, usageledger.SourceManaged, usageledger.StatusDenied, fleetDenySummary("p/size", "size_limit", "request", 3, "max_chars"))
	f.ledgerRecord("ta", "l2", "req-synthetic", dev1, "eng", usageledger.PlaneLLM, usageledger.SourceManaged, usageledger.StatusDenied, fleetDenySummary("policy/non_text", "policy", "request", 0, "non_text"))
	send := func(seq int, request string) fleet.ReceiptResult {
		f.advance(time.Second)
		return decodeResult(t, f.want(f.do("ta-dev1", "POST", "/receipts", f.developerReceipt("content_policy", fmt.Sprintf("cpx-%04d", seq), id, code, map[string]any{"content_policy": map[string]any{"request_id": request, "harness": "codex"}}), ""), 200, ""))
	}
	if res := send(1, "req-synthetic"); res.Outcome != fleet.OutcomeUnverified || res.Reason != fleet.ReasonUnrelatedDeny {
		t.Fatalf("synthetic deny: %+v", res)
	}
	if res := send(2, "req-size"); res.Outcome != fleet.OutcomeEnforced {
		t.Fatalf("generic size_limit deny: %+v", res)
	}
	var dev struct {
		Report fleet.DeviceReport `json:"report"`
	}
	if err := json.Unmarshal(f.want(f.do("ta-admin", "GET", "/devices/"+id, nil, ""), 200, "").body, &dev); err != nil {
		t.Fatal(err)
	}
	for _, s := range dev.Report.Evidence {
		if s.Kind == fleet.EvidenceContentPolicy && (s.Claim != fleet.ClaimHookDenied || s.Hook != "p/size") {
			t.Fatalf("generic status: %+v", s)
		}
	}
}

func TestHookPoliciesResolveWithStoredRevision(t *testing.T) {
	f := newFleetFx(t)
	revision := f.seedHookPolicy("ta", "dlp", hooks.PhaseRequest)
	policies, err := f.h.hookPolicies(context.Background(), "ta")
	if err != nil {
		t.Fatal(err)
	}
	resolved := hooks.Resolve(policies, hooks.Target{Plane: hooks.PlaneModels})
	if len(resolved.Hooks) != 1 || resolved.Hooks[0].PolicyRevision != revision || revision == 0 {
		t.Fatalf("%+v revision %d", resolved.Hooks, revision)
	}
}
