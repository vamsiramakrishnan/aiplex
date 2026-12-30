package api

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/attestation"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/roster"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// UsageHandler serves the tenant-scoped usage ledger under /api/v1/usage.
// Administrators read every record of their tenant; FinOps viewers read
// tenant-wide records with deterministic identity masking and routing redaction;
// other callers read only records in which they are the principal or the actor.
type UsageHandler struct {
	// VisibleQuotaState reads an attempt with the same authorization as quota attempt detail.
	VisibleQuotaState func(*http.Request, string, string) string
	Ledger            usageledger.Store
	Attestations      *attestation.Store
	Tenant            TenantResolver
	Development       bool
	// Store backs tenant FinOps resources (contract discounts, licensed seats).
	Store resources.Store
	// Quota, when set, has its contract discount cache invalidated on writes.
	Quota *QuotaHost
	// Recorder, when set, submits reported productivity records off the request path.
	Recorder *usageledger.Recorder
	// MaskSalt keys HMAC-SHA256 pseudonymization for RoleFinOpsViewer responses.
	// When empty, a process-scoped cryptographic random fallback key is used.
	MaskSalt string
	// Prices reads the tenant's model prices for back-estimation.
	Prices func(ctx context.Context, tenant string) ([]usageledger.Price, error)
	// Feedback keeps record feedback; nil answers 503 on the feedback routes.
	Feedback usageledger.FeedbackStore
	// FeedbackComments allows free-text comments on feedback (default off).
	FeedbackComments bool
	// TraceURLTemplate is an operator-configured link template for an
	// external trace viewer; "{trace_id}" is replaced by the record's trace id.
	TraceURLTemplate string
	// Tags is the tag policy (its allowlisted header keys are advertised).
	Tags *TagPolicy
	// WriteLoss tracks known in-process usage-ledger write failures so Summary
	// reports completeness accurately instead of silently undercounting.
	WriteLoss *usageledger.WriteLossTracker
	Now       func() time.Time
}

func NewUsageHandler(ledger usageledger.Store, tenant TenantResolver, development bool) *UsageHandler {
	return &UsageHandler{Ledger: ledger, Tenant: tenant, Development: development}
}

var (
	defaultFinOpsMaskOnce sync.Once
	defaultFinOpsMaskKey  []byte
)

func (h *UsageHandler) maskKey() []byte {
	if h != nil && h.MaskSalt != "" {
		return []byte(h.MaskSalt)
	}
	defaultFinOpsMaskOnce.Do(func() {
		buf := make([]byte, 32)
		if _, err := rand.Read(buf); err != nil {
			// Fall back to time-seeded SHA-256 only if CSPRNG fails unexpectedly.
			sum := sha256.Sum256([]byte(strconv.FormatInt(time.Now().UnixNano(), 10)))
			buf = sum[:]
		}
		defaultFinOpsMaskKey = buf
	})
	return defaultFinOpsMaskKey
}

// pseudonymizeID deterministically masks a non-empty principal or actor ID as
// "finops_<16-hex-hmac-sha256>" scoped to tenant. Empty IDs stay empty.
func (h *UsageHandler) pseudonymizeID(tenant, raw string) string {
	if raw == "" {
		return ""
	}
	mac := hmac.New(sha256.New, h.maskKey())
	if _, err := mac.Write([]byte(tenant)); err != nil {
		return "finops_0000000000000000"
	}
	if _, err := mac.Write([]byte{0}); err != nil {
		return "finops_0000000000000000"
	}
	if _, err := mac.Write([]byte(raw)); err != nil {
		return "finops_0000000000000000"
	}
	sum := mac.Sum(nil)
	return "finops_" + hex.EncodeToString(sum[:8])
}

