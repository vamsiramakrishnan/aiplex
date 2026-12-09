package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func runMarketplace(t *testing.T, server *httptest.Server, format string, args ...string) (string, error) {
	t.Helper()
	oldURL, oldToken, oldOutput := apiURL, token, output
	apiURL, token, output = server.URL, "session", format
	t.Cleanup(func() { apiURL, token, output = oldURL, oldToken, oldOutput })
	return runSP(t, "", marketplaceCmd(), args...)
}

func TestMarketplaceSDKQueryEncodingOmissionAndErrors(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/marketplace":
			_, _ = w.Write([]byte(`{"entries":null,"total":0,"limit":50,"offset":0}`))
		case "/api/v1/marketplace/analytics":
			_, _ = w.Write([]byte(`{"rows":null,"deltas":null,"truncated":false}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := aiplex.NewClient(srv.URL)
	ctx := context.Background()

	// Nil options and zero options omit all query parameters.
	page, err := client.ListMarketplace(ctx, nil)
	if err != nil || page.Entries == nil || len(page.Entries) != 0 {
		t.Fatalf("nil ListMarketplace: page=%+v err=%v", page, err)
	}
	if _, err := client.ListMarketplace(ctx, &aiplex.MarketplaceListOptions{}); err != nil {
		t.Fatalf("empty ListMarketplace: %v", err)
	}
	rep, err := client.GetMarketplaceAnalytics(ctx, nil)
	if err != nil || rep.Rows == nil || rep.Deltas == nil {
		t.Fatalf("nil GetMarketplaceAnalytics: rep=%+v err=%v", rep, err)
	}
	if _, err := client.GetMarketplaceAnalytics(ctx, &aiplex.MarketplaceAnalyticsOptions{}); err != nil {
		t.Fatalf("empty GetMarketplaceAnalytics: %v", err)
	}

	if seen[0] != "GET /api/v1/marketplace" || seen[1] != "GET /api/v1/marketplace" {
		t.Fatalf("expected bare /api/v1/marketplace for zero opts, got %v", seen[:2])
	}
	if seen[2] != "GET /api/v1/marketplace/analytics" || seen[3] != "GET /api/v1/marketplace/analytics" {
		t.Fatalf("expected bare /api/v1/marketplace/analytics for zero opts, got %v", seen[2:4])
	}

	// Non-zero values URL-escape properly.
	_, err = client.ListMarketplace(ctx, &aiplex.MarketplaceListOptions{
		Plane:             "skill",
		Query:             "go review & lint",
		Tag:               "team:platform/core=1",
		MinTrustTier:      "emerging",
		Visibility:        "shared",
		IncludeUnadmitted: true,
		Limit:             25,
		Offset:            10,
	})
	if err != nil {
		t.Fatal(err)
	}
	uList, err := url.Parse(strings.TrimPrefix(seen[4], "GET "))
	if err != nil {
		t.Fatal(err)
	}
	ql := uList.Query()
	for k, want := range map[string]string{
		"plane":              "skill",
		"q":                  "go review & lint",
		"tag":                "team:platform/core=1",
		"min_trust_tier":     "emerging",
		"visibility":         "shared",
		"include_unadmitted": "true",
		"limit":              "25",
		"offset":             "10",
	} {
		if ql.Get(k) != want {
			t.Errorf("list query %s = %q, want %q (raw=%s)", k, ql.Get(k), want, uList.RawQuery)
		}
	}

	since := time.Date(2026, 12, 1, 10, 0, 0, 0, time.FixedZone("UTC+2", 2*3600))
	until := time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC)
	_, err = client.GetMarketplaceAnalytics(ctx, &aiplex.MarketplaceAnalyticsOptions{
		Plane:           "tool",
		ResourceID:      "github/mcp?v=1",
		Since:           since,
		Until:           until,
		IncludeReported: true,
		Limit:           40,
	})
	if err != nil {
		t.Fatal(err)
	}
	uAna, err := url.Parse(strings.TrimPrefix(seen[5], "GET "))
	if err != nil {
		t.Fatal(err)
	}
	qa := uAna.Query()
	for k, want := range map[string]string{
		"plane":            "tool",
		"resource_id":      "github/mcp?v=1",
		"since":            "2026-12-01T08:00:00Z",
		"until":            "2026-12-02T08:00:00Z",
		"include_reported": "true",
		"limit":            "40",
	} {
		if qa.Get(k) != want {
			t.Errorf("analytics query %s = %q, want %q (raw=%s)", k, qa.Get(k), want, uAna.RawQuery)
		}
	}

	// SDK input errors fail before issuing HTTP requests.
	before := len(seen)
	for _, badErr := range []error{
		func() error { _, e := client.ListMarketplace(ctx, &aiplex.MarketplaceListOptions{Limit: -1}); return e }(),
		func() error {
			_, e := client.ListMarketplace(ctx, &aiplex.MarketplaceListOptions{Offset: -1})
			return e
		}(),
		func() error {
			_, e := client.GetMarketplaceAnalytics(ctx, &aiplex.MarketplaceAnalyticsOptions{Limit: -1})
			return e
		}(),
		func() error {
			_, e := client.GetMarketplaceAnalytics(ctx, &aiplex.MarketplaceAnalyticsOptions{Since: until, Until: since})
			return e
		}(),
	} {
		var inErr *aiplex.InputError
		if !errors.As(badErr, &inErr) {
			t.Errorf("expected *aiplex.InputError, got %T: %v", badErr, badErr)
		}
	}
	if len(seen) != before {
		t.Fatalf("invalid SDK options hit server: %v", seen[before:])
	}
}

func TestMarketplaceListValidationAndRendering(t *testing.T) {
	var queries []url.Values
	const catalogBody = `{
  "entries": [
    {
      "id": "go-review",
      "plane": "skill",
      "resource_kind": "skill",
      "name": "Go Review",
      "description": "Checks error handling",
      "latest_version": "1.2.0",
      "latest_digest": "sha256:1111222233334444",
      "owner": {"principal_id": "alice", "group": "eng"},
      "visibility": "tenant",
      "trust_tier": "trusted",
      "trust_score": 0.912,
      "sample_count": 42,
      "distinct_groups": 3
    },
    {
      "id": "new-tool",
      "plane": "tool",
      "resource_kind": "tool-connection",
      "name": "New Tool",
      "owner": {},
      "visibility": "shared",
      "trust_tier": "unverified",
      "capabilities": ["search", "read"]
    },
    {
      "id": "zero-samples-agent",
      "plane": "agent",
      "resource_kind": "shared-agent",
      "name": "Zero Samples Agent",
      "latest_version": "1.0.0",
      "owner": {"principal_id": "bob"},
      "visibility": "private",
      "trust_tier": "verified",
      "trust_score": 1.0,
      "sample_count": 0,
      "distinct_groups": 0
    }
  ],
  "total": 10,
  "limit": 3,
  "offset": 0
}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/marketplace" {
			http.NotFound(w, r)
			return
		}
		queries = append(queries, r.URL.Query())
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(catalogBody))
	}))
	defer srv.Close()

	// Strict client-side validation rejects bad flags before calling the server.
	for _, badArgs := range [][]string{
		{"list", "--plane", "llmplex"},
		{"list", "--plane", "bogus"},
		{"list", "--min-trust-tier", "quarantined"},
		{"list", "--min-trust-tier", "gold"},
		{"list", "--visibility", "public"},
		{"list", "--limit", "0"},
		{"list", "--limit", "201"},
		{"list", "--offset", "-1"},
	} {
		out, err := runMarketplace(t, srv, "table", badArgs...)
		if err == nil {
			t.Errorf("%v should have failed; out=%s", badArgs, out)
			continue
		}
		if code := reportError(io.Discard, marketplaceCmd(), nil, err); code != exitUsage {
			t.Errorf("%v: exit code=%d, want %d (err=%v)", badArgs, code, exitUsage, err)
		}
	}
	if len(queries) != 0 {
		t.Fatalf("invalid flags contacted server: %v", queries)
	}

	// Table output forwards query parameters and renders unknown vs measured zero accurately.
	out, err := runMarketplace(t, srv, "table",
		"list", "--plane", "skill", "--query", "review", "--tag", "env=prod",
		"--min-trust-tier", "emerging", "--visibility", "tenant", "--limit", "3", "--offset", "0",
	)
	if err != nil {
		t.Fatalf("marketplace list failed: %v\n%s", err, out)
	}
	if len(queries) != 1 {
		t.Fatalf("expected 1 query, got %d", len(queries))
	}
	q := queries[0]
	for k, want := range map[string]string{
		"plane":          "skill",
		"q":              "review",
		"tag":            "env=prod",
		"min_trust_tier": "emerging",
		"visibility":     "tenant",
		"limit":          "3",
	} {
		if q.Get(k) != want {
			t.Errorf("query %s=%q want %q", k, q.Get(k), want)
		}
	}
	if q.Has("offset") {
		t.Errorf("zero offset should be omitted, got %q", q.Get("offset"))
	}

	var newToolLine, zeroAgentLine string
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "new-tool") {
			newToolLine = l
		}
		if strings.HasPrefix(l, "zero-samples-agent") {
			zeroAgentLine = l
		}
	}
	if newToolLine == "" || zeroAgentLine == "" {
		t.Fatalf("missing expected rows in output:\n%s", out)
	}
	// Nil trust_score and nil sample_count must render as "unknown", never 0; empty version/owner render "-".
	if strings.Count(newToolLine, "unknown") != 2 {
		t.Errorf("new-tool row should render unknown for nil trust_score and sample_count: %q", newToolLine)
	}
	if strings.Contains(newToolLine, " 0 ") || strings.Contains(newToolLine, "0.000") {
		t.Errorf("new-tool row rendered nil metrics as zero: %q", newToolLine)
	}
	if !strings.Contains(newToolLine, " - ") {
		t.Errorf("new-tool row should preserve '-' for empty version/owner: %q", newToolLine)
	}
	// Measured zero sample_count renders 0 (not unknown).
	if !strings.Contains(zeroAgentLine, " 0") || strings.Contains(zeroAgentLine, "unknown") {
		t.Errorf("zero-samples-agent with measured sample_count=0 and score=1.000 wrong: %q", zeroAgentLine)
	}
	if !strings.Contains(out, "Showing 1-3 of 10 asset(s)") || !strings.Contains(out, "--offset 3") {
		t.Errorf("missing pagination footer:\n%s", out)
	}

	// Wide mode adds GROUPS and CAPABILITIES and preserves unknown for nil distinct_groups.
	wideOut, err := runMarketplace(t, srv, "wide", "list")
	if err != nil {
		t.Fatalf("wide list failed: %v", err)
	}
	if !strings.Contains(wideOut, "GROUPS") || !strings.Contains(wideOut, "CAPABILITIES") || !strings.Contains(wideOut, "search,read") {
		t.Fatalf("wide columns missing:\n%s", wideOut)
	}

	// JSON and YAML pass nil pointers cleanly (omitted, never 0).
	jsonOut, err := runMarketplace(t, srv, "json", "list")
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Entries []map[string]any `json:"entries"`
		Total   int              `json:"total"`
	}
	if err := json.Unmarshal([]byte(jsonOut), &decoded); err != nil || decoded.Total != 10 || len(decoded.Entries) != 3 {
		t.Fatalf("json output invalid: %v\n%s", err, jsonOut)
	}
	if _, hasScore := decoded.Entries[1]["trust_score"]; hasScore {
		t.Errorf("nil trust_score must remain absent in JSON, got %+v", decoded.Entries[1])
	}
	if _, hasSamples := decoded.Entries[1]["sample_count"]; hasSamples {
		t.Errorf("nil sample_count must remain absent in JSON, got %+v", decoded.Entries[1])
	}
	if v, ok := decoded.Entries[2]["sample_count"]; !ok || v != float64(0) {
		t.Errorf("measured sample_count=0 must stay 0 in JSON, got %+v", decoded.Entries[2])
	}

	yamlOut, err := runMarketplace(t, srv, "yaml", "list")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(yamlOut, "id: go-review") || !strings.Contains(yamlOut, "trust_score: 0.912") {
		t.Fatalf("yaml output mismatch:\n%s", yamlOut)
	}
}

