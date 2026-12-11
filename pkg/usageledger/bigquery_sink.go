package usageledger

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

const (
	bigqueryDefaultEndpoint = "https://bigquery.googleapis.com"
	bigqueryInsertAllScope  = "https://www.googleapis.com/auth/bigquery.insertdata"

	defaultBQQueueCapacity  = 4096
	defaultBQBatchSize      = 100
	defaultBQFlushInterval  = time.Second
	defaultBQRequestTimeout = 5 * time.Second
	maxBQResponseBytes      = 1 << 20
)

// BigQuerySinkConfig configures the optional async bounded BigQuery REST v2
// streaming sink. When Enabled is false, NewBigQuerySink returns (nil, nil).
type BigQuerySinkConfig struct {
	Enabled          bool               `json:"enabled"`
	ProjectID        string             `json:"project_id,omitempty"`
	DatasetID        string             `json:"dataset_id,omitempty"`
	TableID          string             `json:"table_id,omitempty"`
	EndpointOverride string             `json:"endpoint_override,omitempty"`
	QueueCapacity    int                `json:"queue_capacity,omitempty"`
	BatchSize        int                `json:"batch_size,omitempty"`
	FlushInterval    time.Duration      `json:"flush_interval,omitempty"`
	RequestTimeout   time.Duration      `json:"request_timeout,omitempty"`
	CredentialsJSON  string             `json:"-"`
	TokenSource      oauth2.TokenSource `json:"-"`
	HTTPClient       *http.Client       `json:"-"`
}

// BigQuerySinkMetrics holds atomic export counters for BigQuerySink.
type BigQuerySinkMetrics struct {
	Queued      int64 `json:"queued"`
	Exported    int64 `json:"exported"`
	Dropped     int64 `json:"dropped"`
	Failed      int64 `json:"failed"`
	BatchesSent int64 `json:"batches_sent"`
}

