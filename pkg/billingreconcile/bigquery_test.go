package billingreconcile

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

func testClient(url string) *Client {
	return &Client{HTTP: http.DefaultClient, Tokens: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "test-token"}), Endpoint: url}
}

func TestParseTable(t *testing.T) {
	good := []string{
		"my-billing-project.billing_export.gcp_billing_export_v1_0123AB_4567CD_89EF01",
		"abcdef.d.t",
		"a2345678901234567890123456789z.ds_1.gcp_billing_export_resource_v1_X",
	}
	for _, s := range good {
		if _, err := ParseTable(s); err != nil {
			t.Errorf("%q refused: %v", s, err)
		}
	}
	bad := []string{
		"", "proj.ds", "Proj-123.ds.t", "abc.ds.t", "my-project-.ds.t", "1project.ds.t",
		"example.com:proj.ds.t", "my-project.ds.t$20260101", "my-project.ds.t`; DROP TABLE x; --",
		"my-project.ds.t name", "my-project.ds-x.t", "my-project.ds.t.extra", "my-project.ds.t\n",
		"a23456789012345678901234567890z.ds.t",
	}
	for _, s := range bad {
		if _, err := ParseTable(s); err == nil {
			t.Errorf("%q accepted", s)
		}
	}
}

func TestResolveEndpoint(t *testing.T) {
	for _, ok := range []string{"", "https://bq.example.com", "http://127.0.0.1:9050", "http://localhost:1/"} {
		if _, err := ResolveEndpoint(ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"http://bq.example.com", "ftp://x", "https://u:p@x", "https://x?y=1", "not a url"} {
		if _, err := ResolveEndpoint(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestBuildQueryParameterizesEverything(t *testing.T) {
	tbl, err := ParseTable("my-billing-project.billing_export.gcp_billing_export_v1_X")
	if err != nil {
		t.Fatal(err)
	}
	evil := "Vertex AI' OR 1=1 --"
	w := Window{Since: time.Date(2026, 12, 20, 7, 30, 0, 0, time.UTC), Until: time.Date(2026, 12, 23, 7, 30, 0, 0, time.UTC)}
	q := BuildQuery(tbl, w, evil)
	for _, leaked := range []string{evil, "2026-12-20", "2026-12-23", LabelAccessPoint, LabelSurface} {
		if strings.Contains(q.SQL, leaked) {
			t.Errorf("query text contains %q; it must be a parameter", leaked)
		}
	}
	if !strings.Contains(q.SQL, "FROM `my-billing-project.billing_export.gcp_billing_export_v1_X`") {
		t.Errorf("table not quoted in the query:\n%s", q.SQL)
	}
	got := map[string]string{}
	for _, p := range q.Parameters {
		got[p.Name] = p.ParameterType.Type + "=" + p.Value.Value
		if !strings.Contains(q.SQL, "@"+p.Name) {
			t.Errorf("parameter %s is not used", p.Name)
		}
	}
	want := map[string]string{
		"since": "TIMESTAMP=2026-12-20T07:30:00Z", "until": "TIMESTAMP=2026-12-23T07:30:00Z",
		"access_point_key": "STRING=aiplex_access_point", "surface_key": "STRING=aiplex_surface", "service": "STRING=" + evil,
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("parameter %s = %q, want %q", k, got[k], v)
		}
	}
}

const schemaJSON = `"schema":{"fields":[{"name":"day"},{"name":"access_point"},{"name":"surface"},{"name":"currency"},{"name":"cost"},{"name":"credits"},{"name":"line_items"}]}`

func TestRunPollsAndPages(t *testing.T) {
	var posts, polls, pages atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			t.Errorf("no bearer token")
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/bigquery/v2/projects/job-project-1/queries":
			posts.Add(1)
			body, _ := io.ReadAll(r.Body)
			var req map[string]any
			if err := json.Unmarshal(body, &req); err != nil {
				t.Fatal(err)
			}
			if req["useLegacySql"] != false || req["parameterMode"] != "NAMED" || req["maximumBytesBilled"] != "1000000" {
				t.Errorf("request = %s", body)
			}
			if strings.Contains(req["query"].(string), "Vertex AI") {
				t.Errorf("service value interpolated into the query")
			}
			_, _ = io.WriteString(w, `{"jobComplete":false,"jobReference":{"projectId":"job-project-1","jobId":"job_1","location":"US"}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/bigquery/v2/projects/job-project-1/queries/job_1":
			if r.URL.Query().Get("location") != "US" {
				t.Errorf("location not passed: %s", r.URL.RawQuery)
			}
			if r.URL.Query().Get("pageToken") == "" {
				polls.Add(1)
				_, _ = io.WriteString(w, `{"jobComplete":true,"jobReference":{"projectId":"job-project-1","jobId":"job_1","location":"US"},`+schemaJSON+`,
"rows":[{"f":[{"v":"2026-12-20"},{"v":"ide"},{"v":"vertex-main"},{"v":"USD"},{"v":"1.25"},{"v":"-0.25"},{"v":"3"}]}],"pageToken":"p2"}`)
				return
			}
			pages.Add(1)
			_, _ = io.WriteString(w, `{"jobComplete":true,`+schemaJSON+`,
"rows":[{"f":[{"v":"2026-12-20"},{"v":null},{"v":null},{"v":"USD"},{"v":"9.5"},{"v":"0"},{"v":"7"}]}]}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := testClient(srv.URL)
	c.MaximumBytesBilled = 1000000
	tbl, _ := ParseTable("my-billing-project.ds.t")
	rows, err := c.Run(context.Background(), "job-project-1", BuildQuery(tbl, Window{Since: time.Unix(0, 0), Until: time.Unix(86400, 0)}, DefaultService))
	if err != nil {
		t.Fatal(err)
	}
	if posts.Load() != 1 || polls.Load() != 1 || pages.Load() != 1 || len(rows) != 2 {
		t.Fatalf("posts=%d polls=%d pages=%d rows=%d", posts.Load(), polls.Load(), pages.Load(), len(rows))
	}
	if rows[0].AccessPoint != "ide" || rows[0].Surface != "vertex-main" || rows[0].Unattributed || rows[0].Cost.FloatString(2) != "1.25" || rows[0].Credits.FloatString(2) != "-0.25" || rows[0].LineItems != 3 {
		t.Errorf("row 0 = %+v", rows[0])
	}
	if !rows[1].Unattributed || rows[1].Cost.FloatString(1) != "9.5" {
		t.Errorf("row 1 = %+v", rows[1])
	}
}

func TestRunBoundsPollsAndPages(t *testing.T) {
	for name, answer := range map[string]string{
		"polls": `{"jobComplete":false,"jobReference":{"jobId":"j"}}`,
		"pages": `{"jobComplete":true,"jobReference":{"jobId":"j"},` + schemaJSON + `,"rows":[],"pageToken":"more"}`,
	} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				_, _ = io.WriteString(w, answer)
			}))
			defer srv.Close()
			tbl, _ := ParseTable("my-billing-project.ds.t")
			_, err := testClient(srv.URL).Run(context.Background(), "my-billing-project", BuildQuery(tbl, Window{}, DefaultService))
			if err == nil || !strings.Contains(err.Error(), name) {
				t.Fatalf("err = %v", err)
			}
			if n := calls.Load(); n > MaxPolls+MaxPages+1 {
				t.Errorf("%d calls; the loop is not bounded", n)
			}
		})
	}
}