func TestMarketplaceAnalyticsValidationAndUnknownPreservation(t *testing.T) {
	var queries []url.Values
	const analyticsBody = `{
  "rows": [
    {
      "plane": "skill",
      "resource_kind": "skill",
      "resource_id": "code-review",
      "version": "v1",
      "invocations": 20,
      "ok_count": 16,
      "error_count": 2,
      "denied_count": 2,
      "reported_count": 15,
      "success_rate": 0.80,
      "unique_principals": 4,
      "unique_groups": 2,
      "latency_p50_ms": 100,
      "latency_p95_ms": 190,
      "currency": "USD",
      "known_cost_minor": "1900",
      "unknown_cost_count": 1
    },
    {
      "plane": "skill",
      "resource_kind": "skill",
      "resource_id": "code-review",
      "version": "v2",
      "invocations": 4,
      "ok_count": 4,
      "error_count": 0,
      "denied_count": 0,
      "success_rate": 1.0,
      "unique_principals": 2,
      "unique_groups": 1,
      "latency_p50_ms": 0,
      "latency_p95_ms": 0,
      "currency": "USD",
      "total_cost_minor": "50750",
      "known_cost_minor": "50750",
      "unknown_cost_count": 0
    },
    {
      "plane": "skill",
      "resource_kind": "skill",
      "resource_id": "ghost-skill",
      "invocations": 0,
      "ok_count": 0,
      "error_count": 0,
      "denied_count": 0,
      "reported_count": 3,
      "unique_principals": 0,
      "unique_groups": 0,
      "unknown_cost_count": 0
    },
    {
      "plane": "tool",
      "resource_kind": "tool-connection",
      "resource_id": "unpriced-tool",
      "invocations": 5,
      "ok_count": 0,
      "error_count": 0,
      "denied_count": 0,
      "unique_principals": 1,
      "unique_groups": 0,
      "unknown_cost_count": 5
    }
  ],
  "deltas": [
    {
      "asset_id": "code-review",
      "plane": "skill",
      "from_version": "v1",
      "from_digest": "sha256:aaa",
      "to_version": "v2",
      "to_digest": "sha256:bbb",
      "from_success_rate": 0.8,
      "to_success_rate": 1.0,
      "success_rate_delta": 0.2,
      "from_p95_ms": 190,
      "to_p95_ms": 0,
      "notes": "success_rate +0.2000 (0.8000 -> 1.0000); p95_ms 190 -> 0 (-190ms)"
    },
    {
      "asset_id": "code-review",
      "plane": "skill",
      "from_version": "v2",
      "from_digest": "sha256:bbb",
      "to_version": "v3",
      "to_digest": "sha256:ccc",
      "notes": "success_rate unavailable; p95_ms unavailable"
    }
  ],
  "truncated": true
}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/marketplace/analytics" {
			http.NotFound(w, r)
			return
		}
		queries = append(queries, r.URL.Query())
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(analyticsBody))
	}))
	defer srv.Close()

	// Strict validation failures happen before hitting server.
	for _, badArgs := range [][]string{
		{"analytics", "--plane", "llmplex"},
		{"analytics", "--since", "not-a-time"},
		{"analytics", "--until", "bad-time"},
		{"analytics", "--since", "2026-12-05T00:00:00Z", "--until", "2026-12-01T00:00:00Z"},
		{"analytics", "--limit", "0"},
		{"analytics", "--limit", "201"},
	} {
		out, err := runMarketplace(t, srv, "table", badArgs...)
		if err == nil {
			t.Errorf("%v should have failed; out=%s", badArgs, out)
			continue
		}
		if code := reportError(io.Discard, marketplaceCmd(), nil, err); code != exitUsage {
			t.Errorf("%v: exit code=%d, want %d (err=%v)", badArgs, code, exitUsage, err)
		}
	}
	if len(queries) != 0 {
		t.Fatalf("invalid analytics flags contacted server: %v", queries)
	}

	out, err := runMarketplace(t, srv, "table",
		"analytics", "--plane", "skill", "--resource-id", "code-review",
		"--since", "2026-12-01T00:00:00Z", "--until", "2026-12-02T00:00:00Z",
		"--include-reported", "--limit", "25",
	)
	if err != nil {
		t.Fatalf("marketplace analytics failed: %v\n%s", err, out)
	}
	if len(queries) != 1 {
		t.Fatalf("expected 1 analytics call, got %d", len(queries))
	}
	q := queries[0]
	for k, want := range map[string]string{
		"plane":            "skill",
		"resource_id":      "code-review",
		"since":            "2026-12-01T00:00:00Z",
		"until":            "2026-12-02T00:00:00Z",
		"include_reported": "true",
		"limit":            "25",
	} {
		if q.Get(k) != want {
			t.Errorf("analytics query %s=%q want %q", k, q.Get(k), want)
		}
	}

	var v1Line, v2Line, ghostLine, unpricedLine, deltaV2V3Line string
	for _, l := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(l, "code-review") && strings.Contains(l, " v1 ") && !strings.Contains(l, "->"):
			v1Line = l
		case strings.HasPrefix(l, "code-review") && strings.Contains(l, " v2 ") && !strings.Contains(l, "->"):
			v2Line = l
		case strings.HasPrefix(l, "ghost-skill"):
			ghostLine = l
		case strings.HasPrefix(l, "unpriced-tool"):
			unpricedLine = l
		case strings.HasPrefix(l, "code-review") && strings.Contains(l, "v3"):
			deltaV2V3Line = l
		}
	}
	if v1Line == "" || v2Line == "" || ghostLine == "" || unpricedLine == "" || deltaV2V3Line == "" {
		t.Fatalf("missing expected rows in analytics output:\n%s", out)
	}

	// Partial unknown cost renders "unknown (partial unknown: known USD 1900, 1 unknown)", never 0.
	if !strings.Contains(v1Line, "unknown (partial unknown: known USD 1900, 1 unknown)") {
		t.Errorf("v1 row missing partial unknown cost detail: %q", v1Line)
	}
	if !strings.Contains(v1Line, "80.0%") || !strings.Contains(v1Line, "100ms") || !strings.Contains(v1Line, "190ms") {
		t.Errorf("v1 row metrics mismatch: %q", v1Line)
	}

	// Measured 0ms latency renders "0ms" (not unknown), full known cost renders "USD 50750", nil reported_count renders "unknown".
	if !strings.Contains(v2Line, "0ms") || !strings.Contains(v2Line, "USD 50750") || !strings.Contains(v2Line, "unknown") {
		t.Errorf("v2 row mismatch: %q", v2Line)
	}

	// ghost-skill (nil SuccessRate, nil LatencyP50MS, nil LatencyP95MS, nil TotalCostMinor) renders "unknown" 4 times, never 0.0%/0ms.
	if strings.Contains(ghostLine, "0.0%") || strings.Contains(ghostLine, "0ms") || strings.Count(ghostLine, "unknown") < 4 {
		t.Errorf("ghost-skill nil fields must render unknown, never 0: %q", ghostLine)
	}

	// unpriced-tool renders "unknown (5 unknown)" for cost and "unknown" for rate/latencies.
	if !strings.Contains(unpricedLine, "unknown (5 unknown)") || strings.Contains(unpricedLine, "0.0%") || strings.Contains(unpricedLine, "0ms") {
		t.Errorf("unpriced-tool row mismatch: %q", unpricedLine)
	}

	// Version delta with nil metrics renders "unknown" and "unknown -> unknown".
	if !strings.Contains(deltaV2V3Line, "unknown -> unknown") || strings.Count(deltaV2V3Line, "unknown") < 3 {
		t.Errorf("delta v2->v3 nil metrics must render unknown: %q", deltaV2V3Line)
	}

	// Notes and truncation warning are printed.
	for _, want := range []string{
		"partial unknown cost",
		"REPORTED (ADVISORY)",
		"Version deltas",
		"WARNING: truncated",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("analytics output missing %q:\n%s", want, out)
		}
	}

	// JSON and YAML outputs preserve nil vs 0 accurately.
	jsonOut, err := runMarketplace(t, srv, "json", "analytics")
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Rows      []map[string]any `json:"rows"`
		Truncated bool             `json:"truncated"`
	}
	if err := json.Unmarshal([]byte(jsonOut), &decoded); err != nil || !decoded.Truncated || len(decoded.Rows) != 4 {
		t.Fatalf("json analytics decode failed: %v\n%s", err, jsonOut)
	}
	if _, hasTotal := decoded.Rows[0]["total_cost_minor"]; hasTotal {
		t.Errorf("v1 nil total_cost_minor must be omitted in JSON, got %+v", decoded.Rows[0])
	}
	if p50, ok := decoded.Rows[1]["latency_p50_ms"]; !ok || p50 != float64(0) {
		t.Errorf("v2 measured 0ms latency_p50_ms must be preserved as 0 in JSON, got %+v", decoded.Rows[1])
	}
	if _, hasSR := decoded.Rows[2]["success_rate"]; hasSR {
		t.Errorf("ghost-skill nil success_rate must be omitted in JSON, got %+v", decoded.Rows[2])
	}

	yamlOut, err := runMarketplace(t, srv, "yaml", "analytics")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(yamlOut, "resource_id: code-review") || !strings.Contains(yamlOut, "truncated: true") {
		t.Fatalf("yaml analytics mismatch:\n%s", yamlOut)
	}
}

func TestMarketplaceAnalyticsRendersCorroboratedActivationsAndUnknowns(t *testing.T) {
	const body = `{
  "rows": [
    {
      "plane": "skill",
      "resource_kind": "skill",
      "resource_id": "pstack",
      "invocations": 0,
      "ok_count": 0,
      "error_count": 0,
      "denied_count": 0,
      "reported_count": 4,
      "unique_principals": 0,
      "unique_groups": 0,
      "unknown_cost_count": 0,
      "activations": {
        "reported_activations": 3,
        "corroborated_activations": 2,
        "corroborated_traces": 1,
        "corroborated_principals": 1,
        "trigger_explicit": 1,
        "trigger_proactive": 2,
        "trigger_nested": 0,
        "trigger_unknown": 0,
        "corroborated_explicit": 1,
        "corroborated_proactive": 1,
        "corroborated_nested": 0,
        "corroborated_trigger_unknown": 0,
        "managed_llm_records": 1,
        "managed_cache_hit_ratio": 0.75,
        "managed_cost": [{"currency": "USD", "basis": "settled", "amount": "150000", "scale": 6, "records": 1}]
      }
    }
  ],
  "deltas": [],
  "truncated": false
}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	out, err := runMarketplace(t, srv, "wide", "analytics", "--plane", "skill", "--include-reported")
	if err != nil {
		t.Fatalf("marketplace analytics wide failed: %v\n%s", err, out)
	}
	for _, want := range []string{"CORROBORATED", "2/3", "1/1/0/0", "USD 0.150000 (settled)", "75.0%", "Note: CORROBORATED"} {
		if !strings.Contains(out, want) {
			t.Errorf("wide analytics output missing %q:\n%s", want, out)
		}
	}
}

