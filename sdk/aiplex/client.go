// Package aiplex provides a Go SDK for the AIPlex control plane API.
//
// Usage:
//
//	c := aiplex.NewClient("https://aiplex.example.com")
//	c.SetToken("eyJhbGci...")
//
//	instances, err := c.ListInstances(ctx, &aiplex.ListInstancesOpts{Plane: "mcplex"})
//
// The default client does not follow redirects, because a followed redirect
// could carry the token to the redirect target. The API never redirects, so a
// 301, 302, 303, 307 or 308 answer is a wrong URL or a proxy that rewrites
// requests, and returns an *Error with code "redirect_refused" (RedirectRefusedCode),
// the status, and only the scheme and host of the Location. A 304 is not a
// redirect and returns the usual error. If you replace Client.HTTPClient, its
// redirect policy (CheckRedirect) is yours: the SDK does not change it.
package aiplex

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// ClientOption configures a Client created by NewClient or NewClientFromEnv.
type ClientOption func(*Client)

// WithToken sets the initial bearer token for authentication.
func WithToken(token string) ClientOption {
	return func(c *Client) { c.SetToken(token) }
}

// WithHTTPClient replaces the underlying HTTP client. Its redirect policy
// (CheckRedirect) is preserved as supplied.
func WithHTTPClient(hc *http.Client) ClientOption {
	return func(c *Client) {
		if hc != nil {
			c.HTTPClient = hc
		}
	}
}

// WithTimeout sets the timeout on the client's HTTPClient. If HTTPClient is
// nil, a new no-redirect HTTP client with that timeout is created.
func WithTimeout(d time.Duration) ClientOption {
	return func(c *Client) {
		if c.HTTPClient == nil {
			c.HTTPClient = NewNoRedirectHTTPClient(d)
			return
		}
		cp := *c.HTTPClient
		cp.Timeout = d
		c.HTTPClient = &cp
	}
}

// WithUserAgent overrides the User-Agent header sent on API requests.
func WithUserAgent(ua string) ClientOption {
	return func(c *Client) {
		if ua := strings.TrimSpace(ua); ua != "" {
			c.userAgent = ua
		}
	}
}

// Client is an AIPlex API client. SetToken may be called concurrently with
// in-flight requests.
type Client struct {
	BaseURL    string
	HTTPClient *http.Client
	tokenMu    sync.RWMutex
	token      string
	userAgent  string
}

// NewClient creates a new AIPlex SDK client. Optional ClientOptions customize
// authentication, timeouts, HTTP transport, or user agent.
func NewClient(baseURL string, opts ...ClientOption) *Client {
	c := &Client{
		BaseURL:    strings.TrimRight(baseURL, "/"),
		HTTPClient: NewNoRedirectHTTPClient(30 * time.Second),
		userAgent:  "aiplex-sdk-go/0.1.0",
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

// NewClientFromEnv builds a Client from AIPLEX_URL (required) and AIPLEX_TOKEN
// (optional). Caller-supplied opts override environment defaults. Returns
// *InputError when AIPLEX_URL is missing or not a valid http(s) URL.
func NewClientFromEnv(opts ...ClientOption) (*Client, error) {
	baseURL := strings.TrimSpace(os.Getenv("AIPLEX_URL"))
	if baseURL == "" {
		return nil, inputErr("AIPLEX_URL is not set")
	}
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, inputErr("AIPLEX_URL must be an http or https URL")
	}
	allOpts := make([]ClientOption, 0, len(opts)+1)
	if tok := strings.TrimSpace(os.Getenv("AIPLEX_TOKEN")); tok != "" {
		allOpts = append(allOpts, WithToken(tok))
	}
	allOpts = append(allOpts, opts...)
	return NewClient(baseURL, allOpts...), nil
}

// NoFollowRedirects is the CheckRedirect function of the default client. It
// returns the redirect answer itself instead of following it: Go keeps the
// Authorization header when a redirect goes to another port or subdomain of
// the same host, and the API never redirects, so a redirect means the client
// is aimed at the wrong place. The CLI's health probes use it too.
func NoFollowRedirects(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

// NewNoRedirectHTTPClient returns an HTTP client for requests that carry a
// credential: it never follows a redirect, and it never fails with an error
// that quotes an unparseable Location. The SDK's default client and the CLI's
// sign-in, token and health requests all use it, so there is one
// implementation of the rule.
func NewNoRedirectHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, CheckRedirect: NoFollowRedirects, Transport: redirectGuard{}}
}

// redirectGuard drops a Location header that does not parse. net/http would
// otherwise fail the request with an error quoting the whole Location, query
// included, before CheckRedirect is consulted.
type redirectGuard struct{ base http.RoundTripper }

func (g redirectGuard) RoundTrip(req *http.Request) (*http.Response, error) {
	base := g.base
	if base == nil {
		base = http.DefaultTransport
	}
	resp, err := base.RoundTrip(req)
	if err == nil && isRedirectStatus(resp.StatusCode) {
		if loc := resp.Header.Get("Location"); loc != "" {
			if _, perr := url.Parse(loc); perr != nil {
				resp.Header.Del("Location")
			}
		}
	}
	return resp, err
}

// RedirectRefusedCode is the Error.Code of a redirect the client refused. The
// Python and TypeScript SDKs use the same string.
const RedirectRefusedCode = "redirect_refused"

func isRedirectStatus(code int) bool {
	switch code {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	}
	return false
}

// maxHostLength is the longest DNS name; a longer "host" is not shown.
const maxHostLength = 253

// RefusedRedirect returns the error for a redirect answer (301, 302, 303, 307
// or 308), or nil when resp is not one. A 304 or other 3xx is not a redirect
// to follow. The error names only the scheme and host of the Location, never
// its path or query, which can carry a token; a missing, unparseable or
// host-less Location, or a host longer than a DNS name, is reported as "no
// usable Location". requested resolves a relative Location and may be nil.
func RefusedRedirect(requested *url.URL, resp *http.Response) error {
	if !isRedirectStatus(resp.StatusCode) {
		return nil
	}
	return redirectRefused(requested, resp)
}

// redirectRefused builds the error for a redirect answer.
func redirectRefused(requested *url.URL, resp *http.Response) error {
	msg := fmt.Sprintf("the API answered %d with a redirect and the client does not follow redirects, because it would send the credentials to the redirect target", resp.StatusCode)
	target := ""
	if loc := resp.Header.Get("Location"); loc != "" {
		if u, err := url.Parse(loc); err == nil {
			if requested != nil {
				u = requested.ResolveReference(u)
			}
			if u.Scheme != "" && u.Host != "" && len(u.Host) <= maxHostLength {
				target = u.Scheme + "://" + u.Host
			}
		}
	}
	if target != "" {
		msg += " to " + target
	} else {
		msg += " (the answer has no usable Location)"
	}
	msg += ". The likely cause is a wrong AIPLEX_URL or a proxy that rewrites requests; point the client at the API's own address"
	return &Error{Code: RedirectRefusedCode, Message: msg, StatusCode: resp.StatusCode}
}

// SetToken sets the bearer token for authentication. Safe for concurrent use.
func (c *Client) SetToken(token string) {
	c.tokenMu.Lock()
	c.token = token
	c.tokenMu.Unlock()
}

