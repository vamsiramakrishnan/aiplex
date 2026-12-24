package budgets

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// KindTopUpRequest is the resources.Store kind for self-service budget top-up requests.
	KindTopUpRequest = "budget-topup-request"

	// KindBulkAdjustmentRun is the resources.Store kind for idempotent bulk adjustment runs.
	KindBulkAdjustmentRun = "budget-bulk-adjustment-run"
)

// Lifecycle statuses of a TopUpRequest.
const (
	TopUpStatusPending   = "pending"
	TopUpStatusApproving = "approving"
	TopUpStatusApproved  = "approved"
	TopUpStatusRejected  = "rejected"
	TopUpStatusExpired   = "expired"
	TopUpStatusCanceled  = "canceled"
)

// Decision actions passed to TopUpRequestStore.ClaimDecision.
const (
	TopUpDecisionApprove = "approve"
	TopUpDecisionReject  = "reject"
)

// Bounds for TopUpRequest, survey validation, and bulk adjustment runs.
const (
	MaxTopUpJustificationBytes    = 2000
	MaxTopUpSurveyEntries         = 16
	MaxTopUpSurveyKeyBytes        = 64
	MaxTopUpSurveyValueBytes      = 512
	MaxTopUpSurveyAllowedValues   = 32
	MaxTopUpApproverGroups        = 32
	MaxTopUpApproverRoles         = 16
	MaxTopUpApproverNoteBytes     = 1000
	DefaultMaxPendingPerWindow    = 1
	DefaultMaxPendingPerPrincipal = 5
	MaxBulkAdjustmentRows         = 2000
)