func (h *UsageHandler) maskRecord(tenant string, rec *usageledger.Record) {
	if rec == nil {
		return
	}
	rec.PrincipalID = h.pseudonymizeID(tenant, rec.PrincipalID)
	rec.ActorID = h.pseudonymizeID(tenant, rec.ActorID)
	rec.PrincipalDisplay = ""
	rec.ActorDisplay = ""
	rec.ReportedAttributes = nil
	rec.RedactRouting()
}

func (h *UsageHandler) maskFeedback(tenant string, fb *usageledger.Feedback) {
	if fb == nil {
		return
	}
	fb.By = h.pseudonymizeID(tenant, fb.By)
	fb.Comment = ""
}

func (h *UsageHandler) maskSummary(tenant string, summary *usageledger.Summary) {
	if summary == nil {
		return
	}
	for i := range summary.Groups {
		g := &summary.Groups[i]
		if v, ok := g.Key["principal_id"]; ok && v != "" {
			g.Key["principal_id"] = h.pseudonymizeID(tenant, v)
		}
		if v, ok := g.Key["actor_id"]; ok && v != "" {
			g.Key["actor_id"] = h.pseudonymizeID(tenant, v)
		}
		g.Labels = nil
	}
	sort.Slice(summary.Groups, func(i, j int) bool {
		x, y := summary.Groups[i], summary.Groups[j]
		if x.BucketStart != nil && y.BucketStart != nil && !x.BucketStart.Equal(*y.BucketStart) {
			return x.BucketStart.Before(*y.BucketStart)
		}
		for _, field := range summary.GroupBy {
			if x.Key[field] != y.Key[field] {
				return x.Key[field] < y.Key[field]
			}
		}
		return false
	})
}

func (h *UsageHandler) rejectFinOpsIdentityFilter(w http.ResponseWriter, r *http.Request, masked bool, filter usageledger.Filter) bool {
	if !masked {
		return false
	}
	q := r.URL.Query()
	if filter.PrincipalID != "" || filter.ActorID != "" || q.Has("principal_id") || q.Has("actor_id") {
		Error(w, r, http.StatusForbidden, "FINOPS_FORBIDDEN", "finops_viewer cannot filter by principal_id or actor_id")
		return true
	}
	return false
}

// traceIDPattern is a W3C trace id: 32 lower-case hexadecimal characters that
// are not all zero.
var traceIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

var (
	usageFilterParams  = []string{"plane", "provider", "resource_id", "operation", "model_id", "tool_name", "skill", "resource_digest", "actor_id", "principal_id", "client_id", "access_point_id", "caller_kind", "budget_id", "status", "source", "error_class", "policy_id", "policy_rule", "usage_bound", "batch", "harness", "hook_decision", "cost_basis", "billing_tier", "workflow_loop", "actor_origin", "request_id", "client_request_id", "parent_request_id", "trace_id", "since", "until"}
	usageListParams    = append(append([]string{}, usageFilterParams...), "limit", "cursor")
	usageSummaryParams = append(append([]string{}, usageFilterParams...), "group_by", "by", "bucket", "merge_sources", "feedback", "include_zero_usage_seats", "roster_id")
)

// finopsScope resolves the verified tenant, record visibility, and whether
// fail-closed FinOps identity masking applies.
//   - Undelegated RoleAdmin (or dev mode) -> (tenant, nil, false, true)
//   - Undelegated RoleFinOpsViewer without RoleAdmin -> (tenant, nil, true, true)
//   - All other callers -> (tenant, []string{identity.PrincipalID}, false, true)
func (h *UsageHandler) finopsScope(w http.ResponseWriter, r *http.Request) (tenant string, visibility []string, masked bool, ok bool) {
	if h.Ledger == nil || h.Tenant == nil {
		Error(w, r, http.StatusServiceUnavailable, "USAGE_LEDGER_UNAVAILABLE", "usage ledger is not configured")
		return "", nil, false, false
	}
	tenant, err := h.Tenant(r)
	if err != nil || tenant == "" {
		Error(w, r, http.StatusForbidden, "TENANT_REQUIRED", "verified tenant binding required")
		return "", nil, false, false
	}
	access := GetWIFAccess(r.Context())
	if access == nil {
		if h.Development {
			return tenant, nil, false, true
		}
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
		return "", nil, false, false
	}
	identity := GetWIFIdentity(r.Context())
	if identity == nil || identity.PrincipalID == "" {
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
		return "", nil, false, false
	}
	undelegated := identity.ActorID == "" && access.Identity.ActorID == ""
	if undelegated && privilegedOrDevelopment(r, h.Development, models.RoleAdmin) {
		return tenant, nil, false, true
	}
	if undelegated && HasRole(access, models.RoleFinOpsViewer) {
		return tenant, nil, true, true
	}
	return tenant, []string{identity.PrincipalID}, false, true
}

