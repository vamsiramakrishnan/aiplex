// Package billingreconcile compares the AIPlex usage ledger with the Google
// Cloud Billing export in BigQuery, day by day, for each access point and
// surface that AIPlex stamped on its Vertex AI requests as Cloud Billing
// labels.
//
// The export is read with BigQuery REST v2 jobs.query. Every value that comes
// from a person (the window, the service, the label keys) is a query
// parameter. The table name cannot be a parameter in GoogleSQL, so it is
// checked against a strict pattern before it is placed in the query, quoted.
package billingreconcile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

// Cloud Billing label keys AIPlex stamps on Vertex AI requests.
const (
	LabelAccessPoint = "aiplex_access_point"
	LabelSurface     = "aiplex_surface"
)

// DefaultService is the Cloud Billing service description of Vertex AI. Rows
// of this service without AIPlex labels form the unattributed bucket.
const DefaultService = "Vertex AI"

const (
	defaultEndpoint = "https://bigquery.googleapis.com"
	queryScope      = "https://www.googleapis.com/auth/cloud-platform"
	// MaxPages bounds the result pages one reconciliation reads.
	MaxPages = 100
	// MaxPolls bounds how often an unfinished query is asked for again.
	// Each poll waits on the server (timeoutMs), not in this process.
	MaxPolls = 30
	// pollTimeoutMS is how long BigQuery may hold one request open.
	pollTimeoutMS = 10000
)

// tablePattern is project.dataset.table. A project ID is 6 to 30 lowercase
// letters, digits and hyphens, starts with a letter and does not end with a
// hyphen; domain-scoped projects (example.com:project) are not accepted.
// Dataset names are letters, digits and underscores. Table names here are
// letters, digits, underscores and hyphens: the billing export tables are
// gcp_billing_export_v1_... and gcp_billing_export_resource_v1_..., and
// decorators ($) or other characters are refused.
var tablePattern = regexp.MustCompile(`^([a-z][a-z0-9-]{4,28}[a-z0-9])\.([A-Za-z0-9_]+)\.([A-Za-z0-9_-]+)$`)

var projectPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)

// Table is a validated BigQuery table reference.
type Table struct{ Project, Dataset, Name string }

// ParseTable validates project.dataset.table strictly.
func ParseTable(raw string) (Table, error) {
	m := tablePattern.FindStringSubmatch(raw)
	if m == nil || len(m[2]) > 1024 || len(m[3]) > 1024 {
		return Table{}, fmt.Errorf("--bigquery-table must be project.dataset.table: a project ID of 6 to 30 lowercase letters, digits and hyphens, a dataset of letters, digits and underscores, and a table of letters, digits, underscores and hyphens")
	}
	return Table{Project: m[1], Dataset: m[2], Name: m[3]}, nil
}

// String is the table as it appears in the query, quoted.
func (t Table) String() string { return "`" + t.Project + "." + t.Dataset + "." + t.Name + "`" }

// Window is the half-open interval of usage_start_time [Since, Until).
type Window struct{ Since, Until time.Time }

// Query is the GoogleSQL statement and its named parameters.
type Query struct {
	SQL        string
	Parameters []QueryParameter
}

// QueryParameter is one BigQuery named query parameter.
type QueryParameter struct {
	Name          string         `json:"name"`
	ParameterType parameterType  `json:"parameterType"`
	Value         parameterValue `json:"parameterValue"`
}

type parameterType struct {
	Type string `json:"type"`
}

type parameterValue struct {
	Value string `json:"value"`
}

func param(name, typ, value string) QueryParameter {
	return QueryParameter{Name: name, ParameterType: parameterType{Type: typ}, Value: parameterValue{Value: value}}
}