var (
	// ErrSelfApproval indicates the requester attempted to decide their own top-up request.
	ErrSelfApproval = errors.New("budgets: self-approval is not allowed")

	// ErrTopUpForbidden indicates the caller is not authorized to decide a top-up request.
	ErrTopUpForbidden = errors.New("budgets: top-up decision forbidden")

	// ErrInvalidTransition indicates the top-up request state cannot transition as requested.
	ErrInvalidTransition = errors.New("budgets: invalid top-up state transition")

	// ErrDuplicatePendingTopUp indicates an active pending top-up request already exists for this budget window.
	ErrDuplicatePendingTopUp = errors.New("budgets: pending top-up request already exists for this budget window")

	// ErrTooManyPendingTopUps indicates the principal has reached the maximum number of active pending top-up requests.
	ErrTooManyPendingTopUps = errors.New("budgets: too many pending top-up requests for principal")

	// ErrTopUpInvalid indicates a malformed top-up request, survey payload, filter, or bulk run.
	ErrTopUpInvalid = errors.New("budgets: invalid top-up request")

	// ErrTopUpExpired indicates the top-up request has passed its expiration time.
	ErrTopUpExpired = errors.New("budgets: top-up request expired")

	topUpRequestIDPattern = regexp.MustCompile(`^tur_[0-9a-f]{24}$`)
	sha256HexPattern      = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// TopUpReceipt records cryptographic receipt metadata attached to a finalized top-up decision.
type TopUpReceipt struct {
	KeyID         string    `json:"key_id,omitempty"`
	PayloadSHA256 string    `json:"payload_sha256,omitempty"`
	Signature     string    `json:"signature,omitempty"`
	Signed        bool      `json:"signed"`
	RecordedAt    time.Time `json:"recorded_at"`
}

// Clone returns a copy of r with UTC-normalized timestamps.
func (r *TopUpReceipt) Clone() *TopUpReceipt {
	if r == nil {
		return nil
	}
	cp := *r
	if !cp.RecordedAt.IsZero() {
		cp.RecordedAt = cp.RecordedAt.UTC()
	}
	return &cp
}

// TopUpRequest captures a principal's self-service budget top-up request and approval lifecycle.
type TopUpRequest struct {
	ID                string            `json:"id"`
	TenantID          string            `json:"tenant_id"`
	BudgetID          string            `json:"budget_id"`
	OverrideGroup     string            `json:"override_group,omitempty"`
	ScopeKey          string            `json:"scope_key"`
	PrincipalID       string            `json:"principal_id"`
	PrincipalDisplay  string            `json:"principal_display,omitempty"`
	WindowID          string            `json:"window_id,omitempty"`
	WindowStart       time.Time         `json:"window_start,omitempty"`
	WindowEnd         time.Time         `json:"window_end,omitempty"`
	Unit              string            `json:"unit"`
	Currency          string            `json:"currency,omitempty"`
	RequestedAmount   string            `json:"requested_amount"`
	ApprovedAmount    string            `json:"approved_amount,omitempty"`
	Justification     string            `json:"justification"`
	SurveyResponses   map[string]string `json:"survey_responses,omitempty"`
	ApproverGroups    []string          `json:"approver_groups,omitempty"`
	ApproverRoles     []string          `json:"approver_roles,omitempty"`
	Status            string            `json:"status"`
	PendingDecision   string            `json:"pending_decision,omitempty"`
	CreatedAt         time.Time         `json:"created_at"`
	UpdatedAt         time.Time         `json:"updated_at"`
	ExpiresAt         time.Time         `json:"expires_at"`
	DecidedBy         string            `json:"decided_by,omitempty"`
	DecidedAt         *time.Time        `json:"decided_at,omitempty"`
	ApproverNote      string            `json:"approver_note,omitempty"`
	AdjustmentID      string            `json:"adjustment_id,omitempty"`
	AdjustmentEntryID string            `json:"adjustment_entry_id,omitempty"`
	Receipt           *TopUpReceipt     `json:"receipt,omitempty"`
	Revision          uint64            `json:"revision,omitempty"`
}

// Clone returns a deep copy of TopUpRequest with isolated maps, slices, and pointers.
func (r TopUpRequest) Clone() TopUpRequest {
	r.SurveyResponses = maps.Clone(r.SurveyResponses)
	r.ApproverGroups = slices.Clone(r.ApproverGroups)
	r.ApproverRoles = slices.Clone(r.ApproverRoles)
	if r.DecidedAt != nil {
		t := r.DecidedAt.UTC()
		r.DecidedAt = &t
	}
	r.Receipt = r.Receipt.Clone()
	return r
}

// TopUpSurveyQuestion defines one configured survey question for self-service top-up requests.
type TopUpSurveyQuestion struct {
	Key           string   `json:"key"`
	Prompt        string   `json:"prompt"`
	Required      bool     `json:"required,omitempty"`
	AllowedValues []string `json:"allowed_values,omitempty"`
}

// TopUpApprover identifies the verified principal deciding a top-up request.
type TopUpApprover struct {
	PrincipalID       string
	ActorID           string
	Delegated         bool
	Roles             []string
	Groups            []string
	AllowSelfApproval bool
}

// TopUpFilter narrows List results within a tenant.
type TopUpFilter struct {
	PrincipalID string
	BudgetID    string
	Status      string
	Limit       int
}

// BulkAdjustmentRowResult records the per-row outcome of a bulk adjustment run.
type BulkAdjustmentRowResult struct {
	Row          int    `json:"row"`
	ScopeKey     string `json:"scope_key"`
	PrincipalID  string `json:"principal_id,omitempty"`
	Mode         string `json:"mode,omitempty"`
	Amount       string `json:"amount,omitempty"`
	AdjustmentID string `json:"adjustment_id,omitempty"`
	EntryID      string `json:"entry_id,omitempty"`
	Status       string `json:"status"`
	Error        string `json:"error,omitempty"`
}

// BulkAdjustmentRun records an idempotent bulk adjustment operation persisted under KindBulkAdjustmentRun.
type BulkAdjustmentRun struct {
	// Pending pins the payload before row writes. It can never be replayed
	// as a completed receipt, including after an interrupted batch.
	Pending bool `json:"pending,omitempty"`
	// ClaimedAt is when a later request took over a run that was cut off. 2.2.0
	// cannot read a run with it, so a first claim and a result go without.
	ClaimedAt      time.Time                 `json:"claimed_at,omitzero"`
	ID             string                    `json:"id"`
	TenantID       string                    `json:"tenant_id,omitempty"`
	IdempotencyKey string                    `json:"idempotency_key"`
	BudgetID       string                    `json:"budget_id"`
	RequestSHA256  string                    `json:"request_sha256"`
	CreatedBy      string                    `json:"created_by,omitempty"`
	CreatedAt      time.Time                 `json:"created_at"`
	DryRun         bool                      `json:"dry_run,omitempty"`
	Total          int                       `json:"total"`
	Applied        int                       `json:"applied"`
	Failed         int                       `json:"failed"`
	Results        []BulkAdjustmentRowResult `json:"results,omitempty"`
	Revision       uint64                    `json:"revision,omitempty"`
}

// Clone returns a deep copy of BulkAdjustmentRun.
func (r BulkAdjustmentRun) Clone() BulkAdjustmentRun {
	r.Results = slices.Clone(r.Results)
	return r
}

// NewTopUpRequestID generates a random top-up request ID formatted as "tur_<24-hex>".
func NewTopUpRequestID() (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate top-up request id: %w", err)
	}
	return "tur_" + hex.EncodeToString(b[:]), nil
}