func (h *UsageHandler) requireFinOpsAdmin(w http.ResponseWriter, r *http.Request) (string, bool) {
	if h.Store == nil || h.Tenant == nil {
		Error(w, r, http.StatusServiceUnavailable, "RESOURCE_STORE_UNAVAILABLE", "FinOps resource store is not configured")
		return "", false
	}
	tenant, err := h.Tenant(r)
	if err != nil || tenant == "" {
		Error(w, r, http.StatusForbidden, "TENANT_REQUIRED", "verified tenant binding required")
		return "", false
	}
	access := GetWIFAccess(r.Context())
	if access == nil {
		if h.Development {
			return tenant, true
		}
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
		return "", false
	}
	identity := GetWIFIdentity(r.Context())
	if identity == nil || identity.PrincipalID == "" {
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
		return "", false
	}
	if identity.ActorID == "" && access.Identity.ActorID == "" && HasRole(access, models.RoleAdmin) {
		return tenant, true
	}
	Error(w, r, http.StatusForbidden, "FINOPS_FORBIDDEN", "administrator role required")
	return "", false
}

func (h *UsageHandler) requireFinOpsReader(w http.ResponseWriter, r *http.Request, roles ...models.IAMRole) (string, bool) {
	if h.Store == nil || h.Tenant == nil {
		Error(w, r, http.StatusServiceUnavailable, "RESOURCE_STORE_UNAVAILABLE", "FinOps resource store is not configured")
		return "", false
	}
	tenant, err := h.Tenant(r)
	if err != nil || tenant == "" {
		Error(w, r, http.StatusForbidden, "TENANT_REQUIRED", "verified tenant binding required")
		return "", false
	}
	access := GetWIFAccess(r.Context())
	if access == nil {
		if h.Development {
			return tenant, true
		}
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
		return "", false
	}
	identity := GetWIFIdentity(r.Context())
	if identity == nil || identity.PrincipalID == "" {
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
		return "", false
	}
	if identity.ActorID == "" && access.Identity.ActorID == "" && HasRole(access, roles...) {
		return tenant, true
	}
	Error(w, r, http.StatusForbidden, "FINOPS_FORBIDDEN", "FinOps reader role required")
	return "", false
}

func usageQueryError(w http.ResponseWriter, r *http.Request, message string) {
	Error(w, r, http.StatusBadRequest, "INVALID_QUERY", message)
}

// parseUsageFilter validates query parameters; unknown or repeated
// parameters and unknown enumeration values are rejected.
func parseUsageFilter(r *http.Request, allowed []string) (usageledger.Filter, error) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		// r.URL.Query() would drop an unparsable pair silently, and an exact
		// match filter that is dropped matches every record.
		return usageledger.Filter{}, errors.New("the query string is malformed")
	}
	tags, err := validateUsageQueryPairs(values, allowed)
	if err != nil {
		return usageledger.Filter{}, err
	}
	f := buildUsageFilterFromValues(values, tags)
	if err := validateUsageFilterEnums(f); err != nil {
		return f, err
	}
	if err := validateUsageFilterIDs(f); err != nil {
		return f, err
	}
	if err := parseUsageFilterBatchAndWindow(values, &f); err != nil {
		return f, err
	}
	return f, nil
}