// BuildQuery groups export rows per UTC day, access point label, surface
// label and currency. Rows of the service without either label are returned
// with both label columns null (the unattributed bucket). The table is the
// only value written into the text; everything else is a parameter.
func BuildQuery(t Table, w Window, service string) Query {
	sql := `SELECT
  FORMAT_DATE('%Y-%m-%d', DATE(usage_start_time, 'UTC')) AS day,
  (SELECT l.value FROM UNNEST(labels) AS l WHERE l.key = @access_point_key LIMIT 1) AS access_point,
  (SELECT l.value FROM UNNEST(labels) AS l WHERE l.key = @surface_key LIMIT 1) AS surface,
  currency,
  CAST(SUM(CAST(cost AS NUMERIC)) AS STRING) AS cost,
  CAST(SUM(IFNULL((SELECT SUM(CAST(c.amount AS NUMERIC)) FROM UNNEST(credits) AS c), 0)) AS STRING) AS credits,
  COUNT(*) AS line_items
FROM ` + t.String() + `
WHERE usage_start_time >= @since AND usage_start_time < @until
  AND (
    EXISTS(SELECT 1 FROM UNNEST(labels) AS l WHERE l.key IN (@access_point_key, @surface_key))
    OR service.description = @service
  )
GROUP BY day, access_point, surface, currency
ORDER BY day, access_point, surface, currency`
	return Query{SQL: sql, Parameters: []QueryParameter{
		param("since", "TIMESTAMP", w.Since.UTC().Format(time.RFC3339Nano)),
		param("until", "TIMESTAMP", w.Until.UTC().Format(time.RFC3339Nano)),
		param("access_point_key", "STRING", LabelAccessPoint),
		param("surface_key", "STRING", LabelSurface),
		param("service", "STRING", service),
	}}
}

// BilledRow is one group of export rows. AccessPoint and Surface are empty
// when the label was absent; Unattributed is true when both were.
type BilledRow struct {
	Day          string
	AccessPoint  string
	Surface      string
	Unattributed bool
	Currency     string
	Cost         *big.Rat
	Credits      *big.Rat
	LineItems    int64
}

// ErrUnreachable marks a request that got no answer from BigQuery.
var ErrUnreachable = errors.New("BigQuery did not answer")

// ErrNoToken marks a request for which the credentials gave no access token.
var ErrNoToken = errors.New("no access token from the Google credentials")

// APIError is a non-2xx answer of BigQuery. Message is Google's error text,
// bounded; it never holds a credential.
type APIError struct {
	StatusCode int
	Message    string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("BigQuery answered HTTP %d: %s", e.StatusCode, e.Message)
}

// Client runs queries through BigQuery REST v2. It holds no token itself;
// tokens are never logged, printed or placed in errors.
type Client struct {
	HTTP   *http.Client
	Tokens oauth2.TokenSource
	// QuotaProject, when set, is sent as x-goog-user-project.
	QuotaProject string
	// Endpoint replaces https://bigquery.googleapis.com (for tests). HTTP is
	// accepted only for loopback hosts.
	Endpoint string
	// MaximumBytesBilled, when positive, caps the bytes the query may bill.
	MaximumBytesBilled int64
}

// NewClient uses Application Default Credentials.
func NewClient(ctx context.Context, endpoint string) (*Client, error) {
	base, err := ResolveEndpoint(endpoint)
	if err != nil {
		return nil, err
	}
	creds, err := google.FindDefaultCredentials(ctx, queryScope)
	if err != nil {
		return nil, errors.New("no Application Default Credentials (run: gcloud auth application-default login)")
	}
	c := &Client{HTTP: &http.Client{Timeout: 60 * time.Second}, Tokens: creds.TokenSource, Endpoint: base}
	var meta struct {
		QuotaProject string `json:"quota_project_id"`
	}
	if len(creds.JSON) > 0 && json.Unmarshal(creds.JSON, &meta) == nil {
		c.QuotaProject = meta.QuotaProject
	}
	return c, nil
}