// ValidTopUpRequestID reports whether id matches "tur_<24-hex>".
func ValidTopUpRequestID(id string) bool {
	return topUpRequestIDPattern.MatchString(id)
}

// ValidTopUpStatus reports whether status is a recognized top-up request status.
func ValidTopUpStatus(status string) bool {
	switch status {
	case TopUpStatusPending, TopUpStatusApproving, TopUpStatusApproved,
		TopUpStatusRejected, TopUpStatusExpired, TopUpStatusCanceled:
		return true
	default:
		return false
	}
}

// DecodeTopUpRequest parses a saved TopUpRequest strictly (unknown fields refused)
// and verifies its id equals the resource id.
func DecodeTopUpRequest(id string, raw []byte) (TopUpRequest, error) {
	var req TopUpRequest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return TopUpRequest{}, fmt.Errorf("%w: invalid top-up request specification: %v", ErrTopUpInvalid, err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return TopUpRequest{}, fmt.Errorf("%w: invalid top-up request specification: trailing data", ErrTopUpInvalid)
	}
	if req.ID != id {
		return TopUpRequest{}, fieldErr("id", "id %q must equal the resource id %q", req.ID, id)
	}
	return req, nil
}

// Validate checks all structural and domain invariants of a TopUpRequest.
func (r TopUpRequest) Validate() error {
	if err := validateTopUpIdentityFields(r); err != nil {
		return err
	}
	if err := validateTopUpAmountAndWindow(r); err != nil {
		return err
	}
	if err := validateTopUpTextAndSelectors(r); err != nil {
		return err
	}
	return validateTopUpDecisionFields(r)
}

func validateTopUpIdentityFields(r TopUpRequest) error {
	if !ValidTopUpRequestID(r.ID) {
		return fieldErr("id", "id must match ^tur_[0-9a-f]{24}$")
	}
	if r.TenantID == "" || !isPrintableBounded(r.TenantID, 512, false) {
		return fieldErr("tenant_id", "tenant_id must be bounded printable text")
	}
	if !idPattern.MatchString(r.BudgetID) {
		return fieldErr("budget_id", "budget_id must match [A-Za-z0-9][A-Za-z0-9._-]{0,63}")
	}
	if r.OverrideGroup != "" && !idPattern.MatchString(r.OverrideGroup) {
		return fieldErr("override_group", "override_group must match [A-Za-z0-9][A-Za-z0-9._-]{0,63}")
	}
	if r.PrincipalID == "" || !isPrintableBounded(r.PrincipalID, 512, false) {
		return fieldErr("principal_id", "principal_id must be bounded printable text")
	}
	wantScope := "principal:" + r.PrincipalID
	if !text(r.ScopeKey, 1024) || r.ScopeKey != wantScope {
		return fieldErr("scope_key", "scope_key must equal %q", wantScope)
	}
	if r.PrincipalDisplay != "" && !isPrintableBounded(r.PrincipalDisplay, 256, true) {
		return fieldErr("principal_display", "principal_display must be bounded printable text")
	}
	return nil
}