func validateUsageQueryPairs(values url.Values, allowed []string) (map[string]string, error) {
	for _, name := range []string{"request_id", "client_request_id", "parent_request_id", "trace_id"} {
		// Present but empty must not read as "no filter": it would return an
		// unrelated record as the record of one call.
		if v, present := values[name]; present && len(v) == 1 && v[0] == "" {
			return nil, errors.New("query parameter " + strconv.Quote(name) + " must not be empty")
		}
	}
	known := make(map[string]bool, len(allowed))
	for _, name := range allowed {
		known[name] = true
	}
	tags := map[string]string{}
	for name, v := range values {
		if key, isTag := strings.CutPrefix(name, "tag."); isTag && usageledger.ValidTagKey(key) {
			if len(v) != 1 || len(tags) >= usageledger.MaxTags || !usageledger.ValidTagValue(v[0]) {
				return nil, errors.New("tag filters need one valid value each, at most " + strconv.Itoa(usageledger.MaxTags))
			}
			tags[key] = v[0]
			continue
		}
		if !known[name] {
			return nil, errors.New("unknown query parameter " + strconv.Quote(name))
		}
		if len(v) != 1 {
			return nil, errors.New("query parameter " + strconv.Quote(name) + " must appear once")
		}
		if len(v[0]) > usageledger.MaxTextLength {
			return nil, errors.New("query parameter " + strconv.Quote(name) + " is too long")
		}
	}
	return tags, nil
}

func buildUsageFilterFromValues(values url.Values, tags map[string]string) usageledger.Filter {
	f := usageledger.Filter{
		Plane: values.Get("plane"), Provider: values.Get("provider"),
		ResourceID: values.Get("resource_id"), Operation: values.Get("operation"),
		ModelID: values.Get("model_id"), ToolName: values.Get("tool_name"),
		SkillName: values.Get("skill"), ResourceDigest: values.Get("resource_digest"),
		ActorID: values.Get("actor_id"), PrincipalID: values.Get("principal_id"), ClientID: values.Get("client_id"),
		AccessPointID: values.Get("access_point_id"), CallerKind: values.Get("caller_kind"),
		BudgetID: values.Get("budget_id"), Status: values.Get("status"), Source: values.Get("source"),
		ErrorClass: values.Get("error_class"), PolicyID: values.Get("policy_id"), PolicyRule: values.Get("policy_rule"),
		UsageBound: values.Get("usage_bound"), Harness: values.Get("harness"), HookDecision: values.Get("hook_decision"), CostBasis: values.Get("cost_basis"),
		BillingTier: values.Get("billing_tier"), WorkflowLoop: values.Get("workflow_loop"), ActorOrigin: values.Get("actor_origin"),
		RequestID: values.Get("request_id"), ClientRequestID: values.Get("client_request_id"),
		ParentRequestID: values.Get("parent_request_id"), TraceID: values.Get("trace_id"),
	}
	if len(tags) > 0 {
		f.Tags = tags
	}
	return f
}

func parseUsageFilterBatchAndWindow(values url.Values, f *usageledger.Filter) error {
	if raw := values.Get("batch"); raw != "" {
		b, err := strconv.ParseBool(raw)
		if err != nil || (raw != "true" && raw != "false") {
			return errors.New("batch must be true or false")
		}
		f.Batch = &b
	}
	for name, target := range map[string]*time.Time{"since": &f.Since, "until": &f.Until} {
		if raw := values.Get(name); raw != "" {
			t, err := time.Parse(time.RFC3339Nano, raw)
			if err != nil {
				return errors.New(name + " must be an RFC3339 timestamp")
			}
			*target = t.UTC()
		}
	}
	if !f.Since.IsZero() && !f.Until.IsZero() && !f.Until.After(f.Since) {
		return errors.New("until must be after since")
	}
	return nil
}

