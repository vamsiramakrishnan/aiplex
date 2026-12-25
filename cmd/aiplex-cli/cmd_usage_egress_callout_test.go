package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestUsageCLIEgressCalloutSourceFilterHelpAndRendering(t *testing.T) {
	recordsCmd, _, err := newTestRootCmd(t).Find([]string{"usage", "records"})
	if err != nil {
		t.Fatal(err)
	}
	srcFlag := recordsCmd.Flags().Lookup("source")
	if srcFlag == nil || !strings.Contains(srcFlag.Usage, "egress_callout") {
		t.Fatalf("--source help %v does not document egress_callout", srcFlag)
	}

	var queries []url.Values
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		queries = append(queries, r.URL.Query())
		switch r.URL.Path {
		case "/api/v1/usage/records":
			_, _ = w.Write([]byte(`{"records":[{"id":"ul_ec1","tenant_id":"t","started_at":"2026-11-09T10:00:00Z","finished_at":"2026-11-09T10:00:01Z","latency_ms":12,"plane":"llmplex","model_id":"gemini-2.5-flash","status":"ok","source":"egress_callout","requests":1,"usage":{"input_tokens":10,"output_tokens":5},"cost":{"basis":"settled","currency":"USD","amount":"150","scale":6}}]}`))
		case "/api/v1/usage/summary":
			_, _ = w.Write([]byte(`{"group_by":["model_id","source"],"source_split":true,"groups":[{"key":{"model_id":"gemini-2.5-flash","source":"egress_callout"},"records":1,"requests":1,"errors":0,"denied":0,"unknown_status":0,"tokens":{"input_tokens":10,"output_tokens":5},"tokens_unknown":{},"unknown_usage_records":0,"cost":[{"currency":"USD","basis":"settled","amount":"150","scale":6,"records":1}],"unknown_cost_records":0}],"records_scanned":1,"truncated":false}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	// Invalid --source is rejected before contacting the server.
	if _, err := runUsage(t, server, "table", "records", "--source", "guess"); err == nil || !strings.Contains(err.Error(), "egress_callout") || calls != 0 {
		t.Fatalf("expected invalid --source refusal before request, err=%v calls=%d", err, calls)
	}

	// Valid --source egress_callout on `usage records` renders SOURCE column with egress_callout.
	out, err := runUsage(t, server, "table", "records", "--source", "egress_callout")
	if err != nil {
		t.Fatal(err)
	}
	if len(queries) != 1 || queries[0].Get("source") != "egress_callout" {
		t.Fatalf("records query = %v", queries)
	}
	if !strings.Contains(out, "SOURCE") || !strings.Contains(out, "egress_callout") {
		t.Fatalf("records table missing SOURCE/egress_callout:\n%s", out)
	}

	// Valid --source egress_callout on `usage summary`.
	sumOut, err := runUsage(t, server, "table", "summary", "--source", "egress_callout", "--by", "model")
	if err != nil {
		t.Fatal(err)
	}
	if len(queries) != 2 || queries[1].Get("source") != "egress_callout" {
		t.Fatalf("summary query = %v", queries)
	}
	if !strings.Contains(sumOut, "egress_callout") {
		t.Fatalf("summary table missing egress_callout:\n%s", sumOut)
	}
}