func validateTopUpAmountAndWindow(r TopUpRequest) error {
	if r.WindowID != "" && !idPattern.MatchString(r.WindowID) {
		return fieldErr("window_id", "window_id must match [A-Za-z0-9][A-Za-z0-9._-]{0,63}")
	}
	if !r.WindowStart.IsZero() || !r.WindowEnd.IsZero() {
		if !validAdjustmentTime(r.WindowStart) || !validAdjustmentTime(r.WindowEnd) {
			return fieldErr("window_start", "window_start and window_end must both be valid non-zero timestamps")
		}
		if !r.WindowEnd.After(r.WindowStart) {
			return fieldErr("window_end", "window_end must be after window_start")
		}
	}
	switch r.Unit {
	case UnitCost:
		if !currencyPattern.MatchString(r.Currency) {
			return fieldErr("currency", "a cost top-up requires a three-letter uppercase currency")
		}
	case UnitTokens, UnitRequests:
		if r.Currency != "" {
			return fieldErr("currency", "currency applies only to cost top-ups")
		}
	default:
		return fieldErr("unit", "unit must be cost, tokens or requests")
	}
	if !isValidPositiveBudgetAmount(r.RequestedAmount, r.Unit) {
		return fieldErr("requested_amount", "requested_amount must be a positive decimal amount")
	}
	if r.ApprovedAmount != "" && !isValidPositiveBudgetAmount(r.ApprovedAmount, r.Unit) {
		return fieldErr("approved_amount", "approved_amount must be a positive decimal amount")
	}
	if r.Status == TopUpStatusApproved && r.ApprovedAmount == "" {
		return fieldErr("approved_amount", "approved_amount is required when status is approved")
	}
	return nil
}

func validateTopUpTextAndSelectors(r TopUpRequest) error {
	trimmedJust := strings.TrimSpace(r.Justification)
	if trimmedJust == "" || !isPrintableBounded(trimmedJust, MaxTopUpJustificationBytes, true) {
		return fieldErr("justification", "justification must be non-empty printable text up to %d bytes", MaxTopUpJustificationBytes)
	}
	if err := validateSurveyResponseMap(r.SurveyResponses); err != nil {
		return err
	}
	if len(r.ApproverGroups) > MaxTopUpApproverGroups {
		return fieldErr("approver_groups", "approver_groups may contain at most %d entries", MaxTopUpApproverGroups)
	}
	for i, g := range r.ApproverGroups {
		if g == "" || !isPrintableBounded(g, 512, false) {
			return fieldErr(fmt.Sprintf("approver_groups/%d", i), "approver_groups entries must be bounded printable text")
		}
	}
	if len(r.ApproverRoles) > MaxTopUpApproverRoles {
		return fieldErr("approver_roles", "approver_roles may contain at most %d entries", MaxTopUpApproverRoles)
	}
	for i, role := range r.ApproverRoles {
		if role == "" || !isPrintableBounded(role, 64, false) {
			return fieldErr(fmt.Sprintf("approver_roles/%d", i), "approver_roles entries must be bounded printable text")
		}
	}
	return nil
}