func validateUsageFilterEnums(f usageledger.Filter) error {
	switch f.Plane {
	case "", usageledger.PlaneLLM, usageledger.PlaneMCP, usageledger.PlaneA2A, usageledger.PlaneSkills, usageledger.PlaneMemory:
	default:
		return errors.New("plane must be llmplex, mcplex, a2aplex, skillsplex or memplex")
	}
	switch f.CallerKind {
	case "", "agent", "user", "client":
	default:
		return errors.New("caller_kind must be agent, user or client")
	}
	switch f.Status {
	case "", usageledger.StatusOK, usageledger.StatusError, usageledger.StatusDenied, usageledger.StatusUnknown:
	default:
		return errors.New("status must be ok, error, denied or unknown")
	}
	switch f.Source {
	case "", usageledger.SourceManaged, usageledger.SourceReported, usageledger.SourceEgressCallout:
	default:
		return errors.New("source must be managed, reported or egress_callout")
	}
	switch f.CostBasis {
	case "", usageledger.BasisSettled, usageledger.BasisEstimated, usageledger.BasisReported, usageledger.BasisCached, usageledger.BasisUnknown:
	default:
		return errors.New("cost_basis must be settled, estimated, reported, cached or unknown")
	}
	switch f.UsageBound {
	case "", usageledger.UsageLowerBound, usageledger.UsageAmbiguous, usageledger.UsagePartial, usageledger.UsageBoundNone:
	default:
		return errors.New("usage_bound must be lower_bound, ambiguous, partial or none")
	}
	return validateFinOpsFilterEnums(f)
}

func validateFinOpsFilterEnums(f usageledger.Filter) error {
	switch f.BillingTier {
	case "", usageledger.BillingTierIncludedPool, usageledger.BillingTier1PPAYG, usageledger.BillingTier3PPAYG, usageledger.BillingTierPayGo, usageledger.BillingTierUnknown:
	default:
		return errors.New("billing_tier must be included_pool, 1p_payg, 3p_payg, paygo or unknown")
	}
	switch f.WorkflowLoop {
	case "", usageledger.WorkflowLoopInner, usageledger.WorkflowLoopOuter, usageledger.WorkflowLoopUnknown:
	default:
		return errors.New("workflow_loop must be inner_loop, outer_loop or unknown")
	}
	switch f.ActorOrigin {
	case "", usageledger.ActorOriginHuman, usageledger.ActorOriginAgent, usageledger.ActorOriginUnknown:
	default:
		return errors.New("actor_origin must be human, agent or unknown")
	}
	return nil
}

func validateUsageFilterIDs(f usageledger.Filter) error {
	if f.RequestID != "" && !requestIDPattern.MatchString(f.RequestID) {
		return errors.New("request_id must be 1 to 128 characters of A-Z a-z 0-9 . _ : -")
	}
	if f.ParentRequestID != "" && !requestIDPattern.MatchString(f.ParentRequestID) {
		return errors.New("parent_request_id must be 1 to 128 characters of A-Z a-z 0-9 . _ : -")
	}
	if f.ClientRequestID != "" && clientRequestID(f.ClientRequestID) == "" {
		return errors.New("client_request_id must be 1 to 128 characters of A-Z a-z 0-9 . _ : -")
	}
	if f.TraceID != "" && (!traceIDPattern.MatchString(f.TraceID) || f.TraceID == strings.Repeat("0", 32)) {
		return errors.New("trace_id must be 32 lower-case hexadecimal characters, not all zero")
	}
	if f.HookDecision != "" && !usageledger.ValidHookDecision(f.HookDecision) {
		return errors.New("hook_decision must be allow, deny, transform, error, skipped or none")
	}
	return nil
}

