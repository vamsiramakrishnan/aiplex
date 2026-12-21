// Package egresscallout implements fail-closed evaluation, target extraction,
// ownership-bound reservation tracking, and usage settlement for enterprise
// browser and forward-proxy egress callouts (Secure Web Proxy, Envoy, and
// managed browser companions).
package egresscallout

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// Supported egress callout wire formats.
const (
	WireBusinessAICode = "businessaicode"
	WireCloudCodePA    = "cloudcode-pa"
	WireGenAI          = "genai"
	WireAnthropic      = "anthropic"
	WireOpenAI         = "openai"
	WireAntigravityWeb = "antigravity-web"
)

// Evaluation decisions.
const (
	DecisionAllow = "allow"
	DecisionDeny  = "deny"
)

// Bounded limits and resource kind for egress callout payloads and reservations.
const (
	KindReservation = "egress-reservation"

	MaxBodyBytes            = 8 << 20 // 8 MiB
	MaxEnvelopeBytes        = MaxBodyBytes + (64 << 10)
	MaxProxyIDBytes         = 128
	MaxAccessPointIDBytes   = 128
	MaxDestinationHostBytes = 253
	MaxDestinationPathBytes = 4096
	MaxModelBytes           = 256
	MaxReservationIDBytes   = 128
	MaxReservations         = 16384
	DefaultReservationTTL   = 15 * time.Minute
)

// Sentinel errors returned by validation and the reservation store.
var (
	ErrInvalidRequest       = errors.New("invalid egress callout request")
	ErrReservationNotFound  = errors.New("egress reservation not found")
	ErrReservationForbidden = errors.New("egress reservation forbidden for caller")
	ErrReservationExpired   = errors.New("egress reservation expired")
	ErrAlreadySettled       = errors.New("egress reservation already settled")
	ErrStoreFull            = errors.New("egress reservation store capacity exceeded")
)

// EvaluateRequest describes an outbound proxy/browser request prior to dispatch.
// Caller-supplied tenant_id and principal_id are strictly forbidden; verified
// identity must come exclusively from the server authentication boundary.
type EvaluateRequest struct {
	RequireBAICTokenBudget bool            `json:"require_baic_token_budget,omitempty"`
	ProxyID                string          `json:"proxy_id"`
	DestinationHost        string          `json:"destination_host"`
	DestinationPath        string          `json:"destination_path"`
	Method                 string          `json:"method"`
	WireFormat             string          `json:"wire_format"`
	AccessPointID          string          `json:"access_point_id,omitempty"`
	Model                  string          `json:"model,omitempty"`
	Body                   json.RawMessage `json:"body,omitempty"`
}

// ExtractedTarget captures the canonical provider, model, and operation
// extracted from a validated EvaluateRequest.
type ExtractedTarget struct {
	Provider   string `json:"provider"`
	Model      string `json:"model"`
	Operation  string `json:"operation"`
	Streaming  bool   `json:"streaming"`
	ControlOp  bool   `json:"control_op"`
	WireFormat string `json:"wire_format"`
}

// EvaluateResponse communicates an admission decision back to the proxy/bridge.
type EvaluateResponse struct {
	BAICTokenBudget     bool            `json:"baic_token_budget,omitempty"`
	Decision            string          `json:"decision"`
	ReservationID       string          `json:"reservation_id,omitempty"`
	Code                string          `json:"code,omitempty"`
	Message             string          `json:"message,omitempty"`
	PolicyID            string          `json:"policy_id,omitempty"`
	PolicyRule          string          `json:"policy_rule,omitempty"`
	AuditPolicyRules    []string        `json:"audit_policy_rules,omitempty"`
	HookDecision        string          `json:"hook_decision,omitempty"`
	BudgetIDs           []string        `json:"budget_ids,omitempty"`
	RetryAfterSeconds   int64           `json:"retry_after_seconds,omitempty"`
	ObservedModel       string          `json:"observed_model,omitempty"`
	ObservedProvider    string          `json:"observed_provider,omitempty"`
	UsageUnknownHint    bool            `json:"usage_unknown_hint,omitempty"`
	TransformedBody     json.RawMessage `json:"transformed_body,omitempty"`
	ElevationID         string          `json:"elevation_id,omitempty"`
	WWWAuthenticate     string          `json:"www_authenticate,omitempty"`
	SelfServiceTopUpURL string          `json:"self_service_top_up_url,omitempty"`
	BudgetID            string          `json:"budget_id,omitempty"`
	Remaining           string          `json:"remaining,omitempty"`
	Reservation         string          `json:"reservation,omitempty"`
}

