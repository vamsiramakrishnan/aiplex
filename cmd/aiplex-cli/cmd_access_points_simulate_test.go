package main

import (
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

const simulationPath = "POST /api/v1/access-points/ide/simulate"

func TestAccessPointSimulationChecksDraftAndPreservesReportOnMismatch(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{simulationPath: `{
        "access_point_id":"ide","model":"flash","strategy":"priority","outcome":"blocked",
        "candidates":[{"surface_ref":"west","native_model":"gemini","operation":"generateContent",
        "breaker":"closed","decision":"blocked","explanation":"Blocked by policy.","reason":"policy_denied",
        "code":"ACCESS_POLICY_DENIED","policy_id":"preview","rule_id":"block","budget_known":false,"budget_ids":[],"price_known":false}],
        "notes":["No quota reserved."]}`})
	draft := "id: preview\nscope: {kind: tenant}\nmode: enforce\ndefault_effect: deny\n"
	run := func(expect string) (string, error) {
		return runSP(t, draft, accessPointsCmd(), "simulate", "ide", "--model", "flash", "--candidate", "-", "--expect", expect)
	}
	out, err := run("blocked")
	if err != nil || !strings.Contains(out, "Blocked by policy. (ACCESS_POLICY_DENIED)") || !strings.Contains(out, "Policy preview · rule block") || !strings.Contains(out, "price unknown · budgets unknown") || !strings.Contains(out, "No quota reserved.") {
		t.Fatalf("human report = %s, %v", out, err)
	}
	var request aiplex.SimulationRequest
	if len(calls) != 1 || json.Unmarshal([]byte(calls[0].body), &request) != nil || request.Candidate == nil || request.Candidate.ID != "preview" || request.Model != "flash" {
		t.Fatalf("requests = %+v", calls)
	}
	output = "json"
	out, err = run("eligible")
	var result aiplex.Simulation
	if err == nil || explain(nil, nil, err).code != exitError || !strings.Contains(err.Error(), "expected eligible, got blocked") || json.Unmarshal([]byte(out), &result) != nil || result.Outcome != "blocked" {
		t.Fatalf("expect mismatch = %s, %v", out, err)
	}
	output = "yaml"
	out, err = run("blocked")
	if err != nil || !strings.Contains(out, "access_point_id: ide") || !strings.Contains(out, "budget_known: false") {
		t.Fatalf("yaml report = %s, %v", out, err)
	}
}

func TestAccessPointSimulationRefusesInvalidInputBeforeRequest(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, nil)
	for _, args := range [][]string{
		{}, {"--model", " "}, {"--model", "flash", "--expect", "allow"}, {"--model", "flash", "--expect="},
		{"--model", "flash", "--expect-baic-version="}, {"--model", "flash", "--expect-baic-version", "base", "--expect", "blocked"},
		{"--model", "flash", "--expect-rule", "p/r"}, {"--model", "flash", "--expect", "eligible", "--expect-rule", "p/r"},
		{"--model", "flash", "--expect", "blocked", "--expect-rule", "p/r/x"}, {"--model", "flash", "--candidate="}, {"--model", "flash", "--candidate", "-"},
	} {
		_, err := runSP(t, "id: one\nid: two\n", accessPointsCmd(), append([]string{"simulate", "ide"}, args...)...)
		if err == nil || explain(nil, nil, err).code != exitUsage {
			t.Errorf("%v = %v", args, err)
		}
	}
	if len(calls) != 0 {
		t.Fatalf("unexpected calls: %v", calls)
	}
}

func TestAccessPointSimulationOutputErrors(t *testing.T) {
	old := output
	t.Cleanup(func() { output = old })
	for _, format := range []string{"json", "yaml", "table"} {
		output = format
		r, w := io.Pipe()
		_ = r.Close()
		err := writeSimulation(w, &aiplex.Simulation{}, nil)
		_ = w.Close()
		if err == nil {
			t.Errorf("unexpected success writing %s to closed pipe", format)
		}
	}
}

func TestAccessPointSimulationExpectsEveryBackendBlockedByRule(t *testing.T) {
	const blocked = `{"surface_ref":"west","native_model":"gemini","operation":"chat",
        "breaker":"closed","decision":"blocked","explanation":"Policy denied","reason":"priority",
        "policy_id":"preview","rule_id":"block","budget_known":false,"budget_ids":[],"price_known":false}`
	east := strings.Replace(blocked, "west", "east", 1)
	for _, tc := range []struct {
		name, candidates string
		succeeds         bool
	}{
		{"both denied", blocked + "," + east, true},
		{"access point denied early", "", false},
		{"another policy", blocked + "," + strings.Replace(east, "preview", "other", 1), false},
		{"another rule", blocked + "," + strings.Replace(east, `"block"`, `"other"`, 1), false},
		{"unrelated block", strings.Replace(blocked, `"policy_id":"preview","rule_id":"block",`, "", 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []spCall
			spServer(t, &calls, map[string]string{simulationPath: `{
                "access_point_id":"ide","model":"flash","strategy":"priority","outcome":"blocked",
                "candidates":[` + tc.candidates + `],"notes":["No quota reserved."]}`})
			output = "json"
			out, err := runSP(t, "", accessPointsCmd(), "simulate", "ide", "--model", "flash", "--expect", "blocked", "--expect-rule", "preview/block")
			if (err == nil) != tc.succeeds || (err != nil && explain(nil, nil, err).code != exitError) || !json.Valid([]byte(out)) {
				t.Fatalf("gate = %s, %v", out, err)
			}
		})
	}
}

func TestAccessPointSimulationRequiresExplicitBAICVersionEvidence(t *testing.T) {
	const west = `{"surface_ref":"west","native_model":"base-medium","operation":"businessaicode.generateContent",
		"breaker":"closed","decision":"eligible","explanation":"Eligible","reason":"priority",
		"budget_known":true,"budget_ids":[],"price_known":false,"verified_baic_version":"base"}`
	east := strings.Replace(west, "west", "east", 1)
	for _, tc := range []struct {
		name, candidates string
		succeeds         bool
	}{
		{"verified", west, true},
		{"old server", strings.Replace(west, `,"verified_baic_version":"base"`, "", 1), false},
		{"wrong pin", strings.Replace(west, `"base"`, `"other"`, 1), false},
		{"blocked fallback", west + "," + strings.Replace(strings.Replace(east, `,"verified_baic_version":"base"`, "", 1), "eligible", "blocked", 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []spCall
			spServer(t, &calls, map[string]string{simulationPath: `{
				"access_point_id":"ide","model":"flash","strategy":"priority","outcome":"eligible",
				"candidates":[` + tc.candidates + `],"notes":["No quota reserved."]}`})
			out, err := runSP(t, "", accessPointsCmd(), "simulate", "ide", "--model", "flash", "--expect-baic-version", "base")
			if (err == nil) != tc.succeeds || (err != nil && explain(nil, nil, err).code != exitError) || (tc.succeeds && !strings.Contains(out, "modelVersion base matches both generation bindings")) {
				t.Fatalf("preflight = %s, %v", out, err)
			}
			var req aiplex.SimulationRequest
			if len(calls) != 1 || json.Unmarshal([]byte(calls[0].body), &req) != nil || req.Model != "flash" || req.ExpectedBAICVersion != "base" {
				t.Fatalf("requests = %+v", calls)
			}
		})
	}
}
