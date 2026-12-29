package billingreconcile

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func runFixture(t *testing.T, status int) (*Client, Request) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status != 0 {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"error":{"message":"Access Denied: Project billing-project: User does not have bigquery.jobs.create permission"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"jobComplete":true,"schema":{"fields":[{"name":"day"},{"name":"access_point"},{"name":"surface"},{"name":"currency"},{"name":"cost"},{"name":"credits"},{"name":"line_items"}]},"rows":[
			{"f":[{"v":"2026-12-26"},{"v":"ide"},{"v":"main"},{"v":"USD"},{"v":"10"},{"v":"0"},{"v":"1"}]}]}`)
	}))
	t.Cleanup(srv.Close)
	tbl, err := ParseTable("billing-project.billing_export.gcp_billing_export_v1_X")
	if err != nil {
		t.Fatal(err)
	}
	req := Request{Table: tbl, Provider: "google", Since: now.Add(-72 * time.Hour), Until: now, Tolerance: mustTol(t, "2%"), Compare: CompareGross, Now: now}
	return testClient(srv.URL), req
}

func summaryOf(s usageledger.Summary, err error) Summarizer {
	return func(_ context.Context, provider string, since, until time.Time) (*usageledger.Summary, error) {
		if provider != "google" || !since.Equal(now.Add(-72*time.Hour)) || !until.Equal(now) {
			return nil, errors.New("unexpected summary query")
		}
		return &s, err
	}
}

func TestRunComparesAndNamesTheInputs(t *testing.T) {
	bq, req := runFixture(t, 0)
	g := group("2026-12-26", "ide", "main", 1, 0, cost("settled", "USD", "10000000", 6, 1))
	rep, err := Run(context.Background(), bq, summaryOf(usageledger.Summary{Groups: []usageledger.SummaryGroup{g}, RecordsScanned: 1}, nil), req)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK || rep.Table != "billing-project.billing_export.gcp_billing_export_v1_X" || rep.JobProject != "billing-project" || rep.Service != DefaultService ||
		rep.Since != "2026-12-26T09:00:00Z" || rep.LedgerRecordsScanned != 1 || len(rep.Rows) != 1 || rep.Rows[0].Status != StatusOK {
		t.Fatalf("report %+v", rep)
	}
}

func TestRunFailsClosed(t *testing.T) {
	bq, req := runFixture(t, 0)
	if _, err := Run(context.Background(), bq, summaryOf(usageledger.Summary{Truncated: true}, nil), req); !errors.Is(err, ErrSummaryTruncated) {
		t.Fatalf("truncated: %v", err)
	}
	if _, err := Run(context.Background(), bq, summaryOf(usageledger.Summary{}, errors.New("store down")), req); !errors.Is(err, ErrSummary) {
		t.Fatalf("summary error: %v", err)
	}
	lossy := usageledger.Summary{Completeness: &usageledger.SummaryCompleteness{KnownWriteFailures: 2}}
	rep, err := Run(context.Background(), bq, summaryOf(lossy, nil), req)
	if err != nil || rep.OK || !strings.Contains(strings.Join(rep.Notes, " "), "2 known write failures") {
		t.Fatalf("write failures: %v %+v", err, rep)
	}
	denied, req := runFixture(t, http.StatusForbidden)
	var apiErr *APIError
	if _, err := Run(context.Background(), denied, summaryOf(usageledger.Summary{}, nil), req); !errors.As(err, &apiErr) || apiErr.StatusCode != 403 || !strings.Contains(apiErr.Message, "bigquery.jobs.create") {
		t.Fatalf("denied: %v", err)
	}
}
