package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestEgressEvaluateFlagsFileDenyAndValidation(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"POST /api/v1/egress/evaluate": `{"decision":"allow","reservation_id":"res-1","observed_provider":"openai","observed_model":"gpt-4o","budget_ids":["team-usd"],"hook_decision":"allow"}`,
	})

	out, err := runSP(t, "", egressCmd(), "evaluate",
		"--proxy-id", "swp-1",
		"--host", "api.openai.com",
		"--path", "/v1/chat/completions",
		"--method", "POST",
		"--wire-format", "openai",
		"--model", "gpt-4o",
	)
	if err != nil {
		t.Fatalf("egress evaluate: %v\n%s", err, out)
	}
	if len(calls) != 1 || !strings.Contains(calls[0].body, `"proxy_id":"swp-1"`) || !strings.Contains(calls[0].body, `"wire_format":"openai"`) {
		t.Fatalf("unexpected request: %+v", calls)
	}
	for _, want := range []string{"Decision:         allow", "Reservation ID:   res-1", "openai / gpt-4o", "team-usd"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}

	// -o json prints full response object.
	output = "json"
	jout, err := runSP(t, `{"proxy_id":"swp-1","destination_host":"api.openai.com","destination_path":"/v1/chat/completions","method":"POST","wire_format":"openai"}`, egressCmd(), "evaluate", "-f", "-")
	if err != nil {
		t.Fatalf("egress evaluate -f -o json: %v\n%s", err, jout)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(jout), &got); err != nil || got["decision"] != "allow" || got["reservation_id"] != "res-1" {
		t.Fatalf("json output invalid: %v\n%s", err, jout)
	}

	// Bad inputs and forbidden caller-supplied tenant_id fail with exit 2 before network.
	calls = nil
	output = "table"
	for _, tc := range []struct {
		stdin string
		args  []string
	}{
		{"", []string{"evaluate", "--proxy-id", "swp-1"}},
		{`{"tenant_id":"spoof","proxy_id":"swp-1","destination_host":"api.openai.com","destination_path":"/v1/chat/completions","method":"POST","wire_format":"openai"}`, []string{"evaluate", "-f", "-"}},
		{`{"proxy_id":"swp-1","destination_host":"api.openai.com","destination_path":"/v1/chat/completions","method":"POST","wire_format":"openai"}`, []string{"evaluate", "-f", "-", "--proxy-id", "other"}},
	} {
		cmd := egressCmd()
		if _, err := runSP(t, tc.stdin, cmd, tc.args...); codeOf(cmd, err) != exitUsage {
			t.Errorf("%v: want exitUsage, got %v (code %d)", tc.args, err, codeOf(cmd, err))
		}
	}
	if len(calls) != 0 {
		t.Fatalf("invalid evaluate inputs reached API: %+v", calls)
	}
}

func TestEgressSettlePreservesUnknownVsExplicitZeroTokens(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"POST /api/v1/egress/settle": `{"settled":true,"ledger_record_id":"ulr-9","hook_decision":"allow","unknown_exposure":true}`,
	})

	// Omitted token flags must NOT invent 0 counters; only --input-tokens 0 is sent.
	out, err := runSP(t, "", egressCmd(), "settle", "--reservation-id", "res-1", "--status", "200", "--input-tokens", "0")
	if err != nil {
		t.Fatalf("egress settle: %v\n%s", err, out)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(calls[0].body), &body); err != nil {
		t.Fatal(err)
	}
	usage, ok := body["observed_usage"].(map[string]any)
	if !ok {
		t.Fatalf("missing observed_usage in %s", calls[0].body)
	}
	if v, exists := usage["input_tokens"]; !exists || v != float64(0) {
		t.Fatalf("explicit --input-tokens 0 must send 0: %+v", usage)
	}
	for _, omitted := range []string{"output_tokens", "cached_tokens", "cache_write_tokens", "thought_tokens", "total_tokens"} {
		if _, exists := usage[omitted]; exists {
			t.Errorf("omitted flag %s was sent as zero/value: %+v", omitted, usage)
		}
	}
	for _, want := range []string{"Settled:          true", "Ledger record:    ulr-9", "Unknown exposure: true"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}

	// Aborted with --usage-unknown omits all token counters.
	calls = nil
	if _, err := runSP(t, "", egressCmd(), "settle", "--reservation-id", "res-2", "--aborted", "--usage-unknown"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(calls[0].body, "input_tokens") || !strings.Contains(calls[0].body, `"usage_unknown":true`) {
		t.Fatalf("unexpected aborted settle body: %s", calls[0].body)
	}

	// Invalid settle request fails before network.
	calls = nil
	cmd := egressCmd()
	if _, err := runSP(t, "", cmd, "settle", "--reservation-id", "res-1", "--status", "999"); codeOf(cmd, err) != exitUsage {
		t.Fatalf("invalid status must exit 2: %v", err)
	}
	if len(calls) != 0 {
		t.Fatalf("invalid settle reached API: %+v", calls)
	}
}
