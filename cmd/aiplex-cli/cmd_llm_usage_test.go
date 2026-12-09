package main

import (
	"strings"
	"testing"
)

// An empty page that still carries next_cursor is not "no records".
func TestLLMUsageEmptyPageWithCursor(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{"GET /api/v1/usage/records": `{"records":[],"next_cursor":"abc123"}`})
	out, err := captureStdout(t, func() error { _, e := runSP(t, "", llmUsageCmd()); return e })
	if err != nil {
		t.Fatal(out, err)
	}
	if strings.Contains(out, "No model usage records match") {
		t.Errorf("empty page with cursor reported as no match:\n%s", out)
	}
	if !strings.Contains(out, "--cursor abc123") {
		t.Errorf("missing continuation hint:\n%s", out)
	}
	calls = nil
	out, err = captureStdout(t, func() error {
		_, e := runSP(t, "", llmUsageCmd(), "--model", "gpt-x", "--since", "24h", "--limit", "5", "--cursor", "prev")
		return e
	})
	if err != nil {
		t.Fatal(out, err)
	}
	for _, want := range []string{"--model gpt-x", "--since 24h", "--limit 5", "--cursor abc123"} {
		if !strings.Contains(out, want) {
			t.Errorf("hint lacks %q:\n%s", want, out)
		}
	}
	if len(calls) != 1 || !strings.Contains(calls[0].query, "cursor=prev") || !strings.Contains(calls[0].query, "limit=5") {
		t.Errorf("--cursor did not reach the request: %+v", calls)
	}
	output = "json"
	out, err = captureStdout(t, func() error { _, e := runSP(t, "", llmUsageCmd()); return e })
	if err != nil || !strings.Contains(out, "abc123") {
		t.Errorf("json output lost next_cursor: %s (err %v)", out, err)
	}
}

func TestLLMUsageEmptyPageNoCursor(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{"GET /api/v1/usage/records": `{"records":[]}`})
	out, err := captureStdout(t, func() error { _, e := runSP(t, "", llmUsageCmd()); return e })
	if err != nil || !strings.Contains(out, "No model usage records match") {
		t.Fatal(out, err)
	}
}

func TestLLMRoutesPrintsExactBudgetThresholdsAsReportingWarningOnly(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/llm/routes": `[
			{
				"model_id": "gpt-exact",
				"backends": [{"provider": "openai", "model_id": "gpt-4o", "weight": 100, "enabled": true}],
				"budget": {
					"max_daily_cost": {"basis": "reported", "currency": "USD", "amount": "12500", "scale": 6},
					"max_monthly_cost": {"basis": "unknown"},
					"max_daily_tokens": 50000
				}
			},
			{
				"model_id": "gpt-legacy-float",
				"backends": [{"provider": "openai", "model_id": "gpt-4o-mini", "weight": 100, "enabled": true}],
				"budget": {
					"max_daily_cost_usd": 0.0045
				}
			}
		]`,
	})
	out, err := runSP(t, "", llmRoutesCmd())
	if err != nil {
		t.Fatalf("llm routes: %v\n%s", err, out)
	}
	for _, want := range []string{
		"USD 0.012500/day",
		"unknown/month",
		"50000 tokens/day",
		"reporting threshold (warning only)",
		"USD 0.0045/day",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "$0.00") || strings.Contains(out, "$0.01") {
		t.Errorf("route thresholds must not round to cents:\n%s", out)
	}
}
