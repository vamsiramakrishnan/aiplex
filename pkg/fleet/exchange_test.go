package fleet

import (
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func rec(id string, mod func(*usageledger.Record)) usageledger.Record {
	r := usageledger.Record{ID: id, TenantID: "t", StartedAt: t0, Plane: usageledger.PlaneLLM, Source: usageledger.SourceManaged,
		PrincipalID: "p", RequestID: "req", AccessPointID: "eng", Status: usageledger.StatusOK}
	if mod != nil {
		mod(&r)
	}
	return r
}

func TestClassifyExchange(t *testing.T) {
	deny := &usageledger.HookSummary{Decision: usageledger.HookDeny, Results: []usageledger.HookResult{{ID: "p/h", Type: "http", Phase: "request", Decision: usageledger.HookDeny}}}
	cases := []struct {
		name    string
		kind    EvidenceKind
		records []usageledger.Record
		outcome string
		reason  string
		id      string
	}{
		{"none", EvidenceInference, nil, OutcomeUnverified, ReasonExchangeNotFound, ""},
		{"inference ok", EvidenceInference, []usageledger.Record{rec("a", nil)}, OutcomeVerified, "", "a"},
		{"first match wins", EvidenceInference, []usageledger.Record{rec("a", nil), rec("b", nil)}, OutcomeVerified, "", "a"},
		{"ok after failed", EvidenceInference, []usageledger.Record{rec("a", func(r *usageledger.Record) { r.Status = usageledger.StatusError }), rec("b", nil)}, OutcomeVerified, "", "b"},
		{"inference denied", EvidenceInference, []usageledger.Record{rec("a", func(r *usageledger.Record) { r.Status = usageledger.StatusDenied })}, OutcomeUnverified, ReasonExchangeNotCompleted, "a"},
		{"reported only", EvidenceInference, []usageledger.Record{rec("a", func(r *usageledger.Record) { r.Source = usageledger.SourceReported })}, OutcomeUnverified, ReasonExchangeNotManaged, "a"},
		{"mcp plane", EvidenceInference, []usageledger.Record{rec("a", func(r *usageledger.Record) { r.Plane = usageledger.PlaneMCP })}, OutcomeUnverified, ReasonWrongPlane, "a"},
		{"other access point", EvidenceInference, []usageledger.Record{rec("a", func(r *usageledger.Record) { r.AccessPointID = "other" })}, OutcomeUnverified, ReasonWrongAccessPoint, "a"},
		{"managed beats reported", EvidenceInference, []usageledger.Record{rec("r", func(r *usageledger.Record) { r.Source = usageledger.SourceReported }), rec("a", nil)}, OutcomeVerified, "", "a"},
		{"wrong ap beats wrong plane", EvidenceInference, []usageledger.Record{rec("m", func(r *usageledger.Record) { r.Plane = usageledger.PlaneMCP }), rec("o", func(r *usageledger.Record) { r.AccessPointID = "x" })}, OutcomeUnverified, ReasonWrongAccessPoint, "o"},
		{"other principal ignored", EvidenceInference, []usageledger.Record{rec("a", func(r *usageledger.Record) { r.PrincipalID = "q" })}, OutcomeUnverified, ReasonExchangeNotFound, ""},
		{"other tenant ignored", EvidenceInference, []usageledger.Record{rec("a", func(r *usageledger.Record) { r.TenantID = "u" })}, OutcomeUnverified, ReasonExchangeNotFound, ""},
		{"other request ignored", EvidenceInference, []usageledger.Record{rec("a", func(r *usageledger.Record) { r.RequestID = "zzz" })}, OutcomeUnverified, ReasonExchangeNotFound, ""},
		{"policy enforced", EvidenceContentPolicy, []usageledger.Record{rec("a", func(r *usageledger.Record) { r.Hooks = deny; r.Status = usageledger.StatusDenied })}, OutcomeEnforced, "", "a"},
		{"policy ok not enforced", EvidenceContentPolicy, []usageledger.Record{rec("a", nil)}, OutcomeNotEnforced, ReasonPolicyNotEnforced, "a"},
		{"policy error", EvidenceContentPolicy, []usageledger.Record{rec("a", func(r *usageledger.Record) { r.Status = usageledger.StatusError })}, OutcomeUnverified, ReasonExchangeNotCompleted, "a"},
		{"policy other ap with deny", EvidenceContentPolicy, []usageledger.Record{rec("a", func(r *usageledger.Record) { r.Hooks = deny; r.AccessPointID = "x" })}, OutcomeUnverified, ReasonWrongAccessPoint, "a"},
		{"policy mcp", EvidenceContentPolicy, []usageledger.Record{rec("a", func(r *usageledger.Record) { r.Plane = usageledger.PlaneMCP })}, OutcomeUnverified, ReasonWrongPlane, "a"},
		{"policy reported", EvidenceContentPolicy, []usageledger.Record{rec("a", func(r *usageledger.Record) { r.Source = usageledger.SourceReported })}, OutcomeUnverified, ReasonExchangeNotManaged, "a"},
		{"policy none", EvidenceContentPolicy, nil, OutcomeUnverified, ReasonExchangeNotFound, ""},
		{"bad kind", EvidenceFiles, []usageledger.Record{rec("a", nil)}, OutcomeUnverified, ReasonExchangeNotFound, ""},
	}
	for _, c := range cases {
		v := ClassifyExchange(c.kind, "t", "eng", "p", "req", nil, c.records)
		if v.Outcome != c.outcome || v.Reason != c.reason || v.RecordID != c.id {
			t.Errorf("%s: %+v", c.name, v)
		}
		if c.id != "" && !v.StartedAt.Equal(t0) {
			t.Errorf("%s: StartedAt %v", c.name, v.StartedAt)
		}
		if c.id == "" && !v.StartedAt.IsZero() {
			t.Errorf("%s: StartedAt must be zero", c.name)
		}
	}
	if v := ClassifyExchange(EvidenceInference, "t", "eng", "p", "req", nil, []usageledger.Record{rec("a", nil)}); v.AccessPoint != "eng" {
		t.Errorf("access point %q", v.AccessPoint)
	}
}

func hookRec(id string, status string, results ...usageledger.HookResult) usageledger.Record {
	return rec(id, func(r *usageledger.Record) {
		r.Status = status
		s := &usageledger.HookSummary{Results: results}
		s.Summarize()
		r.Hooks = s
	})
}

func hres(id, typ, phase, decision string, revision uint64, rules ...string) usageledger.HookResult {
	res := usageledger.HookResult{ID: id, Type: typ, Phase: phase, Decision: decision, PolicyRevision: revision}
	for _, r := range rules {
		res.Rules = append(res.Rules, usageledger.HookRuleCount{ID: r, Count: 1})
	}
	return res
}

func TestClassifyContentPolicyRehearsal(t *testing.T) {
	const denied, ok = usageledger.StatusDenied, usageledger.StatusOK
	dlp := &ContentPolicyRule{Hook: "dlp/armor", PolicyRevision: 7, Phase: "request", Rule: "sdp_match"}
	dlpResp := &ContentPolicyRule{Hook: "dlp/armor", PolicyRevision: 7, Phase: "response", Rule: "sdp_match"}
	deny, allow := usageledger.HookDeny, usageledger.HookAllow
	cases := []struct {
		name    string
		rule    *ContentPolicyRule
		records []usageledger.Record
		outcome string
		reason  string
		claim   string
		hook    string
	}{
		{"generic size_limit deny", nil, []usageledger.Record{hookRec("a", denied, hres("p/size", "size_limit", "request", deny, 3, "max_chars"))}, OutcomeEnforced, "", ClaimHookDenied, "p/size"},
		{"generic policy deny", nil, []usageledger.Record{hookRec("a", denied, hres("policy/non_text", "policy", "request", deny, 0, "non_text"))}, OutcomeUnverified, ReasonUnrelatedDeny, "", ""},
		{"generic policy deny then hook deny", nil, []usageledger.Record{hookRec("a", denied, hres("policy/non_text", "policy", "request", deny, 0), hres("p/h", "http", "request", deny, 1))}, OutcomeEnforced, "", ClaimHookDenied, "p/h"},
		{"generic allow", nil, []usageledger.Record{hookRec("a", ok, hres("p/h", "http", "request", allow, 1))}, OutcomeNotEnforced, ReasonPolicyNotEnforced, "", ""},
		{"generic no hooks failed", nil, []usageledger.Record{rec("a", func(r *usageledger.Record) { r.Status = usageledger.StatusError })}, OutcomeUnverified, ReasonExchangeNotCompleted, "", ""},
		{"named sdp_match deny", dlp, []usageledger.Record{hookRec("a", denied, hres("dlp/armor", "model_armor", "request", deny, 7, "sdp_match"))}, OutcomeEnforced, "", ClaimRuleMatched, "dlp/armor"},
		{"named size_limit deny", dlp, []usageledger.Record{hookRec("a", denied, hres("p/size", "size_limit", "request", deny, 7, "max_chars"))}, OutcomeUnverified, ReasonUnrelatedDeny, "", ""},
		{"named size deny beside allow", dlp, []usageledger.Record{hookRec("a", denied, hres("dlp/armor", "model_armor", "request", allow, 7, "sdp_no_match"), hres("p/size", "size_limit", "request", deny, 2, "max_chars"))}, OutcomeUnverified, ReasonUnrelatedDeny, "", ""},
		{"named model_armor_match", dlp, []usageledger.Record{hookRec("a", denied, hres("dlp/armor", "model_armor", "request", deny, 7, "model_armor_match"))}, OutcomeUnverified, ReasonUnrelatedDeny, "", ""},
		{"named sdp_no_match allow", dlp, []usageledger.Record{hookRec("a", ok, hres("dlp/armor", "model_armor", "request", allow, 7, "sdp_no_match"))}, OutcomeNotEnforced, ReasonPolicyNotEnforced, "", ""},
		{"named allow but not completed", dlp, []usageledger.Record{hookRec("a", usageledger.StatusError, hres("dlp/armor", "model_armor", "request", allow, 7, "sdp_no_match"))}, OutcomeUnverified, ReasonExchangeNotCompleted, "", ""},
		{"named allow with other deny", dlp, []usageledger.Record{hookRec("a", denied, hres("dlp/armor", "model_armor", "request", allow, 7), hres("p/size", "size_limit", "request", deny, 2, "max_chars"))}, OutcomeUnverified, ReasonUnrelatedDeny, "", ""},
		{"named revision unknown", dlp, []usageledger.Record{hookRec("a", denied, hres("dlp/armor", "model_armor", "request", deny, 0, "sdp_match"))}, OutcomeUnverified, ReasonPolicyRevisionUnknown, "", ""},
		{"named revision unknown on allow", dlp, []usageledger.Record{hookRec("a", ok, hres("dlp/armor", "model_armor", "request", allow, 0, "sdp_no_match"))}, OutcomeUnverified, ReasonPolicyRevisionUnknown, "", ""},
		{"named revision mismatch", dlp, []usageledger.Record{hookRec("a", denied, hres("dlp/armor", "model_armor", "request", deny, 8, "sdp_match"))}, OutcomeUnverified, ReasonPolicyRevisionMismatch, "", ""},
		{"named revision mismatch on allow", dlp, []usageledger.Record{hookRec("a", ok, hres("dlp/armor", "model_armor", "request", allow, 6))}, OutcomeUnverified, ReasonPolicyRevisionMismatch, "", ""},
		{"request rule denied on response", dlp, []usageledger.Record{hookRec("a", denied, hres("dlp/armor", "model_armor", "response", deny, 7, "sdp_match"))}, OutcomeUnverified, ReasonUnrelatedDeny, "", ""},
		{"request rule, allowed on request, denied on response", dlp, []usageledger.Record{hookRec("a", denied, hres("dlp/armor", "model_armor", "request", allow, 7), hres("dlp/armor", "model_armor", "response", deny, 7, "sdp_match"))}, OutcomeUnverified, ReasonUnrelatedDeny, "", ""},
		{"request rule, only response result", dlp, []usageledger.Record{hookRec("a", ok, hres("dlp/armor", "model_armor", "response", allow, 7))}, OutcomeUnverified, ReasonHookResultMissing, "", ""},
		{"omitted result", dlp, []usageledger.Record{hookRec("a", denied)}, OutcomeUnverified, ReasonHookResultMissing, "", ""},
		{"nil hooks", dlp, []usageledger.Record{rec("a", nil)}, OutcomeUnverified, ReasonHookResultMissing, "", ""},
		{"other hook allowed", dlp, []usageledger.Record{hookRec("a", ok, hres("p/other", "redact", "request", allow, 7))}, OutcomeUnverified, ReasonHookResultMissing, "", ""},
		{"error result", dlp, []usageledger.Record{hookRec("a", usageledger.StatusError, hres("dlp/armor", "model_armor", "request", usageledger.HookError, 7))}, OutcomeUnverified, ReasonHookNotDecided, "", ""},
		{"skipped result", dlp, []usageledger.Record{hookRec("a", ok, hres("dlp/armor", "model_armor", "request", usageledger.HookSkipped, 7, "uninspectable"))}, OutcomeUnverified, ReasonHookNotDecided, "", ""},
		{"response one attempt", dlpResp, []usageledger.Record{hookRec("a", denied, hres("dlp/armor", "model_armor", "response", deny, 7, "sdp_match"))}, OutcomeEnforced, "", ClaimRuleMatched, "dlp/armor"},
		{"response one recorded attempt", dlpResp, []usageledger.Record{func() usageledger.Record {
			r := hookRec("a", denied, hres("dlp/armor", "model_armor", "response", deny, 7, "sdp_match"))
			r.Attempts = []usageledger.Attempt{{Outcome: "refused"}}
			return r
		}()}, OutcomeEnforced, "", ClaimRuleMatched, "dlp/armor"},
		{"response two attempts", dlpResp, []usageledger.Record{func() usageledger.Record {
			r := hookRec("a", denied, hres("dlp/armor", "model_armor", "response", deny, 7, "sdp_match"))
			r.Attempts = []usageledger.Attempt{{Outcome: "upstream_error"}, {Outcome: "refused"}}
			return r
		}()}, OutcomeUnverified, ReasonMultipleAttempts, "", ""},
		{"request phase two attempts is fine", dlp, []usageledger.Record{func() usageledger.Record {
			r := hookRec("a", denied, hres("dlp/armor", "model_armor", "request", deny, 7, "sdp_match"))
			r.Attempts = []usageledger.Attempt{{Outcome: "refused"}, {Outcome: "refused"}}
			return r
		}()}, OutcomeEnforced, "", ClaimRuleMatched, "dlp/armor"},
		{"fields split across results", dlp, []usageledger.Record{hookRec("a", denied,
			hres("dlp/armor", "model_armor", "request", allow, 7, "sdp_no_match"),
			hres("dlp/armor", "model_armor", "response", deny, 7, "sdp_match"),
			hres("p/other", "http", "request", deny, 7, "sdp_match"),
			hres("dlp/armor", "model_armor", "request", deny, 7, "model_armor_match"))}, OutcomeUnverified, ReasonUnrelatedDeny, "", ""},
		{"rule with zero count", dlp, []usageledger.Record{hookRec("a", denied, usageledger.HookResult{ID: "dlp/armor", Type: "model_armor", Phase: "request", Decision: deny, PolicyRevision: 7, Rules: []usageledger.HookRuleCount{{ID: "sdp_match", Count: 0}}})}, OutcomeUnverified, ReasonUnrelatedDeny, "", ""},
		{"two managed records generic", nil, []usageledger.Record{hookRec("a", denied, hres("p/h", "http", "request", deny, 1)), hookRec("b", denied, hres("p/h", "http", "request", deny, 1))}, OutcomeUnverified, ReasonExchangeAmbiguous, "", ""},
		{"two managed records named", dlp, []usageledger.Record{hookRec("a", denied, hres("dlp/armor", "model_armor", "request", deny, 7, "sdp_match")), hookRec("b", ok)}, OutcomeUnverified, ReasonExchangeAmbiguous, "", ""},
		{"other principal record is not ambiguity", dlp, []usageledger.Record{hookRec("a", denied, hres("dlp/armor", "model_armor", "request", deny, 7, "sdp_match")), rec("b", func(r *usageledger.Record) { r.PrincipalID = "q" })}, OutcomeEnforced, "", ClaimRuleMatched, "dlp/armor"},
	}
	for _, c := range cases {
		v := ClassifyExchange(EvidenceContentPolicy, "t", "eng", "p", "req", c.rule, c.records)
		if v.Outcome != c.outcome || v.Reason != c.reason || v.Claim != c.claim || v.Hook != c.hook {
			t.Errorf("%s: %+v", c.name, v)
		}
	}
}

func TestClassifyContentPolicyIgnoresTruncatedResults(t *testing.T) {
	dlp := &ContentPolicyRule{Hook: "dlp/armor", PolicyRevision: 7, Phase: "request", Rule: "sdp_match"}
	var results []usageledger.HookResult
	for i := 0; i < usageledger.MaxHookResults; i++ {
		results = append(results, hres("p/h", "http", "request", usageledger.HookAllow, 1))
	}
	v := ClassifyExchange(EvidenceContentPolicy, "t", "eng", "p", "req", dlp, []usageledger.Record{hookRec("a", usageledger.StatusDenied, results...)})
	if v.Outcome != OutcomeUnverified || v.Reason != ReasonHookResultMissing {
		t.Fatalf("%+v", v)
	}
}

func TestGenericRehearsalAttributesResponseDenial(t *testing.T) {
	responseDeny := hres("dlp/armor", "model_armor", "response", usageledger.HookDeny, 7, "sdp_match")
	requestDeny := hres("p/size", "size_limit", "request", usageledger.HookDeny, 3, "max_chars")
	yes, no := true, false
	one := []usageledger.Attempt{{Outcome: "refused"}}
	fallbackOK := []usageledger.Attempt{{Outcome: "upstream_error"}, {Outcome: "ok"}}
	fallbackRefused := []usageledger.Attempt{{Outcome: "upstream_error"}, {Outcome: "refused"}}
	responseOnly := []usageledger.HookResult{responseDeny}
	for _, tc := range []struct {
		name     string
		attempts []usageledger.Attempt
		withheld *bool
		status   string
		results  []usageledger.HookResult
		wantHook string
	}{
		{"single denied response", one, &yes, usageledger.StatusDenied, responseOnly, "dlp/armor"},
		{"successful fallback", fallbackOK, &no, usageledger.StatusOK, responseOnly, ""},
		{"withheld fallback without hook attribution", fallbackRefused, &yes, usageledger.StatusDenied, responseOnly, ""},
		{"historical fallback", fallbackOK, nil, usageledger.StatusOK, responseOnly, ""},
		{"request denial after discarded response", fallbackRefused, &no, usageledger.StatusDenied, []usageledger.HookResult{responseDeny, requestDeny}, "p/size"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := hookRec("a", tc.status, tc.results...)
			record.Attempts = tc.attempts
			record.Hooks.ResponseWithheld = tc.withheld
			got := ClassifyExchange(EvidenceContentPolicy, "t", "eng", "p", "req", nil, []usageledger.Record{record})
			if tc.wantHook == "" {
				if got.Outcome != OutcomeUnverified || got.Reason != ReasonMultipleAttempts || got.Claim != "" || got.Hook != "" {
					t.Fatalf("ambiguous response denial: %+v", got)
				}
			} else if got.Outcome != OutcomeEnforced || got.Claim != ClaimHookDenied || got.Hook != tc.wantHook {
				t.Fatalf("want denial attributed to %s, got %+v", tc.wantHook, got)
			}
		})
	}
}