// ObservedUsage carries provider-normalized token counts with nil preserving
// unknown vs explicit 0.
type ObservedUsage struct {
	InputTokens      *int64 `json:"input_tokens,omitempty"`
	OutputTokens     *int64 `json:"output_tokens,omitempty"`
	CachedTokens     *int64 `json:"cached_tokens,omitempty"`
	CacheWriteTokens *int64 `json:"cache_write_tokens,omitempty"`
	ThoughtTokens    *int64 `json:"thought_tokens,omitempty"`
	TotalTokens      *int64 `json:"total_tokens,omitempty"`
	UsageUnknown     bool   `json:"usage_unknown,omitempty"`
}

// Known reports whether at least one token counter is non-nil.
func (u *ObservedUsage) Known() bool {
	if u == nil {
		return false
	}
	return u.InputTokens != nil ||
		u.OutputTokens != nil ||
		u.CachedTokens != nil ||
		u.CacheWriteTokens != nil ||
		u.ThoughtTokens != nil ||
		u.TotalTokens != nil
}

// Validate verifies bounds and non-negativity of any present token counters.
func (u *ObservedUsage) Validate() error {
	if u == nil {
		return nil
	}
	for name, ptr := range map[string]*int64{
		"input_tokens":       u.InputTokens,
		"output_tokens":      u.OutputTokens,
		"cached_tokens":      u.CachedTokens,
		"cache_write_tokens": u.CacheWriteTokens,
		"thought_tokens":     u.ThoughtTokens,
		"total_tokens":       u.TotalTokens,
	} {
		if ptr == nil {
			continue
		}
		if *ptr < 0 || *ptr > usageledger.MaxRecordTokens {
			return fmt.Errorf("%w: %s out of bounds", ErrInvalidRequest, name)
		}
	}
	if u.InputTokens != nil && u.CachedTokens != nil && *u.CachedTokens > *u.InputTokens {
		return fmt.Errorf("%w: cached_tokens exceeds input_tokens", ErrInvalidRequest)
	}
	if u.InputTokens != nil && u.CacheWriteTokens != nil && *u.CacheWriteTokens > *u.InputTokens {
		return fmt.Errorf("%w: cache_write_tokens exceeds input_tokens", ErrInvalidRequest)
	}
	if u.InputTokens != nil && u.CachedTokens != nil && u.CacheWriteTokens != nil &&
		*u.CachedTokens+*u.CacheWriteTokens > *u.InputTokens {
		return fmt.Errorf("%w: cached_tokens + cache_write_tokens exceeds input_tokens", ErrInvalidRequest)
	}
	return nil
}

// ToLedgerUsage converts ObservedUsage to a usageledger.Usage without inventing
// zero counters for nil fields. Returns nil when no counter is known.
func (u *ObservedUsage) ToLedgerUsage() *usageledger.Usage {
	if u == nil || !u.Known() {
		return nil
	}
	copyPtr := func(p *int64) *int64 {
		if p == nil {
			return nil
		}
		v := *p
		return &v
	}
	return &usageledger.Usage{
		InputTokens:      copyPtr(u.InputTokens),
		OutputTokens:     copyPtr(u.OutputTokens),
		CacheReadTokens:  copyPtr(u.CachedTokens),
		CacheWriteTokens: copyPtr(u.CacheWriteTokens),
		ReasoningTokens:  copyPtr(u.ThoughtTokens),
		TotalTokens:      copyPtr(u.TotalTokens),
	}
}