func (c *Client) getToken() string {
	c.tokenMu.RLock()
	tok := c.token
	c.tokenMu.RUnlock()
	return tok
}

// Error represents an API error response.
type Error struct {
	Code       string `json:"code"`
	Message    string `json:"message"`
	StatusCode int    `json:"-"`
	// Details carries structured context, such as {"field": "models/0/surface_ref"}
	// for a specification the server rejected.
	Details   map[string]any `json:"details,omitempty"`
	RequestID string         `json:"request_id,omitempty"`
	// TraceID is the W3C trace id of the failed request, when the server
	// reported one. Quote it with RequestID when asking an operator to look.
	TraceID string `json:"trace_id,omitempty"`
	// AttemptID identifies the quota attempt when the server supplied a receipt.
	AttemptID string `json:"-"`
	// UpstreamRequestID carries X-Upstream-Request-Id when relayed from an upstream provider/agent.
	UpstreamRequestID string `json:"-"`
	// ETag is the response entity tag, including a committed tenant revision on a read-back failure.
	ETag string `json:"-"`
	// RetryAfter is parsed from the Retry-After response header when present.
	RetryAfter time.Duration `json:"-"`
	// Dispatch is set on managed tool-call gateway failures when known
	// ("not_sent", "unknown", or "responded").
	Dispatch string `json:"dispatch,omitempty"`
	// MayStillBeRunning reports whether an unknown-dispatch tool call may still
	// be executing upstream.
	MayStillBeRunning *bool `json:"may_still_be_running,omitempty"`
	// AutomaticRetry reports whether the caller may safely retry automatically.
	AutomaticRetry *bool `json:"automatic_retry,omitempty"`
}

// Field returns the specification field the server named in a validation
// error, or "".
func (e *Error) Field() string {
	if e == nil || e.Details == nil {
		return ""
	}
	f, _ := e.Details["field"].(string)
	return f
}

func (e *Error) Error() string {
	return fmt.Sprintf("aiplex: %s (%d): %s", e.Code, e.StatusCode, e.Message)
}

func (c *Client) standardHTTPClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: NoFollowRedirects,
		Transport:     redirectGuard{},
	}
}

func (c *Client) streamingHTTPClient() *http.Client {
	hc := http.Client{
		CheckRedirect: NoFollowRedirects,
		Transport:     redirectGuard{},
	}
	if c.HTTPClient != nil {
		hc = *c.HTTPClient
	}
	hc.Timeout = 0
	return &hc
}

func newClientRequestUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("req-sdk-%d", time.Now().UnixNano())
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func (c *Client) do(ctx context.Context, method, path string, body any, out any) error {
	return c.doWithHeaders(ctx, method, path, body, out, nil)
}

func (c *Client) doWithHeaders(ctx context.Context, method, path string, body, out any, headers map[string]string) error {
	return c.doJSONWithClient(ctx, c.standardHTTPClient(), method, path, body, out, headers)
}

func (c *Client) doJSONWithClient(ctx context.Context, hc *http.Client, method, path string, body, out any, headers map[string]string) error {
	if err := validateAPIPath(path); err != nil {
		return err
	}
	u := c.BaseURL + path

	var reqBody io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("aiplex: marshal request: %w", err)
		}
		reqBody = bytes.NewReader(b)
	}

	req, err := http.NewRequestWithContext(ctx, method, u, reqBody)
	if err != nil {
		return fmt.Errorf("aiplex: create request: %w", err)
	}

	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("User-Agent", c.userAgent)
	if tok := c.getToken(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}

	for name, value := range headers {
		req.Header.Set(name, value)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("aiplex: request failed: %w", err)
	}
	defer resp.Body.Close()

	if isRedirectStatus(resp.StatusCode) {
		return redirectRefused(req.URL, resp)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return decodeAPIError(resp, raw)
	}

	if out != nil && resp.StatusCode != http.StatusNoContent {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			return fmt.Errorf("aiplex: decode response: %w", err)
		}
	}

	return nil
}

// --- Catalog ---

// CatalogPage is a paginated catalog response.
type CatalogPage struct {
	Templates     []Template    `json:"templates"`
	Total         int           `json:"total"`
	Page          int           `json:"page"`
	PageSize      int           `json:"page_size"`
	SourcesFailed []SourceError `json:"sources_failed,omitempty"`
}

type SourceError struct {
	Source string `json:"source"`
	Error  string `json:"error"`
}

type Template struct {
	ID            string     `json:"id"`
	Source        string     `json:"source"`
	Plane         string     `json:"plane"`
	Name          string     `json:"name"`
	Description   string     `json:"description"`
	Image         string     `json:"image,omitempty"`
	Version       string     `json:"version,omitempty"`
	Tools         []ToolInfo `json:"tools,omitempty"`
	TaskTypes     []string   `json:"task_types,omitempty"`
	ModelID       string     `json:"model_id,omitempty"`
	Provider      string     `json:"provider,omitempty"`
	Capabilities  []string   `json:"capabilities,omitempty"`
	Category      string     `json:"category"`
	Verified      bool       `json:"verified"`
	Tags          []string   `json:"tags,omitempty"`
	Pricing       *Pricing   `json:"pricing,omitempty"`
	PricingStatus string     `json:"pricing_status,omitempty"`
}

type ToolInfo struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type Pricing struct {
	Input       float64 `json:"input"`
	Output      float64 `json:"output"`
	Status      string  `json:"status,omitempty"`
	Source      string  `json:"source,omitempty"`
	RetrievedAt string  `json:"retrieved_at,omitempty"`
	CatalogID   string  `json:"catalog_id,omitempty"`
	SourceURL   string  `json:"source_url,omitempty"`
}

// ListCatalogOpts are options for listing catalog templates.
type ListCatalogOpts struct {
	Plane string
	// Page is zero-based. PageSize zero leaves the server's default (20);
	// the server accepts 1 to 100.
	Page     int
	PageSize int
}

// ListCatalog returns a paginated catalog listing.
func (c *Client) ListCatalog(ctx context.Context, opts *ListCatalogOpts) (*CatalogPage, error) {
	q := url.Values{}
	if opts != nil {
		// Zero means not set; a negative value would silently become the server's default.
		if opts.Page < 0 {
			return nil, fmt.Errorf("aiplex: catalog page must be 0 or more")
		}
		if opts.PageSize < 0 {
			return nil, fmt.Errorf("aiplex: catalog page size must be 0 or more")
		}
		if opts.Plane != "" {
			q.Set("plane", opts.Plane)
		}
		if opts.Page > 0 {
			q.Set("page", fmt.Sprintf("%d", opts.Page))
		}
		if opts.PageSize > 0 {
			q.Set("page_size", fmt.Sprintf("%d", opts.PageSize))
		}
	}
	path := "/api/v1/catalog"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var page CatalogPage
	err := c.do(ctx, "GET", path, nil, &page)
	return &page, err
}

// GetTemplate returns a single catalog template.
func (c *Client) GetTemplate(ctx context.Context, id string) (*Template, error) {
	var t Template
	err := c.do(ctx, "GET", "/api/v1/catalog/"+url.PathEscape(id), nil, &t)
	return &t, err
}