func TestRunRefusesBadAnswers(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
		want   string
	}{
		"http error":     {403, `{"error":{"message":"Access Denied: Table"}}`, "HTTP 403: Access Denied"},
		"job error":      {200, `{"jobComplete":true,"errors":[{"message":"Unrecognized name"}]}`, "Unrecognized name"},
		"missing column": {200, `{"jobComplete":true,"schema":{"fields":[{"name":"day"}]},"rows":[{"f":[{"v":"2026-12-20"}]}]}`, "no \"access_point\" column"},
		"null cost":      {200, `{"jobComplete":true,` + schemaJSON + `,"rows":[{"f":[{"v":"2026-12-20"},{"v":"a"},{"v":"s"},{"v":"USD"},{"v":null},{"v":"0"},{"v":"1"}]}]}`, "cost is missing"},
		"bad day":        {200, `{"jobComplete":true,` + schemaJSON + `,"rows":[{"f":[{"v":"yesterday"},{"v":"a"},{"v":"s"},{"v":"USD"},{"v":"1"},{"v":"0"},{"v":"1"}]}]}`, "not a date"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			tbl, _ := ParseTable("my-billing-project.ds.t")
			_, err := testClient(srv.URL).Run(context.Background(), "my-billing-project", BuildQuery(tbl, Window{}, DefaultService))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "test-token") {
				t.Fatal("token in error")
			}
		})
	}
}

func TestRunRefusesBadJobProject(t *testing.T) {
	tbl, _ := ParseTable("my-billing-project.ds.t")
	if _, err := testClient("http://127.0.0.1:1").Run(context.Background(), "../evil", BuildQuery(tbl, Window{}, DefaultService)); err == nil {
		t.Fatal("bad job project accepted")
	}
}