func validateTopUpDecisionFields(r TopUpRequest) error {
	if !ValidTopUpStatus(r.Status) {
		return fieldErr("status", "invalid top-up request status %q", r.Status)
	}
	if r.PendingDecision != "" && r.PendingDecision != TopUpStatusApproved && r.PendingDecision != TopUpStatusRejected {
		return fieldErr("pending_decision", "invalid pending_decision %q", r.PendingDecision)
	}
	if !validAdjustmentTime(r.CreatedAt) || !validAdjustmentTime(r.UpdatedAt) || !validAdjustmentTime(r.ExpiresAt) {
		return fieldErr("expires_at", "created_at, updated_at, and expires_at must be valid timestamps")
	}
	if r.UpdatedAt.Before(r.CreatedAt) {
		return fieldErr("updated_at", "updated_at cannot precede created_at")
	}
	if r.DecidedBy != "" && !isPrintableBounded(r.DecidedBy, 512, false) {
		return fieldErr("decided_by", "decided_by must be bounded printable text")
	}
	if r.DecidedAt != nil && !validAdjustmentTime(*r.DecidedAt) {
		return fieldErr("decided_at", "decided_at must be a valid non-zero timestamp")
	}
	if r.ApproverNote != "" && !isPrintableBounded(r.ApproverNote, MaxTopUpApproverNoteBytes, true) {
		return fieldErr("approver_note", "approver_note must be bounded printable text up to %d bytes", MaxTopUpApproverNoteBytes)
	}
	if r.AdjustmentID != "" && !isPrintableBounded(r.AdjustmentID, 512, false) {
		return fieldErr("adjustment_id", "adjustment_id must be bounded printable text")
	}
	if r.AdjustmentEntryID != "" && !isPrintableBounded(r.AdjustmentEntryID, 128, false) {
		return fieldErr("adjustment_entry_id", "adjustment_entry_id must be bounded printable text")
	}
	return validateTopUpReceipt(r.Receipt)
}

func validateTopUpReceipt(rc *TopUpReceipt) error {
	if rc == nil {
		return nil
	}
	if rc.KeyID != "" && !isPrintableBounded(rc.KeyID, 256, false) {
		return fieldErr("receipt/key_id", "receipt key_id must be bounded printable text")
	}
	if rc.PayloadSHA256 != "" && !sha256HexPattern.MatchString(rc.PayloadSHA256) {
		return fieldErr("receipt/payload_sha256", "receipt payload_sha256 must be 64 lowercase hex digits")
	}
	if rc.Signature != "" && !isPrintableBounded(rc.Signature, 512, false) {
		return fieldErr("receipt/signature", "receipt signature must be bounded printable text")
	}
	if !rc.RecordedAt.IsZero() && !validAdjustmentTime(rc.RecordedAt) {
		return fieldErr("receipt/recorded_at", "receipt recorded_at must be a valid timestamp")
	}
	return nil
}

// ValidateSurveyQuestions checks survey question configuration bounds, key uniqueness, and allowed values.
func ValidateSurveyQuestions(questions []TopUpSurveyQuestion) error {
	if len(questions) > MaxTopUpSurveyEntries {
		return fieldErr("survey_questions", "at most %d survey questions allowed", MaxTopUpSurveyEntries)
	}
	seenKeys := make(map[string]bool, len(questions))
	for i, q := range questions {
		prefix := fmt.Sprintf("survey_questions/%d", i)
		if !isPrintableASCIIKey(q.Key, MaxTopUpSurveyKeyBytes) || seenKeys[q.Key] {
			return fieldErr(prefix+"/key", "survey question key must be unique printable ASCII up to %d bytes", MaxTopUpSurveyKeyBytes)
		}
		seenKeys[q.Key] = true
		if strings.TrimSpace(q.Prompt) == "" || !isPrintableBounded(q.Prompt, MaxTopUpSurveyValueBytes, true) {
			return fieldErr(prefix+"/prompt", "survey question prompt must be non-empty printable text up to %d bytes", MaxTopUpSurveyValueBytes)
		}
		if len(q.AllowedValues) > MaxTopUpSurveyAllowedValues {
			return fieldErr(prefix+"/allowed_values", "at most %d allowed values per question", MaxTopUpSurveyAllowedValues)
		}
		seenVals := make(map[string]bool, len(q.AllowedValues))
		for j, v := range q.AllowedValues {
			if strings.TrimSpace(v) == "" || !isPrintableBounded(v, MaxTopUpSurveyValueBytes, true) || seenVals[v] {
				return fieldErr(fmt.Sprintf("%s/allowed_values/%d", prefix, j), "allowed_values must be unique non-empty printable strings")
			}
			seenVals[v] = true
		}
	}
	return nil
}