// --- Instances ---

type InstanceReadiness struct {
	State     string     `json:"state"`
	CheckedAt *time.Time `json:"checked_at,omitempty"`
	Detail    string     `json:"detail,omitempty"`
}

type Instance struct {
	ID          string             `json:"id"`
	Plane       string             `json:"plane"`
	TemplateID  string             `json:"template_id"`
	Owner       string             `json:"owner"`
	Namespace   string             `json:"namespace"`
	SpiffeID    string             `json:"spiffe_id,omitempty"`
	Scopes      []string           `json:"scopes"`
	Config      map[string]any     `json:"config,omitempty"`
	Status      string             `json:"status"`
	Replicas    int                `json:"replicas"`
	DisplayName string             `json:"display_name,omitempty"`
	DeployedAt  time.Time          `json:"deployed_at"`
	UpdatedAt   time.Time          `json:"updated_at"`
	DeployedBy  string             `json:"deployed_by"`
	Readiness   *InstanceReadiness `json:"readiness,omitempty"`
}

type DeployRequest struct {
	Plane       string         `json:"plane"`
	TemplateID  string         `json:"template_id"`
	Config      map[string]any `json:"config,omitempty"`
	DisplayName string         `json:"display_name,omitempty"`
}

type DeployHistory struct {
	ID          string         `json:"id"`
	InstanceID  string         `json:"instance_id"`
	Action      string         `json:"action"`
	Plane       string         `json:"plane"`
	TemplateID  string         `json:"template_id,omitempty"`
	Owner       string         `json:"owner"`
	PerformedBy string         `json:"performed_by"`
	Config      map[string]any `json:"config,omitempty"`
	Timestamp   time.Time      `json:"timestamp"`
	DurationMs  int64          `json:"duration_ms,omitempty"`
	Success     bool           `json:"success"`
	Error       string         `json:"error,omitempty"`
}

// ListInstancesOpts filters the instance list.
type ListInstancesOpts struct {
	Plane string
}

// ListInstances returns all instances, optionally filtered by plane.
func (c *Client) ListInstances(ctx context.Context, opts *ListInstancesOpts) ([]Instance, error) {
	path := "/api/v1/instances"
	if opts != nil && opts.Plane != "" {
		path += "?plane=" + url.QueryEscape(opts.Plane)
	}
	var list []Instance
	err := c.do(ctx, "GET", path, nil, &list)
	return list, err
}

// GetInstance returns a single instance by ID.
func (c *Client) GetInstance(ctx context.Context, id string) (*Instance, error) {
	var inst Instance
	err := c.do(ctx, "GET", "/api/v1/instances/"+url.PathEscape(id), nil, &inst)
	return &inst, err
}

// Deploy creates a new instance.
func (c *Client) Deploy(ctx context.Context, req *DeployRequest) (*Instance, error) {
	var inst Instance
	err := c.do(ctx, "POST", "/api/v1/instances", req, &inst)
	return &inst, err
}

// Undeploy terminates and removes an instance.
func (c *Client) Undeploy(ctx context.Context, id string) error {
	return c.do(ctx, "DELETE", "/api/v1/instances/"+url.PathEscape(id), nil, nil)
}

// GetHistory returns deploy history for an instance.
func (c *Client) GetHistory(ctx context.Context, instanceID string) ([]DeployHistory, error) {
	var list []DeployHistory
	err := c.do(ctx, "GET", "/api/v1/instances/"+url.PathEscape(instanceID)+"/history", nil, &list)
	return list, err
}

// --- Agents ---

type Agent struct {
	Revision      int64     `json:"revision"`
	ClientID      string    `json:"client_id"`
	DisplayName   string    `json:"display_name"`
	Description   string    `json:"description,omitempty"`
	AuthMethod    string    `json:"auth_method"`
	GrantTypes    []string  `json:"grant_types"`
	AllowedScopes []string  `json:"allowed_scopes"`
	TenantID      string    `json:"tenant_id,omitempty"`
	WIFPrincipal  string    `json:"wif_principal,omitempty"`
	SpiffeID      string    `json:"spiffe_id,omitempty"`
	RedirectURIs  []string  `json:"redirect_uris,omitempty"`
	RegisteredAt  time.Time `json:"registered_at"`
	RegisteredBy  string    `json:"registered_by"`
	Status        string    `json:"status"`
}

type AgentPermissions struct {
	AgentID string                 `json:"agent_id"`
	Ceiling map[string][]ScopeInfo `json:"ceiling"`
}

type ScopeInfo struct {
	Scope       string `json:"scope"`
	Description string `json:"description"`
}

type RegisterAgentRequest struct {
	ClientID      string   `json:"client_id"`
	DisplayName   string   `json:"display_name"`
	Description   string   `json:"description,omitempty"`
	AuthMethod    string   `json:"auth_method"`
	GrantTypes    []string `json:"grant_types"`
	AllowedScopes []string `json:"allowed_scopes"`
	WIFPrincipal  string   `json:"wif_principal,omitempty"`
	RedirectURIs  []string `json:"redirect_uris,omitempty"`
}

// ListAgents returns all registered agents.
func (c *Client) ListAgents(ctx context.Context) ([]Agent, error) {
	var list []Agent
	err := c.do(ctx, "GET", "/api/v1/agents", nil, &list)
	return list, err
}

// GetAgent returns a single agent.
func (c *Client) GetAgent(ctx context.Context, clientID string) (*Agent, error) {
	var a Agent
	err := c.do(ctx, "GET", "/api/v1/agents/"+url.PathEscape(clientID), nil, &a)
	return &a, err
}

// RegisterAgent registers a new agent.
func (c *Client) RegisterAgent(ctx context.Context, req *RegisterAgentRequest) (*Agent, error) {
	var a Agent
	err := c.doWithHeaders(ctx, "POST", "/api/v1/agents", req, &a, map[string]string{"If-Match": "0"})
	return &a, err
}

// DeleteAgent removes an agent.
func (c *Client) DeleteAgent(ctx context.Context, clientID string) error {
	current, err := c.GetAgent(ctx, clientID)
	if err != nil {
		return err
	}
	return c.DeleteAgentAtRevision(ctx, clientID, current.Revision)
}

// GetAgentPermissions returns the cross-plane permission view for an agent.
func (c *Client) GetAgentPermissions(ctx context.Context, clientID string) (*AgentPermissions, error) {
	var p AgentPermissions
	err := c.do(ctx, "GET", "/api/v1/agents/"+url.PathEscape(clientID)+"/permissions", nil, &p)
	return &p, err
}

// --- LLMPlex ---

