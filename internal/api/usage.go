package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/attestation"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// UsageHandler serves the tenant-scoped usage ledger under /api/v1/usage.
// Administrators read every record of their tenant; other callers read only
// records in which they are the principal or the actor.
type UsageHandler struct {
	// VisibleQuotaState reads an attempt with the same authorization as quota attempt detail.
	VisibleQuotaState func(*http.Request, string, string) string
	Ledger            usageledger.Store
	Attestations      *attestation.Store
	Tenant            TenantResolver
	Development       bool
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

// traceIDPattern is a W3C trace id: 32 lower-case hexadecimal characters that
// are not all zero.
var traceIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

var (
	usageFilterParams  = []string{"plane", "provider", "resource_id", "operation", "model_id", "tool_name", "skill", "resource_digest", "actor_id", "principal_id", "client_id", "access_point_id", "caller_kind", "budget_id", "status", "source", "error_class", "policy_id", "policy_rule", "usage_bound", "batch", "harness", "hook_decision", "cost_basis", "request_id", "client_request_id", "parent_request_id", "trace_id", "since", "until"}
	usageListParams    = append(append([]string{}, usageFilterParams...), "limit", "cursor")
	usageSummaryParams = append(append([]string{}, usageFilterParams...), "group_by", "by", "bucket", "merge_sources", "feedback")
)

// scope resolves the tenant and the caller's visibility. A nil visibility
// means tenant-wide (administrator) access.
func (h *UsageHandler) scope(w http.ResponseWriter, r *http.Request) (string, []string, bool) {
	if h.Ledger == nil || h.Tenant == nil {
		Error(w, r, http.StatusServiceUnavailable, "USAGE_LEDGER_UNAVAILABLE", "usage ledger is not configured")
		return "", nil, false
	}
	tenant, err := h.Tenant(r)
	if err != nil || tenant == "" {
		Error(w, r, http.StatusForbidden, "TENANT_REQUIRED", "verified tenant binding required")
		return "", nil, false
	}
	access := GetWIFAccess(r.Context())
	if access == nil {
		if h.Development {
			return tenant, nil, true
		}
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
		return "", nil, false
	}
	identity := GetWIFIdentity(r.Context())
	if identity == nil || identity.PrincipalID == "" {
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
		return "", nil, false
	}
	if identity.ActorID == "" && privilegedOrDevelopment(r, h.Development, models.RoleAdmin) {
		return tenant, nil, true
	}
	return tenant, []string{identity.PrincipalID}, true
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
	for _, name := range []string{"request_id", "client_request_id", "parent_request_id", "trace_id"} {
		// Present but empty must not read as "no filter": it would return an
		// unrelated record as the record of one call.
		if v, present := values[name]; present && len(v) == 1 && v[0] == "" {
			return usageledger.Filter{}, errors.New("query parameter " + strconv.Quote(name) + " must not be empty")
		}
	}
	known := map[string]bool{}
	for _, name := range allowed {
		known[name] = true
	}
	tags := map[string]string{}
	for name, v := range values {
		if key, isTag := strings.CutPrefix(name, "tag."); isTag && usageledger.ValidTagKey(key) {
			if len(v) != 1 || len(tags) >= usageledger.MaxTags || !usageledger.ValidTagValue(v[0]) {
				return usageledger.Filter{}, errors.New("tag filters need one valid value each, at most " + strconv.Itoa(usageledger.MaxTags))
			}
			tags[key] = v[0]
			continue
		}
		if !known[name] {
			return usageledger.Filter{}, errors.New("unknown query parameter " + strconv.Quote(name))
		}
		if len(v) != 1 {
			return usageledger.Filter{}, errors.New("query parameter " + strconv.Quote(name) + " must appear once")
		}
		if len(v[0]) > usageledger.MaxTextLength {
			return usageledger.Filter{}, errors.New("query parameter " + strconv.Quote(name) + " is too long")
		}
	}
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
		RequestID: values.Get("request_id"), ClientRequestID: values.Get("client_request_id"),
		ParentRequestID: values.Get("parent_request_id"), TraceID: values.Get("trace_id"),
	}
	if len(tags) > 0 {
		f.Tags = tags
	}
	switch f.Plane {
	case "", usageledger.PlaneLLM, usageledger.PlaneMCP, usageledger.PlaneA2A, usageledger.PlaneSkills, usageledger.PlaneMemory:
	default:
		return f, errors.New("plane must be llmplex, mcplex, a2aplex, skillsplex or memplex")
	}
	switch f.CallerKind {
	case "", "agent", "user", "client":
	default:
		return f, errors.New("caller_kind must be agent, user or client")
	}
	switch f.Status {
	case "", usageledger.StatusOK, usageledger.StatusError, usageledger.StatusDenied, usageledger.StatusUnknown:
	default:
		return f, errors.New("status must be ok, error, denied or unknown")
	}
	switch f.Source {
	case "", usageledger.SourceManaged, usageledger.SourceReported, usageledger.SourceEgressCallout:
	default:
		return f, errors.New("source must be managed, reported or egress_callout")
	}
	switch f.CostBasis {
	case "", usageledger.BasisSettled, usageledger.BasisEstimated, usageledger.BasisReported, usageledger.BasisCached, usageledger.BasisUnknown:
	default:
		return f, errors.New("cost_basis must be settled, estimated, reported, cached or unknown")
	}
	// The correlation ids are validated like the values the ledger stores: the
	// request id middleware's pattern, the client request id pattern of
	// X-Client-Request-Id, and a W3C trace id.
	if f.RequestID != "" && !requestIDPattern.MatchString(f.RequestID) {
		return f, errors.New("request_id must be 1 to 128 characters of A-Z a-z 0-9 . _ : -")
	}
	if f.ParentRequestID != "" && !requestIDPattern.MatchString(f.ParentRequestID) {
		return f, errors.New("parent_request_id must be 1 to 128 characters of A-Z a-z 0-9 . _ : -")
	}
	if f.ClientRequestID != "" && clientRequestID(f.ClientRequestID) == "" {
		return f, errors.New("client_request_id must be 1 to 128 characters of A-Z a-z 0-9 . _ : -")
	}
	if f.TraceID != "" && (!traceIDPattern.MatchString(f.TraceID) || f.TraceID == strings.Repeat("0", 32)) {
		return f, errors.New("trace_id must be 32 lower-case hexadecimal characters, not all zero")
	}
	if f.HookDecision != "" && !usageledger.ValidHookDecision(f.HookDecision) {
		return f, errors.New("hook_decision must be allow, deny, transform, error, skipped or none")
	}
	switch f.UsageBound {
	case "", usageledger.UsageLowerBound, usageledger.UsageAmbiguous, usageledger.UsagePartial, usageledger.UsageBoundNone:
	default:
		return f, errors.New("usage_bound must be lower_bound, ambiguous, partial or none")
	}
	if raw := values.Get("batch"); raw != "" {
		b, err := strconv.ParseBool(raw)
		if err != nil || (raw != "true" && raw != "false") {
			return f, errors.New("batch must be true or false")
		}
		f.Batch = &b
	}
	for name, target := range map[string]*time.Time{"since": &f.Since, "until": &f.Until} {
		if raw := values.Get(name); raw != "" {
			t, err := time.Parse(time.RFC3339Nano, raw)
			if err != nil {
				return f, errors.New(name + " must be an RFC3339 timestamp")
			}
			*target = t.UTC()
		}
	}
	if !f.Since.IsZero() && !f.Until.IsZero() && !f.Until.After(f.Since) {
		return f, errors.New("until must be after since")
	}
	return f, nil
}