// ValidateSurveyResponses validates responses against structural bounds and configured survey questions,
// failing closed on missing/blank required keys or values outside AllowedValues.
func ValidateSurveyResponses(questions []TopUpSurveyQuestion, responses map[string]string) error {
	if err := ValidateSurveyQuestions(questions); err != nil {
		return err
	}
	if err := validateSurveyResponseMap(responses); err != nil {
		return err
	}
	for _, q := range questions {
		val, present := responses[q.Key]
		trimmed := strings.TrimSpace(val)
		if q.Required && (!present || trimmed == "") {
			return fieldErr("survey_responses/"+q.Key, "required survey response %q is missing", q.Key)
		}
		if present && len(q.AllowedValues) > 0 && !slices.Contains(q.AllowedValues, val) {
			return fieldErr("survey_responses/"+q.Key, "survey response %q must be one of the allowed values", q.Key)
		}
	}
	return nil
}

func validateSurveyResponseMap(responses map[string]string) error {
	if len(responses) > MaxTopUpSurveyEntries {
		return fieldErr("survey_responses", "survey_responses may contain at most %d entries", MaxTopUpSurveyEntries)
	}
	for k, v := range responses {
		if !isPrintableASCIIKey(k, MaxTopUpSurveyKeyBytes) {
			return fieldErr("survey_responses", "survey response key %q must be printable ASCII up to %d bytes", k, MaxTopUpSurveyKeyBytes)
		}
		if !isPrintableBounded(v, MaxTopUpSurveyValueBytes, true) {
			return fieldErr("survey_responses/"+k, "survey response value must be printable text up to %d bytes", MaxTopUpSurveyValueBytes)
		}
	}
	return nil
}

// CanDecide reports whether actor is authorized to approve or reject req.
// It fails closed for empty/invalid principals, delegated/agent callers,
// self-approvals (unless AllowSelfApproval is set), and mismatched roles/groups.
func CanDecide(actor TopUpApprover, req TopUpRequest) bool {
	if strings.TrimSpace(actor.PrincipalID) == "" || !isPrintableBounded(actor.PrincipalID, 512, false) {
		return false
	}
	if actor.ActorID != "" || actor.Delegated || slices.Contains(actor.Roles, "agent") {
		return false
	}
	if actor.PrincipalID == req.PrincipalID && !actor.AllowSelfApproval {
		return false
	}
	if len(req.ApproverRoles) == 0 && len(req.ApproverGroups) == 0 {
		return slices.Contains(actor.Roles, "admin") || slices.Contains(actor.Roles, "deployer")
	}
	for _, wantRole := range req.ApproverRoles {
		if slices.Contains(actor.Roles, wantRole) {
			return true
		}
	}
	for _, wantGroup := range req.ApproverGroups {
		if topUpApproverMatchesGroup(actor.Groups, wantGroup) {
			return true
		}
	}
	return false
}

func topUpApproverMatchesGroup(actorGroups []string, want string) bool {
	if want == "" {
		return false
	}
	unqualifiedWant := !strings.Contains(want, ":")
	for _, have := range actorGroups {
		if have == "" {
			continue
		}
		if have == want {
			return true
		}
		if unqualifiedWant && strings.HasSuffix(have, ":"+want) && len(have) > len(want)+1 {
			return true
		}
	}
	return false
}

// BulkAdjustmentRunResourceID returns the deterministic bounded resource ID for
// a bulk adjustment run under KindBulkAdjustmentRun.
func BulkAdjustmentRunResourceID(budgetID, idempotencyKey string) string {
	sum := sha256.Sum256([]byte(budgetID + "\x00" + idempotencyKey))
	return fmt.Sprintf("bulk:%s/%s", budgetID, hex.EncodeToString(sum[:]))
}