// Clone returns a deep copy of ObservedUsage.
func (u *ObservedUsage) Clone() *ObservedUsage {
	if u == nil {
		return nil
	}
	copyPtr := func(p *int64) *int64 {
		if p == nil {
			return nil
		}
		v := *p
		return &v
	}
	return &ObservedUsage{
		InputTokens:      copyPtr(u.InputTokens),
		OutputTokens:     copyPtr(u.OutputTokens),
		CachedTokens:     copyPtr(u.CachedTokens),
		CacheWriteTokens: copyPtr(u.CacheWriteTokens),
		ThoughtTokens:    copyPtr(u.ThoughtTokens),
		TotalTokens:      copyPtr(u.TotalTokens),
		UsageUnknown:     u.UsageUnknown,
	}
}

// SettleRequest reports the outcome of a previously evaluated outbound request.
type SettleRequest struct {
	ReservationID       string          `json:"reservation_id"`
	HTTPStatus          int             `json:"http_status"`
	Aborted             bool            `json:"aborted,omitempty"`
	LatencyMS           int64           `json:"latency_ms,omitempty"`
	ResponseContentType string          `json:"response_content_type,omitempty"`
	ResponseBody        json.RawMessage `json:"response_body,omitempty"`
	ResponseText        string          `json:"response_text,omitempty"`
	ObservedUsage       *ObservedUsage  `json:"observed_usage,omitempty"`
}

// RawResponseBytes returns response_body when present (and not JSON null),
// or response_text bytes when non-empty.
func (r SettleRequest) RawResponseBytes() []byte {
	trimmedResp := bytes.TrimSpace(r.ResponseBody)
	if len(trimmedResp) > 0 && !bytes.Equal(trimmedResp, []byte("null")) {
		return r.ResponseBody
	}
	if r.ResponseText != "" {
		return []byte(r.ResponseText)
	}
	return nil
}

// SettleResponse reports the settlement and usage ledger disposition.
type SettleResponse struct {
	Settled         bool            `json:"settled"`
	Decision        string          `json:"decision,omitempty"`
	LedgerRecordID  string          `json:"ledger_record_id,omitempty"`
	HookDecision    string          `json:"hook_decision,omitempty"`
	UnknownExposure bool            `json:"unknown_exposure,omitempty"`
	Code            string          `json:"code,omitempty"`
	Message         string          `json:"message,omitempty"`
	TransformedBody json.RawMessage `json:"transformed_body,omitempty"`
	TransformedText string          `json:"transformed_text,omitempty"`
}

// Reservation binds an admitted outbound request to verified caller identity
// and quota/policy state until single-use settlement or TTL expiration.
type Reservation struct {
	ReservationID        string            `json:"reservation_id"`
	TenantID             string            `json:"tenant_id"`
	PrincipalID          string            `json:"principal_id"`
	PrincipalDisplay     string            `json:"principal_display,omitempty"`
	ActorID              string            `json:"actor_id,omitempty"`
	ActorDisplay         string            `json:"actor_display,omitempty"`
	CallerKind           string            `json:"caller_kind,omitempty"`
	ClientID             string            `json:"client_id,omitempty"`
	AccessPointID        string            `json:"access_point_id,omitempty"`
	SurfaceID            string            `json:"surface_id,omitempty"`
	BillingTier          string            `json:"billing_tier,omitempty"`
	ProxyID              string            `json:"proxy_id"`
	Target               ExtractedTarget   `json:"target"`
	DestinationHost      string            `json:"destination_host"`
	DestinationPath      string            `json:"destination_path"`
	Method               string            `json:"method"`
	CostBasisHint        string            `json:"cost_basis_hint,omitempty"`
	QuotaAttemptID       string            `json:"quota_attempt_id,omitempty"`
	QuotaReservationID   string            `json:"quota_reservation_id,omitempty"`
	QuotaClaimFence      uint64            `json:"quota_claim_fence,omitempty"`
	QuotaClaimToken      string            `json:"quota_claim_token,omitempty"`
	BudgetIDs            []string          `json:"budget_ids,omitempty"`
	PolicyID             string            `json:"policy_id,omitempty"`
	PolicyRule           string            `json:"policy_rule,omitempty"`
	ApprovalID           string            `json:"approval_id,omitempty"`
	AuditPolicyRules     []string          `json:"audit_policy_rules,omitempty"`
	Tags                 map[string]string `json:"tags,omitempty"`
	APLabels             map[string]string `json:"ap_labels,omitempty"`
	RequestHookDecision  string            `json:"request_hook_decision,omitempty"`
	UsageUnknownHint     bool              `json:"usage_unknown_hint,omitempty"`
	RequestID            string            `json:"request_id,omitempty"`
	TraceID              string            `json:"trace_id,omitempty"`
	SpanID               string            `json:"span_id,omitempty"`
	CreatedAt            time.Time         `json:"created_at"`
	ExpiresAt            time.Time         `json:"expires_at"`
	Settling             bool              `json:"settling,omitempty"`
	SettlingToken        string            `json:"settling_token,omitempty"`
	SettlingUntil        time.Time         `json:"settling_until,omitempty"`
	QuotaSettled         bool              `json:"quota_settled,omitempty"`
	LedgerRecordID       string            `json:"ledger_record_id,omitempty"`
	ResponseHookDecision string            `json:"response_hook_decision,omitempty"`
	Settled              bool              `json:"settled"`
	SettledAt            time.Time         `json:"settled_at,omitempty"`
}