// ListRecords returns one page of records, newest first.
// GET /api/v1/usage/records
func (h *UsageHandler) ListRecords(w http.ResponseWriter, r *http.Request) {
	tenant, visibility, ok := h.scope(w, r)
	if !ok {
		return
	}
	filter, err := parseUsageFilter(r, usageListParams)
	if err != nil {
		usageQueryError(w, r, err.Error())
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
	if visibility != nil {
		// A caller reading its own records sees attempts, not which
		// backends a routed model is built from.
		for i := range page.Records {
			page.Records[i].RedactRouting()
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
	tenant, visibility, ok := h.scope(w, r)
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
	if visibility != nil {
		record.RedactRouting()
	}
	detail := usageRecordDetail{Record: record}
	if h.Feedback != nil {
		if latest, err := h.Feedback.Latest(r.Context(), tenant, []string{record.ID}); err == nil {
			if fb, ok := latest[record.ID]; ok {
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
	tenant, visibility, ok := h.scope(w, r)
	if !ok {
		return
	}
	filter, err := parseUsageFilter(r, usageSummaryParams)
	if err != nil {
		usageQueryError(w, r, err.Error())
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
	summary, err := usageledger.Summarize(r.Context(), h.Ledger, tenant, query)
	if err != nil {
		h.storeError(w, r, err)
		return
	}
	JSON(w, http.StatusOK, summary)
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
