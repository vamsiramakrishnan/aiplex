package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/billingreconcile"
	"golang.org/x/oauth2"
)

const reconcileSchema = `"schema":{"fields":[{"name":"day"},{"name":"access_point"},{"name":"surface"},{"name":"currency"},{"name":"cost"},{"name":"credits"},{"name":"line_items"}]}`

func reconcileFakes(t *testing.T, billed, summary string) (api *httptest.Server, queries *[]string) {
	t.Helper()
	var seen []string
	bq := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/bigquery/v2/projects/my-billing-project/queries" {
			t.Errorf("unexpected BigQuery call %s %s", r.Method, r.URL.Path)
		}
		body, _ := io.ReadAll(r.Body)
		seen = append(seen, string(body))
		_, _ = io.WriteString(w, `{"jobComplete":true,`+reconcileSchema+`,"rows":[`+billed+`]}`)
	}))
	t.Cleanup(bq.Close)
	api = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/usage/summary" {
			t.Errorf("unexpected API call %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		q := r.URL.Query()
		for k, v := range map[string]string{"plane": "llmplex", "source": "managed", "provider": "google", "group_by": "access_point_id,resource_id", "bucket": "day", "since": "2026-12-26T09:00:00Z", "until": "2026-12-29T09:00:00Z"} {
			if q.Get(k) != v {
				t.Errorf("summary %s = %q, want %q", k, q.Get(k), v)
			}
		}
		_, _ = io.WriteString(w, summary)
	}))
	t.Cleanup(api.Close)
	oldNow, oldBQ := reconcileNow, reconcileBigQuery
	reconcileNow = func() time.Time { return time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC) }
	reconcileBigQuery = func(_ context.Context, endpoint string) (*billingreconcile.Client, error) {
		if endpoint != "" {
			t.Errorf("endpoint = %q", endpoint)
		}
		return &billingreconcile.Client{HTTP: http.DefaultClient, Tokens: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "t"}), Endpoint: bq.URL}, nil
	}
	t.Cleanup(func() { reconcileNow, reconcileBigQuery = oldNow, oldBQ })
	return api, &seen
}

const reconcileTable = "--bigquery-table=my-billing-project.billing_export.gcp_billing_export_v1_X"