func TestMarketplaceModelPlaneAdoptionAndExactCost(t *testing.T) {
	var seenPlanes []string
	const listBody = `{
  "entries": [
    {
      "id": "gpt-4o",
      "plane": "model",
      "resource_kind": "model-surface",
      "name": "GPT-4o",
      "visibility": "tenant",
      "trust_tier": "trusted",
      "trust_score": 0.98,
      "sample_count": 200,
      "distinct_principals": 14,
      "distinct_workforce_users": 9,
      "distinct_groups": 3
    },
    {
      "id": "new-model",
      "plane": "model",
      "resource_kind": "model-surface",
      "name": "New Model",
      "visibility": "tenant",
      "trust_tier": "unverified"
    }
  ],
  "total": 2,
  "limit": 50,
  "offset": 0
}`
	const analyticsBody = `{
  "rows": [
    {
      "plane": "model",
      "resource_kind": "model-surface",
      "resource_id": "gpt-4o",
      "invocations": 10,
      "ok_count": 10,
      "error_count": 0,
      "denied_count": 0,
      "reported_count": 4,
      "reported_unique_principals": 3,
      "success_rate": 1.0,
      "unique_principals": 5,
      "unique_groups": 2,
      "cost": [{"currency": "USD", "basis": "settled", "amount": "4500", "scale": 6, "records": 10}],
      "unknown_cost_count": 0
    },
    {
      "plane": "model",
      "resource_kind": "model-surface",
      "resource_id": "new-model",
      "invocations": 2,
      "ok_count": 2,
      "error_count": 0,
      "denied_count": 0,
      "reported_count": 1,
      "unique_principals": 1,
      "unique_groups": 1,
      "cost": [{"currency": "USD", "basis": "estimated", "amount": "1200", "scale": 6, "records": 1}],
      "unknown_cost_count": 1
    }
  ],
  "deltas": [],
  "truncated": false
}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		seenPlanes = append(seenPlanes, r.URL.Query().Get("plane"))
		switch r.URL.Path {
		case "/api/v1/marketplace":
			_, _ = w.Write([]byte(listBody))
		case "/api/v1/marketplace/analytics":
			_, _ = w.Write([]byte(analyticsBody))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	listOut, err := runMarketplace(t, srv, "wide", "list", "--plane", "model")
	if err != nil {
		t.Fatalf("marketplace list --plane model failed: %v\n%s", err, listOut)
	}
	for _, want := range []string{"PRINCIPALS", "WORKFORCE USERS", "gpt-4o", "14", "9", "new-model", "unknown"} {
		if !strings.Contains(listOut, want) {
			t.Errorf("wide list missing %q:\n%s", want, listOut)
		}
	}

	analyticsOut, err := runMarketplace(t, srv, "wide", "analytics", "--plane", "model", "--include-reported")
	if err != nil {
		t.Fatalf("marketplace analytics --plane model failed: %v\n%s", err, analyticsOut)
	}
	for _, want := range []string{
		"REPORTED PRINCIPALS",
		"USD 0.004500 (settled)",
		"unknown (partial unknown: known USD 0.001200 (estimated), 1 unknown)",
		"Note: 1 row(s) have unknown or partial unknown cost",
	} {
		if !strings.Contains(analyticsOut, want) {
			t.Errorf("wide analytics missing %q:\n%s", want, analyticsOut)
		}
	}
	if strings.Contains(analyticsOut, "$0.00") {
		t.Errorf("analytics must not round exact cost to $0.00:\n%s", analyticsOut)
	}
	if len(seenPlanes) != 2 || seenPlanes[0] != "model" || seenPlanes[1] != "model" {
		t.Fatalf("expected plane=model on both calls, got %v", seenPlanes)
	}
}