// ComputeBulkAdjustmentRequestSHA256 returns the lowercase hex SHA-256 digest of raw.
func ComputeBulkAdjustmentRequestSHA256(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// DecodeBulkAdjustmentRun strictly parses a saved BulkAdjustmentRun and verifies
// its ID matches both the resource id and canonical BulkAdjustmentRunResourceID.
func DecodeBulkAdjustmentRun(id string, raw []byte) (BulkAdjustmentRun, error) {
	var run BulkAdjustmentRun
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&run); err != nil {
		return BulkAdjustmentRun{}, fmt.Errorf("%w: invalid bulk adjustment run: %v", ErrTopUpInvalid, err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return BulkAdjustmentRun{}, fmt.Errorf("%w: invalid bulk adjustment run: trailing data", ErrTopUpInvalid)
	}
	if run.ID != id {
		return BulkAdjustmentRun{}, fieldErr("id", "id %q must equal resource id %q", run.ID, id)
	}
	if run.BudgetID != "" && run.IdempotencyKey != "" {
		if want := BulkAdjustmentRunResourceID(run.BudgetID, run.IdempotencyKey); id != want {
			return BulkAdjustmentRun{}, fieldErr("id", "id %q must equal canonical resource id %q", id, want)
		}
	}
	return run, nil
}

// Validate checks all invariants of a BulkAdjustmentRun specification.
func (r BulkAdjustmentRun) Validate() error {
	if !idPattern.MatchString(r.BudgetID) {
		return fieldErr("budget_id", "budget_id must match [A-Za-z0-9][A-Za-z0-9._-]{0,63}")
	}
	if r.IdempotencyKey == "" || !isPrintableBounded(r.IdempotencyKey, 256, false) {
		return fieldErr("idempotency_key", "idempotency_key must be non-empty bounded printable text")
	}
	wantID := BulkAdjustmentRunResourceID(r.BudgetID, r.IdempotencyKey)
	if r.ID != wantID || len(r.ID) > 512 {
		return fieldErr("id", "id must equal canonical resource id %q", wantID)
	}
	if !sha256HexPattern.MatchString(r.RequestSHA256) {
		return fieldErr("request_sha256", "request_sha256 must be 64 lowercase hex digits")
	}
	if r.CreatedBy != "" && !isPrintableBounded(r.CreatedBy, 512, false) {
		return fieldErr("created_by", "created_by must be bounded printable text")
	}
	if !validAdjustmentTime(r.CreatedAt) {
		return fieldErr("created_at", "created_at must be a valid non-zero timestamp")
	}
	if r.Pending && (r.Total <= 0 || r.DryRun || r.Applied != 0 || r.Failed != 0 || len(r.Results) != 0) {
		return fieldErr("pending", "a pending run has inputs but no results")
	}
	if r.Total < 0 || r.Applied < 0 || r.Failed < 0 || r.Applied+r.Failed > r.Total {
		return fieldErr("total", "bulk adjustment counts are invalid")
	}
	if len(r.Results) > MaxBulkAdjustmentRows {
		return fieldErr("results", "at most %d bulk adjustment rows allowed", MaxBulkAdjustmentRows)
	}
	for i, row := range r.Results {
		if row.Row < 0 || !isPrintableBounded(row.Status, 32, false) || row.Status == "" {
			return fieldErr(fmt.Sprintf("results/%d/status", i), "row status must be bounded printable text")
		}
		if row.ScopeKey != "" && !isPrintableBounded(row.ScopeKey, 1024, false) {
			return fieldErr(fmt.Sprintf("results/%d/scope_key", i), "row scope_key must be bounded printable text")
		}
		if row.Error != "" && !isPrintableBounded(row.Error, 512, true) {
			return fieldErr(fmt.Sprintf("results/%d/error", i), "row error must be bounded printable text")
		}
	}
	return nil
}

func isPrintableBounded(s string, maxBytes int, allowSpace bool) bool {
	if len(s) > maxBytes || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r == unicode.ReplacementChar || unicode.IsControl(r) {
			return false
		}
		if !allowSpace && unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

func isPrintableASCIIKey(s string, maxBytes int) bool {
	if len(s) == 0 || len(s) > maxBytes {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

func isValidPositiveBudgetAmount(amount, unit string) bool {
	if !amountPattern.MatchString(amount) {
		return false
	}
	if unit != UnitCost {
		if strings.Contains(amount, ".") {
			return false
		}
		n, err := ParseAmount(amount, 0)
		return err == nil && n > 0
	}
	return strings.ContainsAny(amount, "123456789")
}