func TestPartialDeliveryDenyIsNotEnforced(t *testing.T) {
	named := &ContentPolicyRule{Hook: "dlp/armor", PolicyRevision: 7, Phase: "response", Rule: "sdp_match"}
	for name, rule := range map[string]*ContentPolicyRule{"generic": nil, "named": named} {
		for _, partial := range []bool{true, false} {
			rules := []string{"sdp_match"}
			if partial {
				rules = append(rules, usageledger.HookRulePartialDelivery)
			}
			record := hookRec("a", usageledger.StatusDenied, hres("dlp/armor", "redact", "response", usageledger.HookDeny, 7, rules...))
			record.Attempts = []usageledger.Attempt{{Outcome: "refused"}}
			got := ClassifyExchange(EvidenceContentPolicy, "t", "eng", "p", "req", rule, []usageledger.Record{record})
			if !partial {
				if got.Outcome != OutcomeEnforced {
					t.Errorf("%s without the rule: %+v", name, got)
				}
			} else if got.Outcome != OutcomeUnverified || got.Reason != ReasonPartialDelivery || got.Claim != "" || got.Hook != "" {
				t.Errorf("%s partial delivery: %+v", name, got)
			}
		}
	}
}

func TestShadowResultsNeverEnforced(t *testing.T) {
	named := &ContentPolicyRule{Hook: "dlp/armor", PolicyRevision: 7, Phase: "request", Rule: "sdp_match"}
	// What a shadow hook records, and a deny it never records but must not count.
	written := hres("dlp/armor", "model_armor", "request", usageledger.HookAllow, 7, "would_deny", "sdp_match")
	adversarial := hres("dlp/armor", "model_armor", "request", usageledger.HookDeny, 7, "sdp_match")
	classify := func(rule *ContentPolicyRule, status string, res usageledger.HookResult) ExchangeVerdict {
		return ClassifyExchange(EvidenceContentPolicy, "t", "eng", "p", "req", rule, []usageledger.Record{hookRec("a", status, res)})
	}
	for name, res := range map[string]usageledger.HookResult{"as written": written, "adversarial deny": adversarial} {
		res.Shadow = true
		for _, status := range []string{usageledger.StatusOK, usageledger.StatusDenied} {
			wantOutcome, wantReason := OutcomeNotEnforced, ReasonPolicyNotEnforced
			if status == usageledger.StatusDenied {
				wantOutcome, wantReason = OutcomeUnverified, ReasonExchangeNotCompleted
			}
			if got := classify(nil, status, res); got.Outcome != wantOutcome || got.Reason != wantReason || got.Claim != "" || got.Hook != "" {
				t.Errorf("%s generic %s: %+v", name, status, got)
			}
			if got := classify(named, status, res); got.Outcome != OutcomeUnverified || got.Reason != ReasonHookResultMissing || got.Claim != "" || got.Hook != "" {
				t.Errorf("%s named %s: %+v", name, status, got)
			}
		}
	}
	for _, rule := range []*ContentPolicyRule{nil, named} {
		if got := classify(rule, usageledger.StatusDenied, adversarial); got.Outcome != OutcomeEnforced {
			t.Errorf("enforcing result (named %v): %+v", rule != nil, got)
		}
	}
}
