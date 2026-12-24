package main

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/registry/sqlstore"
)

func TestCommittedThresholdsParse(t *testing.T) {
	th, err := loadThresholds("thresholds.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"model", "tool"} {
		if _, ok := th.Attacks[name]; !ok {
			t.Errorf("thresholds.json has no %s attack", name)
		}
	}
	kinds := map[string]bool{}
	for _, p := range th.Faults.Profiles {
		kinds[p.Toxic.Type] = true
		if p.Expect != "success" && p.Expect != "error" && p.Expect != "either" {
			t.Errorf("profile %s: expect %q", p.Name, p.Expect)
		}
	}
	for _, want := range []string{"latency", "reset_peer", "bandwidth"} {
		if !kinds[want] {
			t.Errorf("no %s fault profile", want)
		}
	}
}

func writeFile(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCheckFailsOnBreachesAndEmptyRuns(t *testing.T) {
	dir := t.TempDir()
	th := writeFile(t, dir, "t.json", `{"attacks":{"model":{"rate_per_second":10,"duration":"1s","max_error_rate":0.01,"max_p99_ms":100}}}`)
	good := writeFile(t, dir, "good.json", `{"requests":10,"success":1,"latencies":{"50th":2000000,"99th":5000000},"status_codes":{"200":10}}`)
	slow := writeFile(t, dir, "slow.json", `{"requests":10,"success":1,"latencies":{"99th":150000000},"status_codes":{"200":10}}`)
	failing := writeFile(t, dir, "failing.json", `{"requests":10,"success":0.5,"latencies":{"99th":1000000},"status_codes":{"200":5,"502":5},"errors":["502 Bad Gateway"]}`)
	empty := writeFile(t, dir, "empty.json", `{"requests":0,"success":0,"latencies":{}}`)
	var out strings.Builder
	if err := check([]string{"-thresholds", th, "model=" + good}, &out); err != nil {
		t.Fatalf("good run failed: %v\n%s", err, out.String())
	}
	for name, report := range map[string]string{"slow": slow, "failing": failing, "empty": empty} {
		out.Reset()
		if err := check([]string{"-thresholds", th, "model=" + report}, &out); err == nil {
			t.Errorf("%s run passed:\n%s", name, out.String())
		}
	}
	if err := check([]string{"-thresholds", th, "unknown=" + good}, &out); err == nil {
		t.Error("an attack missing from the thresholds file passed")
	}
}

func TestFaultAssertions(t *testing.T) {
	cases := []struct {
		name string
		o    outcome
		ok   bool
	}{
		{"surface error", outcome{kind: "model", status: 502, body: []byte(`{"error":{"message":"upstream unavailable","type":"server_error"}}`)}, true},
		{"api error", outcome{kind: "model", status: 503, body: []byte(`{"code":"UPSTREAM_UNAVAILABLE","message":"upstream unavailable"}`)}, true},
		{"model 200", outcome{kind: "model", status: 200, body: []byte(`{}`)}, false},
		{"model html", outcome{kind: "model", status: 502, body: []byte(`<html>bad gateway</html>`)}, false},
		{"tool rpc error", outcome{kind: "tool", status: 200, errorCode: "UPSTREAM_UNAVAILABLE", body: []byte(`{"jsonrpc":"2.0","id":1,"error":{"code":-32603,"message":"tool upstream unavailable"}}`)}, true},
		{"tool rpc error without code header", outcome{kind: "tool", status: 200, body: []byte(`{"jsonrpc":"2.0","id":1,"error":{"code":-32603,"message":"x"}}`)}, false},
		{"tool rpc error without numeric code", outcome{kind: "tool", status: 200, errorCode: "X", body: []byte(`{"jsonrpc":"2.0","id":1,"error":{"message":"x"}}`)}, false},
		{"tool result", outcome{kind: "tool", status: 200, errorCode: "X", body: []byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[]}}`)}, false},
	}
	for _, c := range cases {
		if err := wellFormedError(c.o); (err == nil) != c.ok {
			t.Errorf("%s: wellFormedError = %v, want ok=%v", c.name, err, c.ok)
		}
	}
	if !succeeded(outcome{kind: "tool", status: http.StatusOK, body: []byte(`{"result":{"isError":false}}`)}) {
		t.Error("a tool result did not count as success")
	}
	if succeeded(outcome{kind: "tool", status: http.StatusOK, body: []byte(`{"result":{"isError":true}}`)}) {
		t.Error("an isError tool result counted as success")
	}
}

func TestUnknownUsage(t *testing.T) {
	unknown := usageRecord{ID: "u", Status: "error"}
	unknown.Cost.Basis = "unknown"
	if err := unknownUsage(unknown); err != nil {
		t.Fatalf("unknown usage rejected: %v", err)
	}
	nullCounters := unknown
	nullCounters.Usage = map[string]json.RawMessage{"input_tokens": json.RawMessage("null")}
	if err := unknownUsage(nullCounters); err != nil {
		t.Errorf("null counters rejected: %v", err)
	}
	zero := unknown
	zero.Usage = map[string]json.RawMessage{"input_tokens": json.RawMessage("0")}
	if unknownUsage(zero) == nil {
		t.Error("a failed exchange recorded as zero tokens passed")
	}
	ok := unknown
	ok.Status = "ok"
	if unknownUsage(ok) == nil {
		t.Error("an ok record passed as a failed exchange")
	}
	priced := unknown
	priced.Cost.Basis = "price_table"
	if unknownUsage(priced) == nil {
		t.Error("a priced failed exchange passed")
	}
}

// The quota command counts every call and compares the budget with those that ran.
func TestQuotaLoadBalancesTheTenantBudget(t *testing.T) {
	load := quotaLoad{rate: 200, duration: 50 * time.Millisecond, call: time.Millisecond, replicas: 2, users: 3}
	for _, load.scheduler = range []bool{false, true} {
		path := filepath.Join(t.TempDir(), "load.db")
		open := func() (*sqlstore.Store, error) { return sqlstore.Open(t.Context(), sqlstore.DialectSQLite, path) }
		var out strings.Builder
		if err := load.run(t.Context(), open, &out); err != nil {
			t.Fatalf("%v\n%s", err, out.String())
		}
		if !strings.Contains(out.String(), "ran               10 (100.0%)") {
			t.Errorf("scheduler %v:\n%s", load.scheduler, out.String())
		}
	}
}

func TestQuotaLoadNeedsADatabase(t *testing.T) {
	for _, database := range []string{"", "host=db password=hunter2"} {
		t.Setenv(quotaDatabase, database)
		if err := quota(nil, io.Discard); err == nil || !strings.Contains(err.Error(), quotaDatabase) || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%q: %v", database, err)
		}
	}
}