type LLMRouteConfig struct {
	Revision  int64           `json:"revision"`
	ID        string          `json:"id"`
	ModelID   string          `json:"model_id"`
	Owner     string          `json:"owner"`
	Backends  []LLMBackend    `json:"backends"`
	Fallbacks []string        `json:"fallbacks,omitempty"`
	CacheTTL  int             `json:"cache_ttl_seconds,omitempty"`
	Budget    *UsageBudget    `json:"budget,omitempty"`
	RateLimit *ModelRateLimit `json:"rate_limit,omitempty"`
	// BackendNamingVersion is server-owned native resource naming metadata.
	BackendNamingVersion int `json:"backend_naming_version,omitempty"`
	// RetiredBackends is server-owned cleanup inventory.
	RetiredBackends []string  `json:"retired_backends,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

type LLMBackend struct {
	Provider  string `json:"provider"`
	ModelID   string `json:"model_id"`
	Weight    int    `json:"weight"`
	Enabled   bool   `json:"enabled"`
	SecretRef string `json:"secret_ref,omitempty"`
}

type UsageBudget struct {
	MaxDailyCostUSD   float64           `json:"max_daily_cost_usd,omitempty"`
	MaxDailyCost      *usageledger.Cost `json:"max_daily_cost,omitempty"`
	MaxMonthlyCostUSD float64           `json:"max_monthly_cost_usd,omitempty"`
	MaxMonthlyCost    *usageledger.Cost `json:"max_monthly_cost,omitempty"`
	MaxDailyTokens    int64             `json:"max_daily_tokens,omitempty"`
	AlertThreshold    float64           `json:"alert_threshold_pct,omitempty"`
}

type ModelRateLimit struct {
	RequestsPerMinute int `json:"requests_per_minute"`
	TokensPerMinute   int `json:"tokens_per_minute,omitempty"`
}

// UsageRecord is a legacy LLM-only usage record returned by ListUsageRecords.
//
// Deprecated: Use UsageLedgerRecord with Client.QueryUsageRecords instead.
type UsageRecord struct {
	ID           string                           `json:"id"`
	ModelID      string                           `json:"model_id"`
	Provider     string                           `json:"provider"`
	AgentID      string                           `json:"agent_id"`
	UserID       string                           `json:"user_id"`
	InputTokens  int                              `json:"input_tokens"`
	OutputTokens int                              `json:"output_tokens"`
	TotalTokens  int                              `json:"total_tokens"`
	CostUSD      float64                          `json:"cost_usd"`
	GrossCostUSD string                           `json:"gross_cost_usd,omitempty"`
	NetCostUSD   string                           `json:"net_cost_usd,omitempty"`
	DiscountID   string                           `json:"discount_id,omitempty"`
	DiscountPct  string                           `json:"discount_pct,omitempty"`
	Cost         *usageledger.Cost                `json:"cost,omitempty"`
	BillingTier  string                           `json:"billing_tier,omitempty"`
	WorkflowLoop string                           `json:"workflow_loop,omitempty"`
	ActorOrigin  string                           `json:"actor_origin,omitempty"`
	Productivity *usageledger.ProductivityMetrics `json:"productivity,omitempty"`
	LatencyMs    int                              `json:"latency_ms"`
	Cached       bool                             `json:"cached"`
	Timestamp    time.Time                        `json:"timestamp"`
}

// UsageSummary is a legacy LLM-only usage roll-up returned by GetUsageSummary.
//
// Deprecated: Use UsageLedgerSummary with Client.SummarizeUsage instead.
type UsageSummary struct {
	Provider     string                           `json:"provider,omitempty"`
	AgentID      string                           `json:"agent_id,omitempty"`
	ModelID      string                           `json:"model_id,omitempty"`
	Period       string                           `json:"period"`
	InputTokens  int64                            `json:"input_tokens"`
	OutputTokens int64                            `json:"output_tokens"`
	TotalTokens  int64                            `json:"total_tokens"`
	TotalCostUSD float64                          `json:"total_cost_usd"`
	GrossCostUSD string                           `json:"gross_cost_usd,omitempty"`
	NetCostUSD   string                           `json:"net_cost_usd,omitempty"`
	TotalCost    *usageledger.Cost                `json:"total_cost,omitempty"`
	Productivity *usageledger.SummaryProductivity `json:"productivity,omitempty"`
	RequestCount int64                            `json:"request_count"`
	CacheHits    int64                            `json:"cache_hits"`
	AvgLatencyMs float64                          `json:"avg_latency_ms"`
}

type ProviderConfig struct {
	Revision    int64  `json:"revision"`
	Provider    string `json:"provider"`
	DisplayName string `json:"display_name"`
	BaseURL     string `json:"base_url,omitempty"`
	SecretRef   string `json:"secret_ref"`
	Enabled     bool   `json:"enabled"`
	Region      string `json:"region,omitempty"`
	ProjectID   string `json:"project_id,omitempty"`
}

// ListLLMRoutes returns all LLM routing configurations.
func (c *Client) ListLLMRoutes(ctx context.Context) ([]LLMRouteConfig, error) {
	var list []LLMRouteConfig
	err := c.do(ctx, "GET", "/api/v1/llm/routes", nil, &list)
	return list, err
}

// GetLLMRoute returns a single route config.
func (c *Client) GetLLMRoute(ctx context.Context, modelID string) (*LLMRouteConfig, error) {
	var rc LLMRouteConfig
	err := c.do(ctx, "GET", "/api/v1/llm/routes/"+url.PathEscape(modelID), nil, &rc)
	return &rc, err
}

// PutLLMRoute creates or updates a route config.
func (c *Client) PutLLMRoute(ctx context.Context, modelID string, rc *LLMRouteConfig) (*LLMRouteConfig, error) {
	var out LLMRouteConfig
	if rc == nil {
		return nil, inputErr("route configuration required")
	}
	err := c.doWithHeaders(ctx, "PUT", "/api/v1/llm/routes/"+url.PathEscape(modelID), rc, &out, map[string]string{"If-Match": strconv.FormatInt(rc.Revision, 10)})
	return &out, err
}

// DeleteLLMRoute deletes a route config.
func (c *Client) DeleteLLMRoute(ctx context.Context, modelID string) error {
	current, err := c.GetLLMRoute(ctx, modelID)
	if err != nil {
		return err
	}
	return c.DeleteLLMRouteAtRevision(ctx, modelID, current.Revision)
}

// ListProviders returns all LLM provider configurations.
func (c *Client) ListProviders(ctx context.Context) ([]ProviderConfig, error) {
	var list []ProviderConfig
	err := c.do(ctx, "GET", "/api/v1/llm/providers", nil, &list)
	return list, err
}

// PutProvider creates or updates a provider config.
func (c *Client) PutProvider(ctx context.Context, provider string, cfg *ProviderConfig) (*ProviderConfig, error) {
	var out ProviderConfig
	if cfg == nil {
		return nil, inputErr("provider configuration required")
	}
	err := c.doWithHeaders(ctx, "PUT", "/api/v1/llm/providers/"+url.PathEscape(provider), cfg, &out, map[string]string{"If-Match": strconv.FormatInt(cfg.Revision, 10)})
	return &out, err
}

// RecordUsage records a single LLM usage event.
func (c *Client) RecordUsage(ctx context.Context, rec *UsageRecord) (*UsageRecord, error) {
	var out UsageRecord
	err := c.do(ctx, "POST", "/api/v1/llm/usage", rec, &out)
	return &out, err
}

// GetUsageSummary returns legacy LLM-only aggregated usage for a time period.
//
// Deprecated: Use Client.SummarizeUsage (GET /api/v1/usage/summary) instead.
func (c *Client) GetUsageSummary(ctx context.Context, period string) (*UsageSummary, error) {
	return c.GetUsageSummaryWithOpts(ctx, &UsageSummaryOpts{Period: period})
}

// --- A2APlex ---

type AgentCard struct {
	Capabilities []string         `json:"capabilities,omitempty"`
	Metadata     map[string]any   `json:"metadata,omitempty"`
	Name         string           `json:"name"`
	Description  string           `json:"description"`
	URL          string           `json:"url"`
	Version      string           `json:"version,omitempty"`
	TaskTypes    []TaskTypeInfo   `json:"task_types"`
	AuthSchemes  []AuthSchemeInfo `json:"auth_schemes,omitempty"`
}

type TaskTypeInfo struct {
	OutputSchema map[string]any `json:"output_schema,omitempty"`
	Type         string         `json:"type"`
	Description  string         `json:"description"`
	InputSchema  map[string]any `json:"input_schema,omitempty"`
}

type AuthSchemeInfo struct {
	Scheme string         `json:"scheme"`
	Config map[string]any `json:"config,omitempty"`
}

// Delegation is a reported delegation record. CallerAgentID, CalleeAgentID,
// the instance IDs, TaskType and UserID are reported values (as the reporter
// sent them, or inherited from the parent record when omitted): the API checks
// their shape and parent-chain consistency, not that the agents or user took
// part. ReportedBy is the verified principal (principal_id) of the request that
// created the record; in a delegated call it is the principal, not the actor.
// It is empty when there was none (as in development mode without a
// token) and a later status update does not change it. A record is not proof
// that the call happened or was authorized.
type Delegation struct {
	ReportedBy       string     `json:"reported_by,omitempty"`
	ReportedAt       time.Time  `json:"reported_at"`
	UpdatedBy        string     `json:"updated_by,omitempty"`
	UpdatedAt        *time.Time `json:"updated_at,omitempty"`
	CompletedAt      *time.Time `json:"completed_at,omitempty"`
	Error            string     `json:"error,omitempty"`
	TraceID          string     `json:"trace_id,omitempty"`
	SpanID           string     `json:"span_id,omitempty"`
	ParentSpanID     string     `json:"parent_span_id,omitempty"`
	ID               string     `json:"id"`
	CallerAgentID    string     `json:"caller_agent_id"`
	CalleeAgentID    string     `json:"callee_agent_id"`
	CallerInstanceID string     `json:"caller_instance_id"`
	CalleeInstanceID string     `json:"callee_instance_id"`
	TaskType         string     `json:"task_type"`
	Status           string     `json:"status"`
	UserID           string     `json:"user_id"`
	StartedAt        time.Time  `json:"started_at"`
	DurationMs       int64      `json:"duration_ms,omitempty"`
	ParentID         string     `json:"parent_id,omitempty"`
}

type DelegationChain struct {
	RootDelegation  Delegation   `json:"root"`
	Children        []Delegation `json:"children,omitempty"`
	Depth           int          `json:"depth"`
	TotalDurationMs int64        `json:"total_duration_ms"`
}

// RecordDelegationRequest records reported delegation history; it invokes no
// agent. The caller, callee and user are recorded as given and are not
// verified. The API sets reported_by from the verified credential; a request
// cannot set it.
type RecordDelegationRequest struct {
	Status           string     `json:"status,omitempty"`
	StartedAt        time.Time  `json:"started_at,omitempty"`
	CompletedAt      *time.Time `json:"completed_at,omitempty"`
	DurationMs       int64      `json:"duration_ms,omitempty"`
	Error            string     `json:"error,omitempty"`
	TraceID          string     `json:"trace_id,omitempty"`
	SpanID           string     `json:"span_id,omitempty"`
	ParentSpanID     string     `json:"parent_span_id,omitempty"`
	ID               string     `json:"id"`
	CallerAgentID    string     `json:"caller_agent_id"`
	CalleeAgentID    string     `json:"callee_agent_id"`
	CallerInstanceID string     `json:"caller_instance_id"`
	CalleeInstanceID string     `json:"callee_instance_id"`
	TaskType         string     `json:"task_type"`
	UserID           string     `json:"user_id"`
	ParentID         string     `json:"parent_id,omitempty"`
}

type UpdateDelegationRequest struct {
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}

// GetAgentCard returns the A2A Agent Card for a deployed instance.
func (c *Client) GetAgentCard(ctx context.Context, instanceID string) (*AgentCard, error) {
	var card AgentCard
	err := c.do(ctx, "GET", "/a2a/"+url.PathEscape(instanceID)+"/.well-known/agent.json", nil, &card)
	return &card, err
}

// ListAgentCards returns summary cards for all running A2A agents.
func (c *Client) ListAgentCards(ctx context.Context) ([]map[string]any, error) {
	var list []map[string]any
	err := c.do(ctx, "GET", "/api/v1/a2a/agents", nil, &list)
	return list, err
}

// RecordDelegation records a new agent-to-agent delegation.
func (c *Client) RecordDelegation(ctx context.Context, req *RecordDelegationRequest) (*Delegation, error) {
	var d Delegation
	err := c.do(ctx, "POST", "/api/v1/a2a/delegations", req, &d)
	return &d, err
}

// ListDelegations returns the most recent delegations, as many as the API's
// default page holds (50). It is not every recorded delegation: use
// ListDelegationsWithOptions for a larger limit (up to 1000) or one agent.
func (c *Client) ListDelegations(ctx context.Context) ([]Delegation, error) {
	var list []Delegation
	err := c.do(ctx, "GET", "/api/v1/a2a/delegations", nil, &list)
	return list, err
}

// GetDelegation returns a single delegation.
func (c *Client) GetDelegation(ctx context.Context, id string) (*Delegation, error) {
	path, err := delegationPath(id)
	if err != nil {
		return nil, err
	}
	var d Delegation
	err = c.do(ctx, "GET", path, nil, &d)
	return &d, err
}

// UpdateDelegation updates the status of a delegation.
func (c *Client) UpdateDelegation(ctx context.Context, id string, req *UpdateDelegationRequest) (*Delegation, error) {
	path, err := delegationPath(id)
	if err != nil {
		return nil, err
	}
	if err = req.Validate(); err != nil {
		return nil, err
	}
	var d Delegation
	err = c.do(ctx, "PATCH", path, req, &d)
	return &d, err
}

// GetDelegationChain returns the full call chain for a delegation.
func (c *Client) GetDelegationChain(ctx context.Context, id string) (*DelegationChain, error) {
	path, err := delegationPath(id)
	if err != nil {
		return nil, err
	}
	var chain DelegationChain
	err = c.do(ctx, "GET", path+"/chain", nil, &chain)
	return &chain, err
}

// --- SkillsPlex ---

// SkillServerSummary describes a running SkillsPlex instance.
type SkillServerSummary struct {
	InstanceID  string   `json:"instance_id"`
	Name        string   `json:"name"`
	URL         string   `json:"url"`
	SkillBundle string   `json:"skill_bundle,omitempty"`
	Skills      []string `json:"skills"`
	Status      string   `json:"status"`
}

// SkillInvocation mirrors models.SkillInvocation for SDK consumers.
type SkillInvocation struct {
	ReportedBy   string    `json:"reported_by,omitempty"`
	ReportedAt   time.Time `json:"reported_at"`
	ID           string    `json:"id"`
	AgentID      string    `json:"agent_id"`
	InstanceID   string    `json:"instance_id"`
	SkillName    string    `json:"skill_name"`
	UserID       string    `json:"user_id,omitempty"`
	Status       string    `json:"status"`
	StartedAt    time.Time `json:"started_at"`
	DurationMs   int64     `json:"duration_ms,omitempty"`
	Error        string    `json:"error,omitempty"`
	TraceID      string    `json:"trace_id,omitempty"`
	SpanID       string    `json:"span_id,omitempty"`
	ParentSpanID string    `json:"parent_span_id,omitempty"`
}

// Skill invocation statuses. When RecordSkillInvocation omits Status, the API
// assigns SkillStatusUnknown ("unknown"); passing "unknown" on input is refused.
const (
	SkillStatusUnknown = "unknown"
	SkillStatusSuccess = "success"
	SkillStatusFailed  = "failed"
)

// RecordSkillInvocationRequest is the body sent to POST /api/v1/skills/invocations.
// It describes a reported invocation; recording it does not run the skill or
// prove that it ran.
//
// Status is the reported outcome, "success" or "failed"; the API refuses any
// other non-empty value (including "unknown") with 400 INVALID_STATUS. An empty
// Status is omitted from the body, and the API records "unknown" so callers
// cannot silently report unknown outcomes as success.
type RecordSkillInvocationRequest struct {
	StartedAt    time.Time `json:"started_at,omitempty"`
	SpanID       string    `json:"span_id,omitempty"`
	ParentSpanID string    `json:"parent_span_id,omitempty"`
	AgentID      string    `json:"agent_id"`
	InstanceID   string    `json:"instance_id"`
	SkillName    string    `json:"skill_name"`
	UserID       string    `json:"user_id,omitempty"`
	Status       string    `json:"status,omitempty"`
	DurationMs   int64     `json:"duration_ms,omitempty"`
	Error        string    `json:"error,omitempty"`
	TraceID      string    `json:"trace_id,omitempty"`
}

// ListSkillServers returns running SkillsPlex instances.
func (c *Client) ListSkillServers(ctx context.Context) ([]SkillServerSummary, error) {
	var list []SkillServerSummary
	err := c.do(ctx, "GET", "/api/v1/skills/servers", nil, &list)
	return list, err
}

// RecordSkillInvocation appends a reported skill invocation to the audit
// history and returns the stored record. It does not run the skill. When
// req.Status is empty the API records "unknown"; the SDK sends the request as
// given and does not refuse or fill in an empty Status.
func (c *Client) RecordSkillInvocation(ctx context.Context, req *RecordSkillInvocationRequest) (*SkillInvocation, error) {
	var inv SkillInvocation
	err := c.do(ctx, "POST", "/api/v1/skills/invocations", req, &inv)
	return &inv, err
}

// ListSkillInvocationsOpts bounds a ListSkillInvocations call. Limit zero
// leaves the server's default (100); the server accepts 1 to 1000.
type ListSkillInvocationsOpts struct {
	Limit int
}

// ListSkillInvocations returns recent invocations, optionally filtered. Pass at
// most one ListSkillInvocationsOpts to set the limit; without one the server's
// default applies.
func (c *Client) ListSkillInvocations(ctx context.Context, agentID, skillName string, opts ...ListSkillInvocationsOpts) ([]SkillInvocation, error) {
	if len(opts) > 1 {
		return nil, fmt.Errorf("at most one ListSkillInvocationsOpts")
	}
	q := url.Values{}
	if agentID != "" {
		q.Set("agent_id", agentID)
	}
	if skillName != "" {
		q.Set("skill", skillName)
	}
	if len(opts) == 1 {
		// Zero means not set; a negative value would silently become the server's default.
		if opts[0].Limit < 0 {
			return nil, fmt.Errorf("aiplex: skill invocation limit must be 0 or more")
		}
		if opts[0].Limit > 0 {
			q.Set("limit", strconv.Itoa(opts[0].Limit))
		}
	}
	path := "/api/v1/skills/invocations"
	if encoded := q.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var list []SkillInvocation
	err := c.do(ctx, "GET", path, nil, &list)
	return list, err
}

// --- Dashboard ---

type DashboardStats struct {
	TotalInstances      int `json:"total_instances"`
	RunningInstances    int `json:"running_instances"`
	RegisteredAgents    int `json:"registered_agents"`
	ActivePlanes        int `json:"active_planes"`
	MCPlexInstances     int `json:"mcplex_instances"`
	A2APlexInstances    int `json:"a2aplex_instances"`
	SkillsPlexInstances int `json:"skillsplex_instances"`
	LLMPlexInstances    int `json:"llmplex_instances"`
	// DailyCostUSD, DailyTokens, DailyRequests and ToolCalls are null when
	// unknown or unavailable (see UsageSource), never zero.
	DailyCostUSD             *float64                `json:"daily_cost_usd"`
	DailyCost                []usageledger.CostTotal `json:"daily_cost,omitempty"`
	DailyTokens              *int64                  `json:"daily_tokens"`
	DailyRequests            *int64                  `json:"daily_requests"`
	DailyUsageTruncated      bool                    `json:"daily_usage_truncated,omitempty"`
	DailyUnknownCostRecords  int64                   `json:"daily_unknown_cost_records"`
	DailyUnknownUsageRecords int64                   `json:"daily_unknown_usage_records"`
	UsageSource              string                  `json:"usage_source"`
	ToolCalls                *int64                  `json:"tool_calls_24h"`
	DelegationsRecordedTotal int64                   `json:"delegations_recorded_total"`
	A2ADelegations           int64                   `json:"a2a_delegations_24h"`
	PolicyDenials            int64                   `json:"policy_denials_24h"`
}

type PolicyDenial struct {
	ID        string    `json:"id"`
	Timestamp time.Time `json:"timestamp"`
	Plane     string    `json:"plane"`
	AgentID   string    `json:"agent_id"`
	UserID    string    `json:"user_id"`
	Action    string    `json:"action"`
	Scope     string    `json:"scope"`
	Reason    string    `json:"reason"`
	RequestID string    `json:"request_id"`
	// TraceID is the W3C trace id of the refused request, when known.
	TraceID string `json:"trace_id,omitempty"`
}

// GetDashboardStats returns the unified dashboard overview.
func (c *Client) GetDashboardStats(ctx context.Context) (*DashboardStats, error) {
	var s DashboardStats
	err := c.do(ctx, "GET", "/api/v1/dashboard/stats", nil, &s)
	return &s, err
}

// ListPolicyDenials returns the most recent policy denials, as many as the
// API's default page holds (50). Use ListPolicyDenialsWithOptions for another
// limit or ListPolicyDenialsPage for cursor pagination.
func (c *Client) ListPolicyDenials(ctx context.Context) ([]PolicyDenial, error) {
	return c.ListPolicyDenialsWithOptions(ctx, ListPolicyDenialsOptions{})
}

// ListPolicyDenialsOptions bounds ListPolicyDenialsWithOptions and ListPolicyDenialsPage.
type ListPolicyDenialsOptions struct {
	// Limit is how many of the most recent denials to return, 1 to 1000.
	// Zero leaves the API's default (50).
	Limit  int
	Cursor string
}

// PolicyDenialsPage is a cursor-paginated page from GET /api/v1/dashboard/denials.
type PolicyDenialsPage struct {
	Denials    []PolicyDenial `json:"denials"`
	NextCursor string         `json:"next_cursor,omitempty"`
}

// ListPolicyDenialsWithOptions returns the most recent policy denials, newest
// first. Use ListPolicyDenialsPage to page through older denials with NextCursor.
func (c *Client) ListPolicyDenialsWithOptions(ctx context.Context, opts ListPolicyDenialsOptions) ([]PolicyDenial, error) {
	if opts.Cursor != "" {
		page, err := c.ListPolicyDenialsPage(ctx, opts)
		if err != nil {
			return nil, err
		}
		return page.Denials, nil
	}
	path := "/api/v1/dashboard/denials"
	if opts.Limit != 0 {
		if opts.Limit < 1 || opts.Limit > 1000 {
			return nil, inputErr("limit must be between 1 and 1000")
		}
		path += "?limit=" + strconv.Itoa(opts.Limit)
	}
	var list []PolicyDenial
	err := c.do(ctx, "GET", path, nil, &list)
	return list, err
}

// ListPolicyDenialsPage returns one cursor-paginated page of policy denials.
func (c *Client) ListPolicyDenialsPage(ctx context.Context, opts ListPolicyDenialsOptions) (*PolicyDenialsPage, error) {
	if opts.Limit != 0 && (opts.Limit < 1 || opts.Limit > 1000) {
		return nil, inputErr("limit must be between 1 and 1000")
	}
	q := url.Values{}
	q.Set("cursor", opts.Cursor)
	if opts.Limit > 0 {
		q.Set("limit", strconv.Itoa(opts.Limit))
	}
	var page PolicyDenialsPage
	if err := c.do(ctx, http.MethodGet, "/api/v1/dashboard/denials?"+q.Encode(), nil, &page); err != nil {
		return nil, err
	}
	if page.Denials == nil {
		page.Denials = []PolicyDenial{}
	}
	return &page, nil
}

// RecordPolicyDenial records a new policy denial (admin). The server assigns
// the id and timestamp and refuses unknown fields and oversized values.
func (c *Client) RecordPolicyDenial(ctx context.Context, d *PolicyDenial) (*PolicyDenial, error) {
	var out PolicyDenial
	err := c.do(ctx, "POST", "/api/v1/dashboard/denials", d, &out)
	return &out, err
}

// --- Auth / User Scopes ---

type UserScopes struct {
	Revision    int64               `json:"revision"`
	UserID      string              `json:"user_id"`
	PrincipalID string              `json:"principal_id,omitempty"`
	Scopes      []string            `json:"scopes"`
	ByPlane     map[string][]string `json:"by_plane"`
}

// GetUserScopes returns manually assigned scopes for a canonical principal.
func (c *Client) GetUserScopes(ctx context.Context, principalID string) (*UserScopes, error) {
	if err := validatePrincipalID(principalID); err != nil {
		return nil, err
	}
	var result UserScopes
	err := c.do(ctx, http.MethodGet, "/auth/users/"+url.PathEscape(principalID)+"/scopes", nil, &result)
	return &result, err
}

// SetUserScopes replaces the principal's whole list of manual grants with
// scopes; nil or empty clears it. It is apply (docs/naming.md): it reads the
// current revision itself and writes at that revision, so it replaces whatever
// the list holds when it runs, including grants added or revoked since the
// caller last read them. Only a change between its own read and its write is
// refused (REVISION_CONFLICT). To write only at a revision the caller read,
// use SetUserScopesAtRevision. The API answers 204, so the returned value is
// read after the write.
func (c *Client) SetUserScopes(ctx context.Context, principalID string, scopes []string) (*UserScopes, error) {
	if scopes == nil {
		scopes = []string{}
	} // explicit empty grant set, never JSON null
	if err := validatePrincipalID(principalID); err != nil {
		return nil, err
	}
	current, err := c.GetUserScopes(ctx, principalID)
	if err != nil {
		return nil, err
	}
	return c.SetUserScopesAtRevision(ctx, principalID, scopes, current.Revision)
}

// Health checks the server health.
func (c *Client) Health(ctx context.Context) error {
	return c.do(ctx, "GET", "/healthz", nil, nil)
}

// ── Runs ────────────────────────────

// ExecutionRun is the projected per-run summary returned by /api/v1/runs.
type ExecutionRun struct {
	RunID            string            `json:"run_id"`
	TenantID         string            `json:"tenant_id"`
	AgentID          string            `json:"agent_id"`
	Plane            string            `json:"plane"`
	Actor            string            `json:"actor"`
	Subject          string            `json:"subject"`
	AIPlexInstanceID string            `json:"aiplex_instance_id,omitempty"`
	Status           string            `json:"status"`
	StartedAt        time.Time         `json:"started_at"`
	EndedAt          *time.Time        `json:"ended_at,omitempty"`
	DecisionsCount   int64             `json:"decisions_count"`
	EffectsCount     int64             `json:"effects_count"`
	UnknownEffects   int64             `json:"unknown_effects"`
	Obligations      int64             `json:"obligations"`
	PolicyViolations int64             `json:"policy_violations"`
	BudgetUSDCharged float64           `json:"budget_usd_charged"`
	BudgetCharged    *usageledger.Cost `json:"budget_charged,omitempty"`
	Compacted        bool              `json:"compacted"`
	CompactedAt      *time.Time        `json:"compacted_at,omitempty"`
	RetainedUntil    *time.Time        `json:"retained_until,omitempty"`
}

// ExecutionEvent is one journaled row in a run's timeline.
type ExecutionEvent struct {
	RunID            string    `json:"run_id"`
	Seq              int64     `json:"seq"`
	TenantID         string    `json:"tenant_id"`
	AgentID          string    `json:"agent_id"`
	Plane            string    `json:"plane"`
	Actor            string    `json:"actor"`
	Subject          string    `json:"subject"`
	AIPlexInstanceID string    `json:"aiplex_instance_id,omitempty"`
	Kind             string    `json:"kind"`
	Scope            string    `json:"scope,omitempty"`
	Tool             string    `json:"tool,omitempty"`
	Timestamp        time.Time `json:"timestamp"`
	PayloadJSON      string    `json:"payload_json,omitempty"`
}

// OperatorAudit is a row from /runs/{id}/operator-audit.
type OperatorAudit struct {
	ID         string    `json:"id"`
	RunID      string    `json:"run_id"`
	Action     string    `json:"action"`
	Actor      string    `json:"actor"`
	At         time.Time `json:"at"`
	Reason     string    `json:"reason,omitempty"`
	GateName   string    `json:"gate_name,omitempty"`
	Resolution string    `json:"resolution,omitempty"`
	Status     string    `json:"status"`
	Error      string    `json:"error,omitempty"`
}

// ListRunsOpts narrows the result set; zero-value returns all.
type ListRunsOpts struct {
	TenantID          string
	AgentID           string
	HasUnknownEffects bool
	HasObligations    bool
	Limit             int
	Cursor            string
}

// ListRuns returns the most recent runs matching opts.
// Use ListRunsPage to observe scanned/truncated/next_cursor metadata (H4).
func (c *Client) ListRuns(ctx context.Context, opts ListRunsOpts) ([]ExecutionRun, error) {
	path, err := buildRunsListPath(opts)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Runs []ExecutionRun `json:"runs"`
	}
	if err := c.do(ctx, "GET", path, nil, &resp); err != nil {
		return nil, err
	}
	return resp.Runs, nil
}

// GetRun returns the projected summary for a single run.
func (c *Client) GetRun(ctx context.Context, runID string) (*ExecutionRun, error) {
	var run ExecutionRun
	if err := c.do(ctx, "GET", "/api/v1/runs/"+url.PathEscape(runID), nil, &run); err != nil {
		return nil, err
	}
	return &run, nil
}

// ListRunEventsOpts pages a run's timeline. FromSeq is inclusive (the
// server returns events with seq >= FromSeq); zero values use the server
// defaults (from the start, 1000 events).
type ListRunEventsOpts struct {
	FromSeq int64
	Limit   int
}

// ListRunEvents returns the ordered timeline for a run. Pass at most one
// ListRunEventsOpts to page it; without one the server's defaults apply.
func (c *Client) ListRunEvents(ctx context.Context, runID string, opts ...ListRunEventsOpts) ([]ExecutionEvent, error) {
	if len(opts) > 1 {
		return nil, fmt.Errorf("at most one ListRunEventsOpts")
	}
	path := "/api/v1/runs/" + url.PathEscape(runID) + "/events"
	if len(opts) == 1 {
		q := url.Values{}
		if opts[0].FromSeq > 0 {
			q.Set("from_seq", strconv.FormatInt(opts[0].FromSeq, 10))
		}
		if opts[0].Limit > 0 {
			q.Set("limit", strconv.Itoa(opts[0].Limit))
		}
		if s := q.Encode(); s != "" {
			path += "?" + s
		}
	}
	var resp struct {
		Events []ExecutionEvent `json:"events"`
	}
	if err := c.do(ctx, "GET", path, nil, &resp); err != nil {
		return nil, err
	}
	return resp.Events, nil
}

// ListRunOperatorAudit returns the parallel operator timeline.
func (c *Client) ListRunOperatorAudit(ctx context.Context, runID string) ([]OperatorAudit, error) {
	var resp struct {
		Audit []OperatorAudit `json:"audit"`
	}
	if err := c.do(ctx, "GET", "/api/v1/runs/"+url.PathEscape(runID)+"/operator-audit", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Audit, nil
}

// Operator actions — each returns nil on 202 Accepted.

func (c *Client) doRunAction(ctx context.Context, runID, action string, body any, opts []RunActionOptions) error {
	headers, err := runActionHeaders(opts)
	if err != nil {
		return err
	}
	return c.doWithHeaders(ctx, http.MethodPost, "/api/v1/runs/"+url.PathEscape(runID)+"/"+action, body, nil, headers)
}

func (c *Client) RedriveRun(ctx context.Context, runID string, opts ...RunActionOptions) error {
	return c.doRunAction(ctx, runID, "redrive", struct{}{}, opts)
}

func (c *Client) ReconcileRun(ctx context.Context, runID string, opts ...RunActionOptions) error {
	return c.doRunAction(ctx, runID, "reconcile", struct{}{}, opts)
}

func (c *Client) CancelRun(ctx context.Context, runID, reason string, opts ...RunActionOptions) error {
	return c.doRunAction(ctx, runID, "cancel", map[string]string{"reason": reason}, opts)
}

func (c *Client) SignalRun(ctx context.Context, runID, gateName, resolutionJSON string, opts ...RunActionOptions) error {
	body := map[string]string{"gate_name": gateName, "resolution_json": resolutionJSON}
	return c.doRunAction(ctx, runID, "signal", body, opts)
}

func (c *Client) CompensateRun(ctx context.Context, runID string, opts ...RunActionOptions) error {
	return c.doRunAction(ctx, runID, "compensate", struct{}{}, opts)
}

// CompactRun triggers an out-of-band compaction of a settled run. The
// scheduled retention reactor handles the policy-driven path; this is
// the manual override for ops who want to free payload bytes early.
func (c *Client) CompactRun(ctx context.Context, runID string, opts ...RunActionOptions) error {
	return c.doRunAction(ctx, runID, "compact", struct{}{}, opts)
}

// Explicit revision methods preserve a selection made by an earlier read.
func (c *Client) DeleteAgentAtRevision(ctx context.Context, id string, revision int64) error {
	if revision <= 0 {
		return fmt.Errorf("positive revision required")
	}
	return c.doWithHeaders(ctx, http.MethodDelete, "/api/v1/agents/"+url.PathEscape(id), nil, nil, map[string]string{"If-Match": strconv.FormatInt(revision, 10)})
}
func (c *Client) DeleteLLMRouteAtRevision(ctx context.Context, id string, revision int64) error {
	if revision <= 0 {
		return fmt.Errorf("positive revision required")
	}
	return c.doWithHeaders(ctx, http.MethodDelete, "/api/v1/llm/routes/"+url.PathEscape(id), nil, nil, map[string]string{"If-Match": strconv.FormatInt(revision, 10)})
}

// SetUserScopesAtRevision replaces the principal's whole list of manual grants
// only if the stored list is still at the given revision (0: only if no list is
// stored yet). The revision is sent as given and a newer one is never read: a
// stale revision is refused with REVISION_CONFLICT (412) and nothing is
// changed. The returned value is read after the write.
func (c *Client) SetUserScopesAtRevision(ctx context.Context, id string, scopes []string, revision int64) (*UserScopes, error) {
	if err := validatePrincipalID(id); err != nil {
		return nil, err
	}
	if revision < 0 {
		return nil, fmt.Errorf("nonnegative revision required")
	}
	if scopes == nil {
		scopes = []string{}
	}
	if err := c.doWithHeaders(ctx, http.MethodPut, "/auth/users/"+url.PathEscape(id)+"/scopes", map[string][]string{"scopes": scopes}, nil, map[string]string{"If-Match": strconv.FormatInt(revision, 10)}); err != nil {
		return nil, err
	}
	return c.GetUserScopes(ctx, id)
}

// plainErrorText is the first line of a non-JSON error body (for example the
// gateway's "operator tool credential unavailable"), trimmed and cut at 300
// characters; fallback when it has none. The text may come from a proxy in
// front of the API and is printed to a terminal, so only printable characters
// are kept: control characters (C0 and C1, which include terminal escapes) and
// format characters (bidirectional overrides, zero-width marks) are dropped,
// and any other white space becomes a plain space.
func plainErrorText(body []byte, fallback string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(string(body)), "\n")
	line = strings.TrimSpace(strings.Map(func(r rune) rune {
		switch {
		case unicode.IsPrint(r):
			return r
		case unicode.IsSpace(r):
			return ' '
		default:
			return -1
		}
	}, line))
	if line == "" {
		return fallback
	}
	if r := []rune(line); len(r) > 300 {
		line = string(r[:300])
	}
	return line
}