// ListRecords returns one page of records, newest first.
// GET /api/v1/usage/records
func (h *UsageHandler) ListRecords(w http.ResponseWriter, r *http.Request) {
	tenant, visibility, masked, ok := h.finopsScope(w, r)
	if !ok {
		return
	}
	filter, err := parseUsageFilter(r, usageListParams)
	if err != nil {
		usageQueryError(w, r, err.Error())
		return
	}
	if h.rejectFinOpsIdentityFilter(w, r, masked, filter) {
		return
	}
	filter.Visibility = visibility
	limit := 0
	if raw := r.URL.Query().Get("limit"); raw != "" {
		limit, err = strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > usageledger.MaxLimit {
			usageQueryError(w, r, "limit must be between 1 and "+strconv.Itoa(usageledger.MaxLimit))
			return
		}
	}
	cursor := r.URL.Query().Get("cursor")
	if cursor != "" {
		if _, err := usageledger.DecodeCursor(cursor); err != nil {
			usageQueryError(w, r, "cursor is malformed")
			return
		}
	}
	page, err := h.Ledger.List(r.Context(), tenant, usageledger.Query{Filter: filter, Limit: limit, Cursor: cursor})
	if err != nil {
		h.storeError(w, r, err)
		return
	}
	if masked {
		for i := range page.Records {
			h.maskRecord(tenant, &page.Records[i])
		}
	} else if visibility != nil {
		// A caller reading its own records sees attempts, not which
		// backends a routed model is built from.
		for i := range page.Records {
			page.Records[i].RedactRouting()
		}
	}
	if enforcingView(w, r) {
		for i := range page.Records {
			page.Records[i].Hooks = enforcingHooks(page.Records[i].Hooks)
		}
	}
	JSON(w, http.StatusOK, page)
}

// resolveRecord resolves a visible usage record by internal Record.ID ("ul_...")
// or, when Get returns ErrNotFound and id is a valid RequestID ("req-..."), by
// RequestID (falling back to ParentRequestID), preferring authoritative managed
// records over reported records.
func (h *UsageHandler) resolveRecord(ctx context.Context, tenant, id string, visibility []string) (usageledger.Record, error) {
	record, err := h.Ledger.Get(ctx, tenant, id)
	if err == nil {
		if record.TenantID != tenant || !(usageledger.Filter{Visibility: visibility}).Matches(record) {
			return usageledger.Record{}, usageledger.ErrNotFound
		}
		return record, nil
	}
	if !errors.Is(err, usageledger.ErrNotFound) || !requestIDPattern.MatchString(id) {
		return usageledger.Record{}, err
	}
	pickBest := func(recs []usageledger.Record) (usageledger.Record, bool) {
		var best *usageledger.Record
		for i := range recs {
			r := &recs[i]
			if r.TenantID != tenant || !(usageledger.Filter{Visibility: visibility}).Matches(*r) {
				continue
			}
			if best == nil {
				best = r
				continue
			}
			if !usageledger.IsAuthoritativeManagedSource(best.Source) && usageledger.IsAuthoritativeManagedSource(r.Source) {
				best = r
				continue
			}
			if best.Status == usageledger.StatusDenied && r.Status != usageledger.StatusDenied && r.Source == best.Source {
				best = r
			}
		}
		if best == nil {
			return usageledger.Record{}, false
		}
		return *best, true
	}
	page, lErr := h.Ledger.List(ctx, tenant, usageledger.Query{
		Filter: usageledger.Filter{RequestID: id, Visibility: visibility},
		Limit:  50,
	})
	if lErr != nil {
		return usageledger.Record{}, lErr
	}
	if found, ok := pickBest(page.Records); ok {
		return found, nil
	}
	parentPage, pErr := h.Ledger.List(ctx, tenant, usageledger.Query{
		Filter: usageledger.Filter{ParentRequestID: id, Visibility: visibility},
		Limit:  50,
	})
	if pErr != nil {
		return usageledger.Record{}, pErr
	}
	if found, ok := pickBest(parentPage.Records); ok {
		return found, nil
	}
	return usageledger.Record{}, usageledger.ErrNotFound
}