// ResolveEndpoint checks an endpoint override: a clean URL, HTTPS unless the
// host is loopback.
func ResolveEndpoint(override string) (string, error) {
	raw := strings.TrimRight(strings.TrimSpace(override), "/")
	if raw == "" {
		return defaultEndpoint, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(raw, " \t\r\n\\") {
		return "", errors.New("the BigQuery endpoint must be a clean http(s) URL")
	}
	host := u.Hostname()
	ip, perr := netip.ParseAddr(host)
	loopback := strings.EqualFold(host, "localhost") || (perr == nil && ip.IsLoopback())
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && loopback:
	default:
		return "", errors.New("the BigQuery endpoint must use https (http only for a loopback host)")
	}
	return raw, nil
}

type queryRequest struct {
	Query              string           `json:"query"`
	UseLegacySQL       bool             `json:"useLegacySql"`
	ParameterMode      string           `json:"parameterMode"`
	QueryParameters    []QueryParameter `json:"queryParameters"`
	TimeoutMS          int              `json:"timeoutMs"`
	MaximumBytesBilled string           `json:"maximumBytesBilled,omitempty"`
}

type queryResponse struct {
	JobComplete  *bool `json:"jobComplete"`
	JobReference struct {
		ProjectID string `json:"projectId"`
		JobID     string `json:"jobId"`
		Location  string `json:"location"`
	} `json:"jobReference"`
	Schema *struct {
		Fields []struct {
			Name string `json:"name"`
		} `json:"fields"`
	} `json:"schema"`
	Rows []struct {
		F []struct {
			V *string `json:"v"`
		} `json:"f"`
	} `json:"rows"`
	PageToken string `json:"pageToken"`
	Errors    []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

// Run executes q as a job in jobProject and returns the grouped rows. An
// unfinished job is polled at most MaxPolls times and at most MaxPages pages
// are read; past either bound Run fails rather than return partial totals.
func (c *Client) Run(ctx context.Context, jobProject string, q Query) ([]BilledRow, error) {
	if !projectPattern.MatchString(jobProject) {
		return nil, errors.New("the job project must be a project ID of 6 to 30 lowercase letters, digits and hyphens")
	}
	base, err := ResolveEndpoint(c.Endpoint)
	if err != nil {
		return nil, err
	}
	req := queryRequest{Query: q.SQL, UseLegacySQL: false, ParameterMode: "NAMED", QueryParameters: q.Parameters, TimeoutMS: pollTimeoutMS}
	if c.MaximumBytesBilled > 0 {
		req.MaximumBytesBilled = strconv.FormatInt(c.MaximumBytesBilled, 10)
	}
	var resp queryResponse
	if err := c.call(ctx, http.MethodPost, base+"/bigquery/v2/projects/"+url.PathEscape(jobProject)+"/queries", req, &resp); err != nil {
		return nil, err
	}
	var fields []string
	var out []BilledRow
	polls, pages := 0, 0
	for {
		if len(resp.Errors) > 0 {
			return nil, fmt.Errorf("BigQuery query failed: %s", truncate(resp.Errors[0].Message, 300))
		}
		complete := resp.JobComplete != nil && *resp.JobComplete
		if complete {
			if resp.Schema != nil && fields == nil {
				for _, f := range resp.Schema.Fields {
					fields = append(fields, f.Name)
				}
			}
			pages++
			rows, err := decodeRows(fields, resp.Rows)
			if err != nil {
				return nil, err
			}
			out = append(out, rows...)
			if resp.PageToken == "" {
				return out, nil
			}
			if pages >= MaxPages {
				return nil, fmt.Errorf("BigQuery result has more than %d pages; narrow the window with --since/--until", MaxPages)
			}
		} else {
			polls++
			if polls > MaxPolls {
				return nil, fmt.Errorf("BigQuery job did not finish after %d polls; try again or narrow the window", MaxPolls)
			}
		}
		ref := resp.JobReference
		if ref.JobID == "" {
			return nil, errors.New("BigQuery answered without a job reference; cannot read the rest of the result")
		}
		v := url.Values{}
		v.Set("timeoutMs", strconv.Itoa(pollTimeoutMS))
		if ref.Location != "" {
			v.Set("location", ref.Location)
		}
		if complete {
			v.Set("pageToken", resp.PageToken)
		}
		project := ref.ProjectID
		if project == "" {
			project = jobProject
		}
		next := queryResponse{}
		u := base + "/bigquery/v2/projects/" + url.PathEscape(project) + "/queries/" + url.PathEscape(ref.JobID) + "?" + v.Encode()
		if err := c.call(ctx, http.MethodGet, u, nil, &next); err != nil {
			return nil, err
		}
		if next.JobReference.JobID == "" {
			next.JobReference = ref
		}
		resp = next
	}
}

func decodeRows(fields []string, rows []struct {
	F []struct {
		V *string `json:"v"`
	} `json:"f"`
}) ([]BilledRow, error) {
	if len(rows) == 0 {
		return nil, nil
	}
	idx := map[string]int{}
	for i, f := range fields {
		idx[f] = i
	}
	for _, need := range []string{"day", "access_point", "surface", "currency", "cost", "credits", "line_items"} {
		if _, ok := idx[need]; !ok {
			return nil, fmt.Errorf("BigQuery result has no %q column", need)
		}
	}
	out := make([]BilledRow, 0, len(rows))
	for n, r := range rows {
		get := func(name string) *string {
			i := idx[name]
			if i >= len(r.F) {
				return nil
			}
			return r.F[i].V
		}
		str := func(name string) string {
			if p := get(name); p != nil {
				return *p
			}
			return ""
		}
		row := BilledRow{Day: str("day"), AccessPoint: str("access_point"), Surface: str("surface"), Currency: str("currency")}
		row.Unattributed = get("access_point") == nil && get("surface") == nil
		if _, err := time.Parse("2006-01-02", row.Day); err != nil {
			return nil, fmt.Errorf("BigQuery row %d: day %q is not a date", n+1, row.Day)
		}
		if row.Currency == "" {
			return nil, fmt.Errorf("BigQuery row %d has no currency", n+1)
		}
		cost, ok := parseDecimal(get("cost"))
		if !ok {
			return nil, fmt.Errorf("BigQuery row %d: cost is missing or not a number", n+1)
		}
		credits, ok := parseDecimal(get("credits"))
		if !ok {
			return nil, fmt.Errorf("BigQuery row %d: credits is missing or not a number", n+1)
		}
		row.Cost, row.Credits = cost, credits
		if p := get("line_items"); p != nil {
			row.LineItems, _ = strconv.ParseInt(*p, 10, 64)
		}
		out = append(out, row)
	}
	return out, nil
}

func parseDecimal(p *string) (*big.Rat, bool) {
	if p == nil {
		return nil, false
	}
	r, ok := new(big.Rat).SetString(strings.TrimSpace(*p))
	return r, ok
}

func (c *Client) call(ctx context.Context, method, u string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.QuotaProject != "" {
		req.Header.Set("x-goog-user-project", c.QuotaProject)
	}
	if c.Tokens == nil {
		return errors.New("no credentials for BigQuery")
	}
	tok, err := c.Tokens.Token()
	if err != nil {
		return fmt.Errorf("cannot obtain an access token from Application Default Credentials: %w", ErrNoToken)
	}
	tok.SetAuthHeader(req)
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 60 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("BigQuery %s %s: %v: %w", method, redact(u), err, ErrUnreachable)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return fmt.Errorf("BigQuery %s %s: reading the answer: %v", method, redact(u), err)
	}
	if resp.StatusCode/100 != 2 {
		var ge struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		msg := http.StatusText(resp.StatusCode)
		if json.Unmarshal(data, &ge) == nil && ge.Error.Message != "" {
			msg = ge.Error.Message
		}
		return &APIError{StatusCode: resp.StatusCode, Message: truncate(msg, 300)}
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("BigQuery answer is not the expected JSON: %v", err)
	}
	return nil
}

func redact(u string) string {
	if i := strings.Index(u, "?"); i >= 0 {
		return u[:i]
	}
	return u
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