// BigQueryRow is the strictly metadata-only row exported to BigQuery.
// Unknown counters and costs stay nil/omitted, never zero, and prompts,
// response bodies, headers, and secrets are never included.
type BigQueryRow struct {
	TenantID          string            `json:"tenant_id"`
	ID                string            `json:"id"`
	StartedAt         string            `json:"started_at"`
	FinishedAt        string            `json:"finished_at"`
	LatencyMS         int64             `json:"latency_ms"`
	LatencyKnown      bool              `json:"latency_known,omitempty"`
	Plane             string            `json:"plane"`
	Provider          string            `json:"provider,omitempty"`
	ResourceID        string            `json:"resource_id,omitempty"`
	Operation         string            `json:"operation,omitempty"`
	ModelID           string            `json:"model_id,omitempty"`
	ToolName          string            `json:"tool_name,omitempty"`
	SkillName         string            `json:"skill_name,omitempty"`
	PrincipalID       string            `json:"principal_id,omitempty"`
	ActorID           string            `json:"actor_id,omitempty"`
	ClientID          string            `json:"client_id,omitempty"`
	AccessPointID     string            `json:"access_point_id,omitempty"`
	CallerKind        string            `json:"caller_kind,omitempty"`
	RequestID         string            `json:"request_id,omitempty"`
	TraceID           string            `json:"trace_id,omitempty"`
	BillingTier       string            `json:"billing_tier"`
	WorkflowLoop      string            `json:"workflow_loop"`
	ActorOrigin       string            `json:"actor_origin"`
	Status            string            `json:"status"`
	Source            string            `json:"source"`
	ErrorClass        string            `json:"error_class,omitempty"`
	Requests          int64             `json:"requests"`
	InputTokens       *int64            `json:"input_tokens,omitempty"`
	OutputTokens      *int64            `json:"output_tokens,omitempty"`
	CacheReadTokens   *int64            `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens  *int64            `json:"cache_write_tokens,omitempty"`
	ReasoningTokens   *int64            `json:"reasoning_tokens,omitempty"`
	TotalTokens       *int64            `json:"total_tokens,omitempty"`
	CostBasis         string            `json:"cost_basis"`
	CostCurrency      string            `json:"cost_currency,omitempty"`
	CostAmount        string            `json:"cost_amount,omitempty"`
	CostScale         uint8             `json:"cost_scale,omitempty"`
	CostDecimal       string            `json:"cost_decimal,omitempty"`
	GrossCostUSD      string            `json:"gross_cost_usd,omitempty"`
	NetCostUSD        string            `json:"net_cost_usd,omitempty"`
	DiscountID        string            `json:"discount_id,omitempty"`
	DiscountPct       string            `json:"discount_pct,omitempty"`
	ToolCallsAccepted *int64            `json:"tool_calls_accepted,omitempty"`
	ToolCallsModified *int64            `json:"tool_calls_modified,omitempty"`
	ToolCallsRejected *int64            `json:"tool_calls_rejected,omitempty"`
	PRCorrelationID   string            `json:"pr_correlation_id,omitempty"`
	PRState           string            `json:"pr_state,omitempty"`
	Tags              map[string]string `json:"tags,omitempty"`
	BudgetIDs         []string          `json:"budget_ids,omitempty"`
}

// BuildBigQueryRow projects a usageledger.Record into a strictly metadata-only
// BigQueryRow without sharing mutable pointers, maps, or slices.
func BuildBigQueryRow(rec Record) BigQueryRow {
	row := BigQueryRow{
		TenantID:      rec.TenantID,
		ID:            rec.ID,
		StartedAt:     rec.StartedAt.UTC().Format(time.RFC3339Nano),
		FinishedAt:    rec.FinishedAt.UTC().Format(time.RFC3339Nano),
		LatencyMS:     rec.LatencyMS,
		LatencyKnown:  rec.LatencyKnown,
		Plane:         rec.Plane,
		Provider:      rec.Provider,
		ResourceID:    rec.ResourceID,
		Operation:     rec.Operation,
		ModelID:       rec.ModelID,
		ToolName:      rec.ToolName,
		SkillName:     rec.SkillName,
		PrincipalID:   rec.PrincipalID,
		ActorID:       rec.ActorID,
		ClientID:      rec.ClientID,
		AccessPointID: rec.AccessPointID,
		CallerKind:    rec.CallerKind,
		RequestID:     rec.RequestID,
		TraceID:       rec.TraceID,
		BillingTier:   rec.EffectiveBillingTier(),
		WorkflowLoop:  rec.EffectiveWorkflowLoop(),
		ActorOrigin:   rec.EffectiveActorOrigin(),
		Status:        rec.Status,
		Source:        rec.Source,
		ErrorClass:    rec.ErrorClass,
		Requests:      rec.Requests,
		CostBasis:     rec.Cost.Basis,
		GrossCostUSD:  rec.GrossCostUSD,
		NetCostUSD:    rec.NetCostUSD,
		DiscountID:    rec.DiscountID,
		DiscountPct:   rec.DiscountPct,
	}
	if row.CostBasis == "" {
		row.CostBasis = BasisUnknown
	}
	if row.CostBasis != BasisUnknown {
		row.CostCurrency = rec.Cost.Currency
		row.CostAmount = rec.Cost.Amount
		row.CostScale = rec.Cost.Scale
		if dec, ok := DecimalString(rec.Cost.Amount, rec.Cost.Scale); ok {
			row.CostDecimal = dec
		}
	}
	if rec.Usage != nil {
		row.InputTokens = copyInt64Ptr(rec.Usage.InputTokens)
		row.OutputTokens = copyInt64Ptr(rec.Usage.OutputTokens)
		row.CacheReadTokens = copyInt64Ptr(rec.Usage.CacheReadTokens)
		row.CacheWriteTokens = copyInt64Ptr(rec.Usage.CacheWriteTokens)
		row.ReasoningTokens = copyInt64Ptr(rec.Usage.ReasoningTokens)
		row.TotalTokens = copyInt64Ptr(rec.Usage.TotalTokens)
	}
	if rec.Productivity != nil {
		row.ToolCallsAccepted = copyInt64Ptr(rec.Productivity.ToolCallsAccepted)
		row.ToolCallsModified = copyInt64Ptr(rec.Productivity.ToolCallsModified)
		row.ToolCallsRejected = copyInt64Ptr(rec.Productivity.ToolCallsRejected)
		row.PRCorrelationID = rec.Productivity.PRCorrelationID
		row.PRState = rec.Productivity.PRState
	}
	if len(rec.Tags) > 0 {
		row.Tags = cloneLabels(rec.Tags)
	}
	if len(rec.BudgetIDs) > 0 {
		row.BudgetIDs = append([]string(nil), rec.BudgetIDs...)
	}
	return row
}

// BigQuerySink streams metadata-only usage rows to BigQuery REST v2 insertAll
// on a bounded background queue without blocking inference callers.
type BigQuerySink struct {
	insertURL      string
	client         *http.Client
	tokens         oauth2.TokenSource
	batchSize      int
	flushInterval  time.Duration
	requestTimeout time.Duration

	queue chan BigQueryRow
	done  chan struct{}

	mu     sync.RWMutex
	closed bool

	queued       atomic.Int64
	exported     atomic.Int64
	DroppedTotal atomic.Int64
	failed       atomic.Int64
	batchesSent  atomic.Int64
}

// NewBigQuerySink validates cfg fail-closed and starts the background exporter.
// When cfg.Enabled is false, it returns (nil, nil).
func NewBigQuerySink(ctx context.Context, cfg BigQuerySinkConfig) (*BigQuerySink, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	if !validBQIdentifier(cfg.ProjectID, true) || !validBQIdentifier(cfg.DatasetID, false) || !validBQIdentifier(cfg.TableID, false) {
		return nil, invalid("bigquery sink requires valid project_id, dataset_id and table_id")
	}
	baseURL, originURL, allowLoopback, err := resolveBQEndpoint(cfg.EndpointOverride)
	if err != nil {
		return nil, err
	}
	queueCap, batchSize, flushInterval, reqTimeout := normalizeBQBounds(cfg)
	client, err := buildBQHTTPClient(cfg.HTTPClient, originURL, allowLoopback, reqTimeout)
	if err != nil {
		return nil, err
	}
	tokens, err := resolveBQTokenSource(ctx, cfg, allowLoopback)
	if err != nil {
		return nil, err
	}
	insertURL := fmt.Sprintf("%s/bigquery/v2/projects/%s/datasets/%s/tables/%s/insertAll",
		baseURL, url.PathEscape(cfg.ProjectID), url.PathEscape(cfg.DatasetID), url.PathEscape(cfg.TableID))
	s := &BigQuerySink{
		insertURL:      insertURL,
		client:         client,
		tokens:         tokens,
		batchSize:      batchSize,
		flushInterval:  flushInterval,
		requestTimeout: reqTimeout,
		queue:          make(chan BigQueryRow, queueCap),
		done:           make(chan struct{}),
	}
	go s.run()
	return s, nil
}

func validBQIdentifier(v string, allowProjectPunct bool) bool {
	if v == "" || len(v) > 128 || strings.Contains(v, "..") {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		isCommon := c == '_' || c == '-'
		isProjectExtra := allowProjectPunct && (c == '.' || c == ':')
		if i == 0 && !isAlphaNum && c != '_' {
			return false
		}
		if !isAlphaNum && !isCommon && !isProjectExtra {
			return false
		}
	}
	return true
}

func resolveBQEndpoint(override string) (baseURL, originURL string, allowLoopback bool, err error) {
	raw := strings.TrimRight(strings.TrimSpace(override), "/")
	if raw == "" {
		return bigqueryDefaultEndpoint, bigqueryDefaultEndpoint, false, nil
	}
	if strings.ContainsAny(raw, " \t\r\n\\?#") {
		return "", "", false, invalid("bigquery endpoint_override must be a clean http(s) URL")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", "", false, invalid("bigquery endpoint_override must be a clean http(s) URL")
	}
	host := u.Hostname()
	ip, parseErr := netip.ParseAddr(host)
	isLoopback := strings.EqualFold(host, "localhost") || (parseErr == nil && ip.IsLoopback())
	switch u.Scheme {
	case "https":
	case "http":
		if !isLoopback {
			return "", "", false, invalid("bigquery endpoint_override requires https unless loopback")
		}
	default:
		return "", "", false, invalid("bigquery endpoint_override scheme must be http or https")
	}
	return raw, u.Scheme + "://" + u.Host, isLoopback, nil
}

func normalizeBQBounds(cfg BigQuerySinkConfig) (queueCap, batchSize int, flushInterval, reqTimeout time.Duration) {
	queueCap = cfg.QueueCapacity
	if queueCap <= 0 {
		queueCap = defaultBQQueueCapacity
	}
	batchSize = cfg.BatchSize
	if batchSize <= 0 {
		batchSize = defaultBQBatchSize
	}
	flushInterval = cfg.FlushInterval
	if flushInterval <= 0 {
		flushInterval = defaultBQFlushInterval
	}
	reqTimeout = cfg.RequestTimeout
	if reqTimeout <= 0 {
		reqTimeout = defaultBQRequestTimeout
	}
	return queueCap, batchSize, flushInterval, reqTimeout
}

func buildBQHTTPClient(custom *http.Client, originURL string, allowLoopback bool, timeout time.Duration) (*http.Client, error) {
	pol := endpointpolicy.Config{
		AllowedOrigins: []string{originURL},
		AllowLoopback:  allowLoopback,
		Timeout:        timeout,
	}
	if custom != nil {
		if _, err := endpointpolicy.New(pol); err != nil {
			return nil, fmt.Errorf("bigquery endpoint policy: %w", err)
		}
		c := *custom
		if c.Timeout <= 0 {
			c.Timeout = timeout
		}
		if c.CheckRedirect == nil {
			c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		}
		return &c, nil
	}
	client, err := endpointpolicy.NewClient(pol)
	if err != nil {
		return nil, fmt.Errorf("bigquery endpoint policy: %w", err)
	}
	return client, nil
}

func resolveBQTokenSource(ctx context.Context, cfg BigQuerySinkConfig, allowLoopback bool) (oauth2.TokenSource, error) {
	if cfg.TokenSource != nil {
		return cfg.TokenSource, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if cfg.CredentialsJSON != "" {
		return credentialsFromJSON(ctx, []byte(cfg.CredentialsJSON))
	}
	creds, err := google.FindDefaultCredentials(ctx, bigqueryInsertAllScope)
	if err == nil {
		return creds.TokenSource, nil
	}
	if allowLoopback {
		return nil, nil
	}
	return nil, fmt.Errorf("bigquery sink requires Application Default Credentials or credentials_json")
}

func credentialsFromJSON(ctx context.Context, raw []byte) (oauth2.TokenSource, error) {
	var header struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &header); err != nil || header.Type == "" {
		return nil, fmt.Errorf("bigquery credentials_json must be a valid credential JSON object")
	}
	var credType google.CredentialsType
	switch header.Type {
	case string(google.ServiceAccount):
		credType = google.ServiceAccount
	case string(google.AuthorizedUser):
		credType = google.AuthorizedUser
	default:
		return nil, fmt.Errorf("bigquery credentials_json type %q is not supported", header.Type)
	}
	creds, err := google.CredentialsFromJSONWithType(ctx, raw, credType, bigqueryInsertAllScope)
	if err != nil {
		return nil, fmt.Errorf("bigquery credentials_json could not be loaded")
	}
	return creds.TokenSource, nil
}

// Enqueue queues rec for async BigQuery export without blocking. If the queue
// is full or the sink is closed, DroppedTotal is incremented and false is returned.
func (s *BigQuerySink) Enqueue(rec Record) bool {
	if s == nil {
		return false
	}
	row := BuildBigQueryRow(rec)
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		s.DroppedTotal.Add(1)
		return false
	}
	select {
	case s.queue <- row:
		s.queued.Add(1)
		return true
	default:
		s.DroppedTotal.Add(1)
		return false
	}
}

// Metrics returns an atomic snapshot of BigQuerySink queue and export counters.
func (s *BigQuerySink) Metrics() BigQuerySinkMetrics {
	if s == nil {
		return BigQuerySinkMetrics{}
	}
	return BigQuerySinkMetrics{
		Queued:      s.queued.Load(),
		Exported:    s.exported.Load(),
		Dropped:     s.DroppedTotal.Load(),
		Failed:      s.failed.Load(),
		BatchesSent: s.batchesSent.Load(),
	}
}

// Close closes the queue and waits for queued rows to flush or ctx to expire.
func (s *BigQuerySink) Close(ctx context.Context) error {
	if s == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.mu.Lock()
	if !s.closed {
		s.closed = true
		close(s.queue)
	}
	s.mu.Unlock()
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *BigQuerySink) run() {
	defer close(s.done)
	ticker := time.NewTicker(s.flushInterval)
	defer ticker.Stop()

	batch := make([]BigQueryRow, 0, s.batchSize)
	flush := func() {
		if len(batch) == 0 {
			return
		}
		s.sendBatch(batch)
		batch = batch[:0]
	}
	for {
		select {
		case row, ok := <-s.queue:
			if !ok {
				flush()
				return
			}
			batch = append(batch, row)
			if len(batch) >= s.batchSize {
				flush()
			}
		case <-ticker.C:
			flush()
		}
	}
}

type bqInsertAllRequest struct {
	Kind                string             `json:"kind"`
	SkipInvalidRows     bool               `json:"skipInvalidRows"`
	IgnoreUnknownValues bool               `json:"ignoreUnknownValues"`
	Rows                []bqInsertAllEntry `json:"rows"`
}

type bqInsertAllEntry struct {
	InsertID string      `json:"insertId"`
	JSON     BigQueryRow `json:"json"`
}

type bqInsertAllResponse struct {
	InsertErrors []struct {
		Index int `json:"index"`
	} `json:"insertErrors"`
}

func (s *BigQuerySink) sendBatch(batch []BigQueryRow) {
	entries := make([]bqInsertAllEntry, len(batch))
	for i, row := range batch {
		entries[i] = bqInsertAllEntry{InsertID: row.ID, JSON: row}
	}
	payload, err := json.Marshal(bqInsertAllRequest{
		Kind: "bigquery#tableDataInsertAllRequest",
		Rows: entries,
	})
	if err != nil {
		s.failed.Add(int64(len(batch)))
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), s.requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.insertURL, bytes.NewReader(payload))
	if err != nil {
		s.failed.Add(int64(len(batch)))
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if s.tokens != nil {
		tok, err := s.tokens.Token()
		if err != nil {
			s.failed.Add(int64(len(batch)))
			return
		}
		tok.SetAuthHeader(req)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		s.failed.Add(int64(len(batch)))
		return
	}
	defer func() { _ = resp.Body.Close() }()
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxBQResponseBytes))
	s.batchesSent.Add(1)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || readErr != nil {
		s.failed.Add(int64(len(batch)))
		return
	}
	failedRows := countBQInsertErrors(body, len(batch))
	s.failed.Add(failedRows)
	s.exported.Add(int64(len(batch)) - failedRows)
}

func countBQInsertErrors(body []byte, batchLen int) int64 {
	if len(bytes.TrimSpace(body)) == 0 {
		return 0
	}
	var parsed bqInsertAllResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return int64(batchLen)
	}
	if len(parsed.InsertErrors) == 0 {
		return 0
	}
	seen := make(map[int]struct{}, len(parsed.InsertErrors))
	for _, ie := range parsed.InsertErrors {
		if ie.Index >= 0 && ie.Index < batchLen {
			seen[ie.Index] = struct{}{}
		}
	}
	if len(seen) == 0 {
		return int64(batchLen)
	}
	return int64(len(seen))
}

// BigQueryTeeStore wraps a primary usageledger.Store and mirrors accepted
// Append records asynchronously into an optional BigQuerySink.
type BigQueryTeeStore struct {
	inner Store
	sink  *BigQuerySink
}

// NewBigQueryTeeStore returns a Store that writes to inner first and enqueues
// succeeded records to sink without blocking.
func NewBigQueryTeeStore(inner Store, sink *BigQuerySink) *BigQueryTeeStore {
	return &BigQueryTeeStore{inner: inner, sink: sink}
}

func (t *BigQueryTeeStore) Append(ctx context.Context, r Record) error {
	if t == nil || t.inner == nil {
		return invalid("usage ledger store required")
	}
	if err := t.inner.Append(ctx, r); err != nil {
		return err
	}
	if t.sink != nil {
		t.sink.Enqueue(r)
	}
	return nil
}

func (t *BigQueryTeeStore) Get(ctx context.Context, tenant, id string) (Record, error) {
	if t == nil || t.inner == nil {
		return Record{}, invalid("usage ledger store required")
	}
	return t.inner.Get(ctx, tenant, id)
}

func (t *BigQueryTeeStore) List(ctx context.Context, tenant string, q Query) (Page, error) {
	if t == nil || t.inner == nil {
		return Page{}, invalid("usage ledger store required")
	}
	return t.inner.List(ctx, tenant, q)
}

// BackfillCost forwards cost backfill requests to the underlying store if it
// implements CostBackfiller, returning ErrBackfillUnsupported otherwise.
func (t *BigQueryTeeStore) BackfillCost(ctx context.Context, tenant, id string, cost Cost) (bool, error) {
	if t == nil || t.inner == nil {
		return false, ErrBackfillUnsupported
	}
	bf, ok := t.inner.(CostBackfiller)
	if !ok {
		return false, ErrBackfillUnsupported
	}
	return bf.BackfillCost(ctx, tenant, id, cost)
}

var (
	_ Store          = (*BigQueryTeeStore)(nil)
	_ CostBackfiller = (*BigQueryTeeStore)(nil)
)