// GetRecord returns one visible record.
// GET /api/v1/usage/records/{id}
func (h *UsageHandler) GetRecord(w http.ResponseWriter, r *http.Request) {
	tenant, visibility, masked, ok := h.finopsScope(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	if id == "" {
		id = r.PathValue("id")
	}
	if id == "" || len(id) > usageledger.MaxTextLength {
		Error(w, r, http.StatusNotFound, "NOT_FOUND", "usage record not found")
		return
	}
	record, err := h.resolveRecord(r.Context(), tenant, id, visibility)
	if err != nil {
		h.storeError(w, r, err)
		return
	}
	if masked {
		h.maskRecord(tenant, &record)
	} else if visibility != nil {
		record.RedactRouting()
	}
	if enforcingView(w, r) {
		record.Hooks = enforcingHooks(record.Hooks)
	}
	detail := usageRecordDetail{Record: record}
	if h.Feedback != nil {
		if latest, err := h.Feedback.Latest(r.Context(), tenant, []string{record.ID}); err == nil {
			if fb, ok := latest[record.ID]; ok {
				if masked {
					h.maskFeedback(tenant, &fb)
				}
				detail.Feedback = &fb
			}
		}
	}
	JSON(w, http.StatusOK, detail)
}

// usageRecordDetail is a record with its latest feedback.
type usageRecordDetail struct {
	usageledger.Record
	Feedback *usageledger.Feedback `json:"feedback,omitempty"`
}

// UsageRecordDetail is the public wire shape of a single ledger record with optional latest feedback.
type UsageRecordDetail = usageRecordDetail

// Summary aggregates visible records.
// GET /api/v1/usage/summary
func (h *UsageHandler) Summary(w http.ResponseWriter, r *http.Request) {
	tenant, visibility, masked, ok := h.finopsScope(w, r)
	if !ok {
		return
	}
	filter, err := parseUsageFilter(r, usageSummaryParams)
	if err != nil {
		usageQueryError(w, r, err.Error())
		return
	}
	if h.rejectFinOpsIdentityFilter(w, r, masked, filter) {
		return
	}
	filter.Visibility = visibility
	rawGroupBy := r.URL.Query().Get("group_by")
	rawBy := r.URL.Query().Get("by")
	if rawGroupBy != "" && rawBy != "" && rawGroupBy != rawBy {
		usageQueryError(w, r, "specify group_by or by, not conflicting values")
		return
	}
	if rawGroupBy == "" {
		rawGroupBy = rawBy
	}
	groupBy, err := usageledger.ParseGroupBy(rawGroupBy)
	if err != nil {
		usageQueryError(w, r, "group_by must be a comma-separated subset of "+strings.Join(usageledger.GroupByFields, ",")+" or tag:<key>")
		return
	}
	bucket := r.URL.Query().Get("bucket")
	if usageledger.ValidateBucket(bucket) != nil {
		usageQueryError(w, r, "bucket must be hour or day")
		return
	}
	query := usageledger.SummaryQuery{Filter: filter, GroupBy: groupBy, Bucket: bucket, WriteLoss: h.WriteLoss}
	switch r.URL.Query().Get("merge_sources") {
	case "", "false":
	case "true":
		if filter.Source != "" {
			usageQueryError(w, r, "merge_sources applies only without a source filter")
			return
		}
		query.MergeSources = true
	default:
		usageQueryError(w, r, "merge_sources must be true or false")
		return
	}
	switch r.URL.Query().Get("feedback") {
	case "", "false":
	case "true":
		if h.Feedback == nil {
			Error(w, r, http.StatusServiceUnavailable, "FEEDBACK_UNAVAILABLE", "feedback is not configured")
			return
		}
		query.Feedback = h.Feedback
	default:
		usageQueryError(w, r, "feedback must be true or false")
		return
	}
	var includeZeroSeats bool
	switch r.URL.Query().Get("include_zero_usage_seats") {
	case "", "false":
	case "true":
		includeZeroSeats = true
	default:
		usageQueryError(w, r, "include_zero_usage_seats must be true or false")
		return
	}
	rosterID := strings.TrimSpace(r.URL.Query().Get("roster_id"))
	if rosterID != "" && !includeZeroSeats {
		usageQueryError(w, r, "roster_id applies only when include_zero_usage_seats=true")
		return
	}
	if includeZeroSeats {
		if visibility != nil {
			Error(w, r, http.StatusForbidden, "FORBIDDEN", "zero-usage licensed seat reporting requires the admin role")
			return
		}
		if len(groupBy) != 1 || groupBy[0] != "principal_id" || bucket != "" {
			usageQueryError(w, r, "include_zero_usage_seats=true requires group_by=principal_id without bucket")
			return
		}
		if rosterID == "" {
			rosterID = roster.DefaultRosterID
		}
		if !roster.ValidRosterID(rosterID) {
			usageQueryError(w, r, "roster_id must match [A-Za-z0-9][A-Za-z0-9._-]{0,63}")
			return
		}
		if h.Store == nil {
			Error(w, r, http.StatusServiceUnavailable, "ROSTER_UNAVAILABLE", "licensed roster storage is unavailable")
			return
		}
	}

	summary, err := usageledger.Summarize(r.Context(), h.Ledger, tenant, query)
	if err != nil {
		h.storeError(w, r, err)
		return
	}
	if includeZeroSeats && !h.attachZeroUsageSeats(w, r, tenant, rosterID, filter.PrincipalID, &summary) {
		return
	}
	if masked {
		h.maskSummary(tenant, &summary)
	}
	JSON(w, http.StatusOK, summary)
}

func (h *UsageHandler) attachZeroUsageSeats(w http.ResponseWriter, r *http.Request, tenant, rosterID, principalFilter string, summary *usageledger.Summary) bool {
	seats, serr := roster.LoadActiveSeats(r.Context(), h.Store, tenant, rosterID, h.now())
	if serr != nil {
		rosterStoreError(w, r, serr)
		return false
	}
	if principalFilter != "" {
		filtered := seats[:0]
		for _, seat := range seats {
			if seat.PrincipalID == principalFilter {
				filtered = append(filtered, seat)
			}
		}
		seats = filtered
	}
	summary.LicensedRosterID = rosterID
	totalSeats := len(seats)
	summary.LicensedSeatsTotal = &totalSeats
	if summary.Truncated {
		summary.ZeroUsageSeatsCount = nil
		summary.Notes = append(summary.Notes, "summary was truncated; zero-usage licensed seats cannot be determined and were omitted")
		return true
	}
	seenPrincipals := make(map[string]struct{}, len(summary.Groups))
	for _, g := range summary.Groups {
		if pid := g.Key["principal_id"]; pid != "" {
			seenPrincipals[pid] = struct{}{}
		}
	}
	zeroCount := 0
	for _, seat := range seats {
		if _, ok := seenPrincipals[seat.PrincipalID]; ok {
			continue
		}
		g := usageledger.SummaryGroup{
			Key:           map[string]string{"principal_id": seat.PrincipalID},
			Tokens:        map[string]int64{},
			TokensUnknown: map[string]int64{},
			Cost:          []usageledger.CostTotal{},
		}
		if seat.DisplayName != "" {
			g.Labels = map[string]string{"principal_id": seat.DisplayName}
		}
		summary.Groups = append(summary.Groups, g)
		zeroCount++
	}
	summary.ZeroUsageSeatsCount = &zeroCount
	return true
}

func (h *UsageHandler) storeError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, usageledger.ErrNotFound):
		Error(w, r, http.StatusNotFound, "NOT_FOUND", "usage record not found")
	case errors.Is(err, usageledger.ErrInvalid):
		usageQueryError(w, r, "invalid usage query")
	default:
		Error(w, r, http.StatusInternalServerError, "USAGE_LEDGER_ERROR", "usage ledger unavailable")
	}
}