func TestUsageReconcileWithinTolerance(t *testing.T) {
	api, queries := reconcileFakes(t,
		`{"f":[{"v":"2026-12-26"},{"v":"ide"},{"v":"vertex-main"},{"v":"USD"},{"v":"10.00"},{"v":"0"},{"v":"4"}]},
		 {"f":[{"v":"2026-12-26"},{"v":null},{"v":null},{"v":"USD"},{"v":"3.00"},{"v":"0"},{"v":"2"}]}`,
		`{"group_by":["access_point_id","resource_id"],"bucket":"day","records_scanned":4,"truncated":false,"groups":[
		 {"key":{"access_point_id":"ide","resource_id":"vertex-main"},"bucket_start":"2026-12-26T00:00:00Z","records":4,"unknown_cost_records":0,
		  "cost":[{"currency":"USD","basis":"settled","amount":"10100000","scale":6,"records":4}]}]}`)
	out, err := runUsage(t, api, "table", "reconcile", reconcileTable)
	if err != nil {
		t.Fatalf("err = %v\n%s", err, out)
	}
	for _, want := range []string{"vertex-main", "10.000000", "10.100000", "ok", "Every complete row is within tolerance", "NOTE: The billing export lags"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if len(*queries) != 1 {
		t.Fatalf("%d queries", len(*queries))
	}
	var req struct {
		Query  string `json:"query"`
		Params []struct {
			Name  string `json:"name"`
			Value struct {
				Value string `json:"value"`
			} `json:"parameterValue"`
		} `json:"queryParameters"`
	}
	if err := json.Unmarshal([]byte((*queries)[0]), &req); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(req.Query, "2026-12-26") || strings.Contains(req.Query, "Vertex AI") || len(req.Params) != 5 || req.Params[0].Value.Value != "2026-12-26T09:00:00Z" {
		t.Errorf("window or service interpolated into the query: %+v", req)
	}
}

func TestUsageReconcileFailsOutsideToleranceAndKeepsUnknowns(t *testing.T) {
	api, _ := reconcileFakes(t,
		`{"f":[{"v":"2026-12-26"},{"v":"ide"},{"v":"vertex-main"},{"v":"USD"},{"v":"10.00"},{"v":"0"},{"v":"4"}]},
		 {"f":[{"v":"2026-12-27"},{"v":"ide"},{"v":"vertex-main"},{"v":"USD"},{"v":"1.00"},{"v":"0"},{"v":"1"}]},
		 {"f":[{"v":"2026-12-28"},{"v":"ide"},{"v":"vertex-main"},{"v":"USD"},{"v":"9.00"},{"v":"0"},{"v":"1"}]}`,
		`{"group_by":["access_point_id","resource_id"],"bucket":"day","records_scanned":6,"truncated":false,"groups":[
		 {"key":{"access_point_id":"ide","resource_id":"vertex-main"},"bucket_start":"2026-12-26T00:00:00Z","records":4,"unknown_cost_records":0,
		  "cost":[{"currency":"USD","basis":"settled","amount":"500","scale":2,"records":4}]},
		 {"key":{"access_point_id":"ide","resource_id":"vertex-main"},"bucket_start":"2026-12-27T00:00:00Z","records":2,"unknown_cost_records":2,"cost":[]}]}`)
	out, err := runUsage(t, api, "json", "reconcile", reconcileTable, "--tolerance", "2%")
	var ce *cliError
	if !errors.As(err, &ce) || ce.code != exitError {
		t.Fatalf("err = %v, want exit %d", err, exitError)
	}
	var rep struct {
		Rows []struct {
			Day, Status string
			Unknown     int64  `json:"aiplex_unknown_cost_records"`
			AIPlex      string `json:"aiplex_cost"`
		} `json:"rows"`
		Failures int  `json:"failures"`
		OK       bool `json:"ok"`
		Table    string
	}
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if rep.OK || rep.Failures != 2 || len(rep.Rows) != 3 || rep.Table != "my-billing-project.billing_export.gcp_billing_export_v1_X" {
		t.Fatalf("report = %+v", rep)
	}
	if rep.Rows[0].Status != "outside_tolerance" || rep.Rows[1].Status != "unverified" || rep.Rows[1].Unknown != 2 || rep.Rows[2].Status != "incomplete" {
		t.Errorf("rows = %+v", rep.Rows)
	}
}

func TestUsageReconcileRefusesTruncatedSummary(t *testing.T) {
	api, _ := reconcileFakes(t, ``, `{"group_by":["access_point_id","resource_id"],"bucket":"day","records_scanned":200000,"truncated":true,"groups":[]}`)
	if _, err := runUsage(t, api, "table", "reconcile", reconcileTable); err == nil || !strings.Contains(err.Error(), "truncated") {
		t.Fatalf("err = %v", err)
	}
}

func TestUsageReconcileValidatesFlags(t *testing.T) {
	api, queries := reconcileFakes(t, ``, `{}`)
	for _, args := range [][]string{
		{},
		{"--bigquery-table", "my-billing-project.ds.t`; DROP TABLE x"},
		{"--bigquery-table", "my-billing-project.ds"},
		{reconcileTable, "--tolerance", "lots"},
		{reconcileTable, "--compare", "list"},
		{reconcileTable, "--since", ""},
		{reconcileTable, "--since", "1h", "--until", "2h"},
	} {
		_, err := runUsage(t, api, "table", append([]string{"reconcile"}, args...)...)
		var ce *cliError
		if !errors.As(err, &ce) || ce.code != exitUsage {
			t.Errorf("%v: err = %v, want a usage error", args, err)
		}
	}
	if len(*queries) != 0 {
		t.Errorf("a query ran for invalid flags: %v", *queries)
	}
}