// Clone returns a deep copy of r so callers cannot alias internal slices.
func (r Reservation) Clone() Reservation {
	cp := r
	if r.BudgetIDs != nil {
		cp.BudgetIDs = append([]string(nil), r.BudgetIDs...)
	}
	if r.AuditPolicyRules != nil {
		cp.AuditPolicyRules = append([]string(nil), r.AuditPolicyRules...)
	}
	if r.Tags != nil {
		cp.Tags = maps.Clone(r.Tags)
	}
	if r.APLabels != nil {
		cp.APLabels = maps.Clone(r.APLabels)
	}
	return cp
}

// Identity holds server-verified caller facts for engine orchestration.
// It must never be populated from request payload fields.
type Identity struct {
	TenantID         string
	PrincipalID      string
	PrincipalDisplay string
	ActorID          string
	ActorDisplay     string
	CallerKind       string
	CallerGroups     []string
	ClientID         string
	AccessPointID    string
	RequestID        string
	TraceID          string
	SpanID           string
}

// DecodeEvaluateRequest strictly decodes raw JSON bytes into EvaluateRequest,
// rejecting unknown fields (including spoofing attempts such as tenant_id or
// principal_id), duplicate keys at any nesting depth, and oversized payloads.
func DecodeEvaluateRequest(raw []byte) (EvaluateRequest, error) {
	if len(raw) > MaxEnvelopeBytes {
		return EvaluateRequest{}, fmt.Errorf("%w: payload exceeds max envelope bytes", ErrInvalidRequest)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return EvaluateRequest{}, fmt.Errorf("%w: JSON object required", ErrInvalidRequest)
	}
	if err := modelapi.ValidateJSON(trimmed); err != nil {
		return EvaluateRequest{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	var req EvaluateRequest
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return EvaluateRequest{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return EvaluateRequest{}, fmt.Errorf("%w: unexpected trailing JSON token", ErrInvalidRequest)
	}
	if len(req.Body) > MaxBodyBytes {
		return EvaluateRequest{}, fmt.Errorf("%w: body exceeds max %d bytes", ErrInvalidRequest, MaxBodyBytes)
	}
	return req, nil
}

// DecodeSettleRequest strictly decodes raw JSON bytes into SettleRequest,
// rejecting unknown fields, duplicate JSON keys, and oversized response bodies.
func DecodeSettleRequest(raw []byte) (SettleRequest, error) {
	if len(raw) > MaxEnvelopeBytes {
		return SettleRequest{}, fmt.Errorf("%w: payload exceeds max envelope bytes", ErrInvalidRequest)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return SettleRequest{}, fmt.Errorf("%w: JSON object required", ErrInvalidRequest)
	}
	if err := modelapi.ValidateJSON(trimmed); err != nil {
		return SettleRequest{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	var req SettleRequest
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return SettleRequest{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return SettleRequest{}, fmt.Errorf("%w: unexpected trailing JSON token", ErrInvalidRequest)
	}
	if err := req.Validate(); err != nil {
		return SettleRequest{}, err
	}
	return req, nil
}

// Validate checks bounds and semantic invariants on SettleRequest.
func (r SettleRequest) Validate() error {
	if r.ReservationID == "" || len(r.ReservationID) > MaxReservationIDBytes || !isBoundedNoControlNoSpace(r.ReservationID) {
		return fmt.Errorf("%w: invalid reservation_id", ErrInvalidRequest)
	}
	if r.Aborted {
		if r.HTTPStatus != 0 && (r.HTTPStatus < 100 || r.HTTPStatus > 599) {
			return fmt.Errorf("%w: http_status must be 0 or 100..599 when aborted", ErrInvalidRequest)
		}
	} else if r.HTTPStatus < 100 || r.HTTPStatus > 599 {
		return fmt.Errorf("%w: http_status must be 100..599", ErrInvalidRequest)
	}
	if r.LatencyMS < 0 {
		return fmt.Errorf("%w: latency_ms must be nonnegative", ErrInvalidRequest)
	}
	if r.ResponseContentType != "" {
		if len(r.ResponseContentType) > 256 {
			return fmt.Errorf("%w: response_content_type exceeds max length", ErrInvalidRequest)
		}
		if _, _, err := mime.ParseMediaType(r.ResponseContentType); err != nil {
			return fmt.Errorf("%w: invalid response_content_type: %v", ErrInvalidRequest, err)
		}
	}
	if len(r.ResponseBody) > MaxBodyBytes {
		return fmt.Errorf("%w: response_body exceeds max %d bytes", ErrInvalidRequest, MaxBodyBytes)
	}
	trimmedResp := bytes.TrimSpace(r.ResponseBody)
	hasRespBody := len(trimmedResp) > 0 && !bytes.Equal(trimmedResp, []byte("null"))
	if hasRespBody {
		if err := modelapi.ValidateJSON(trimmedResp); err != nil {
			return fmt.Errorf("%w: invalid response_body JSON: %v", ErrInvalidRequest, err)
		}
	}
	if len(r.ResponseText) > MaxBodyBytes {
		return fmt.Errorf("%w: response_text exceeds max %d bytes", ErrInvalidRequest, MaxBodyBytes)
	}
	if r.ResponseText != "" && !utf8.ValidString(r.ResponseText) {
		return fmt.Errorf("%w: response_text must be valid UTF-8", ErrInvalidRequest)
	}
	if hasRespBody && r.ResponseText != "" {
		return fmt.Errorf("%w: response_body and response_text are mutually exclusive", ErrInvalidRequest)
	}
	if err := r.ObservedUsage.Validate(); err != nil {
		return err
	}
	return nil
}

// ValidWireFormat reports whether wf is a supported egress callout wire format.
func ValidWireFormat(wf string) bool {
	switch wf {
	case WireBusinessAICode, WireCloudCodePA, WireGenAI, WireAnthropic, WireOpenAI, WireAntigravityWeb:
		return true
	}
	return false
}

// ValidMethod reports whether method is an allowed HTTP method.
func ValidMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

func isBoundedNoControlNoSpace(s string) bool {
	if s == "" || !utf8.ValidString(s) || strings.TrimSpace(s) != s {
		return false
	}
	for _, r := range s {
		if r <= 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return false
		}
	}
	return true
}

// ProcessAssertionHeader carries separately signed managed-process evidence.
const ProcessAssertionHeader = "X-Aiplex-Process-Assertion"

// ProcessQueryDigestHeader carries the egress destination query's SHA-256
// without exposing its contents to the evaluation API.
const ProcessQueryDigestHeader = "X-Aiplex-Destination-Query-Sha256"

const MaxProcessAssertionBytes = 4096
