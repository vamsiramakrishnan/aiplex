// Package elevation implements tenant-scoped, fail-closed step-up approval
// requests and time- and use-bounded elevation grants persisted via resources.Store.
package elevation

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

const (
	// Kind is the control-plane resource kind for elevation requests.
	Kind = "elevation-request"

	// Request and grant lifecycle states.
	StatusPending  = "pending"
	StatusApproved = "approved"
	StatusDenied   = "denied"
	StatusExpired  = "expired"
	StatusConsumed = "consumed"
	StatusRevoked  = "revoked"

	// Request and grant defaults and bounds.
	DefaultRequestTTL      = 15 * time.Minute
	MaxRequestTTL          = 24 * time.Hour
	DefaultGrantTTLSeconds = 300
	MinGrantTTLSeconds     = 30
	MaxGrantTTLSeconds     = 86400
	DefaultMaxUses         = 1
	MaxMaxUses             = 10

	maxShortFieldBytes = 512
	maxURIFieldBytes   = 1024
	maxReasonBytes     = 512
	maxSelectorItems   = 128
)

var (
	// ErrNotFound indicates the requested elevation request does not exist in the tenant.
	ErrNotFound = resources.ErrNotFound

	// ErrConflict indicates a CAS revision conflict or conflicting state transition.
	ErrConflict = resources.ErrConflict

	// ErrInvalid indicates a malformed elevation request, filter, or missing justification.
	ErrInvalid = errors.New("elevation: invalid request")

	// ErrForbidden indicates the actor is not authorized to decide or consume the elevation.
	ErrForbidden = errors.New("elevation: forbidden")

	// ErrSelfApproval indicates the requester attempted to approve their own request.
	ErrSelfApproval = errors.New("elevation: self-approval is not allowed")

	// ErrExpired indicates the elevation request or approved grant has expired.
	ErrExpired = errors.New("elevation: request or grant expired")

	// ErrInvalidTransition indicates the current state cannot transition as requested.
	ErrInvalidTransition = errors.New("elevation: invalid state transition")

	// ErrJustificationRequired indicates an approval lacked a required justification reason.
	ErrJustificationRequired = errors.New("elevation: justification is required")

	// ErrCallerMismatch indicates the caller or call digest does not match the grant binding.
	ErrCallerMismatch = errors.New("elevation: caller mismatch")

	requestIDPattern  = regexp.MustCompile(`^elev_[0-9a-f]{24}$`)
	argsDigestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// Request captures the full lifecycle state of one step-up elevation request and grant.
type Request struct {
	ID                   string                `json:"id"`
	TenantID             string                `json:"tenant_id"`
	CanonicalURI         string                `json:"canonical_uri"`
	Plane                string                `json:"plane"`
	ResourceID           string                `json:"resource_id,omitempty"`
	Action               string                `json:"action,omitempty"`
	ArgsDigest           string                `json:"args_digest,omitempty"`
	PrincipalID          string                `json:"principal_id"`
	ActorID              string                `json:"actor_id,omitempty"`
	AccessPointID        string                `json:"access_point_id,omitempty"`
	PolicyID             string                `json:"policy_id,omitempty"`
	RuleID               string                `json:"rule_id,omitempty"`
	PolicyContextHash    string                `json:"policy_context_hash,omitempty"`
	ApproverRoles        []string              `json:"approver_roles,omitempty"`
	ApproverGroups       []string              `json:"approver_groups,omitempty"`
	ApproverRequirements []ApproverRequirement `json:"approver_requirements,omitempty"`
	RequireJustification bool                  `json:"require_justification,omitempty"`
	Justification        string                `json:"justification,omitempty"`
	Status               string                `json:"status"`
	CreatedAt            time.Time             `json:"created_at"`
	ExpiresAt            time.Time             `json:"expires_at"`
	GrantTTLSeconds      int                   `json:"grant_ttl_seconds"`
	GrantExpiresAt       *time.Time            `json:"grant_expires_at,omitempty"`
	MaxUses              int                   `json:"max_uses"`
	UseCount             int                   `json:"use_count"`
	DecidedBy            string                `json:"decided_by,omitempty"`
	DecidedAt            *time.Time            `json:"decided_at,omitempty"`
	DecisionReason       string                `json:"decision_reason,omitempty"`
	RequestID            string                `json:"request_id,omitempty"`
	Revision             uint64                `json:"revision,omitempty"`
}

// ApproverRequirement preserves one policy or rule's step-up approver
// constraints when multiple require_approval rules stack.
type ApproverRequirement struct {
	PolicyID       string   `json:"policy_id,omitempty"`
	RuleID         string   `json:"rule_id,omitempty"`
	ApproverRoles  []string `json:"approver_roles,omitempty"`
	ApproverGroups []string `json:"approver_groups,omitempty"`
}

// Clone returns a deep copy of ApproverRequirement.
func (a ApproverRequirement) Clone() ApproverRequirement {
	a.ApproverRoles = slices.Clone(a.ApproverRoles)
	a.ApproverGroups = slices.Clone(a.ApproverGroups)
	return a
}

// Clone returns a deep copy of Request so slices and timestamps are isolated.
func (r Request) Clone() Request {
	r.ApproverRoles = slices.Clone(r.ApproverRoles)
	r.ApproverGroups = slices.Clone(r.ApproverGroups)
	if len(r.ApproverRequirements) > 0 {
		reqs := make([]ApproverRequirement, len(r.ApproverRequirements))
		for i, req := range r.ApproverRequirements {
			reqs[i] = req.Clone()
		}
		r.ApproverRequirements = reqs
	}
	if r.GrantExpiresAt != nil {
		t := r.GrantExpiresAt.UTC()
		r.GrantExpiresAt = &t
	}
	if r.DecidedAt != nil {
		t := r.DecidedAt.UTC()
		r.DecidedAt = &t
	}
	return r
}

// Approver identifies the verified principal deciding or revoking an elevation request.
type Approver struct {
	PrincipalID       string
	Roles             []string
	Groups            []string
	AllowSelfApproval bool
}

// CallerMatch binds grant lookup and consumption strictly to the verified caller,
// access point, policy context, and canonical digest.
type CallerMatch struct {
	PrincipalID       string `json:"principal_id"`
	ActorID           string `json:"actor_id,omitempty"`
	CanonicalURI      string `json:"canonical_uri"`
	ArgsDigest        string `json:"args_digest,omitempty"`
	AccessPointID     string `json:"access_point_id,omitempty"`
	PolicyID          string `json:"policy_id,omitempty"`
	RuleID            string `json:"rule_id,omitempty"`
	PolicyContextHash string `json:"policy_context_hash,omitempty"`
}

// ComputePolicyContextHash returns a canonical SHA-256 digest binding the step-up
// request or grant to its access point, matched policies/rules, and effective constraints.
func ComputePolicyContextHash(req Request) string {
	type canonReq struct {
		PolicyID       string   `json:"policy_id,omitempty"`
		RuleID         string   `json:"rule_id,omitempty"`
		ApproverRoles  []string `json:"approver_roles,omitempty"`
		ApproverGroups []string `json:"approver_groups,omitempty"`
	}
	roles := slices.Clone(req.ApproverRoles)
	slices.Sort(roles)
	groups := slices.Clone(req.ApproverGroups)
	slices.Sort(groups)
	reqs := make([]canonReq, 0, len(req.ApproverRequirements))
	for _, r := range req.ApproverRequirements {
		rr := slices.Clone(r.ApproverRoles)
		slices.Sort(rr)
		rg := slices.Clone(r.ApproverGroups)
		slices.Sort(rg)
		reqs = append(reqs, canonReq{
			PolicyID:       r.PolicyID,
			RuleID:         r.RuleID,
			ApproverRoles:  rr,
			ApproverGroups: rg,
		})
	}
	slices.SortFunc(reqs, func(a, b canonReq) int {
		if c := compareString(a.PolicyID, b.PolicyID); c != 0 {
			return c
		}
		if c := compareString(a.RuleID, b.RuleID); c != 0 {
			return c
		}
		if c := compareStringSlice(a.ApproverRoles, b.ApproverRoles); c != 0 {
			return c
		}
		return compareStringSlice(a.ApproverGroups, b.ApproverGroups)
	})
	payload := struct {
		AccessPointID        string     `json:"access_point_id,omitempty"`
		PolicyID             string     `json:"policy_id,omitempty"`
		RuleID               string     `json:"rule_id,omitempty"`
		GrantTTLSeconds      int        `json:"grant_ttl_seconds"`
		MaxUses              int        `json:"max_uses"`
		RequireJustification bool       `json:"require_justification,omitempty"`
		ApproverRoles        []string   `json:"approver_roles,omitempty"`
		ApproverGroups       []string   `json:"approver_groups,omitempty"`
		ApproverRequirements []canonReq `json:"approver_requirements,omitempty"`
	}{
		AccessPointID:        req.AccessPointID,
		PolicyID:             req.PolicyID,
		RuleID:               req.RuleID,
		GrantTTLSeconds:      req.GrantTTLSeconds,
		MaxUses:              req.MaxUses,
		RequireJustification: req.RequireJustification,
		ApproverRoles:        roles,
		ApproverGroups:       groups,
		ApproverRequirements: reqs,
	}
	raw, _ := json.Marshal(payload)
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func compareString(a, b string) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func compareStringSlice(a, b []string) int {
	n := min(len(a), len(b))
	for i := range n {
		if c := compareString(a[i], b[i]); c != 0 {
			return c
		}
	}
	if len(a) < len(b) {
		return -1
	}
	if len(a) > len(b) {
		return 1
	}
	return 0
}

// Filter narrows List results within a tenant.
type Filter struct {
	Status      string
	PrincipalID string
	Plane       string
	Limit       int
}

// ComputeArgsDigest returns the SHA-256 digest of canonicalBytes formatted as "sha256:<hex>"
// so raw arguments are never persisted inside elevation requests.
func ComputeArgsDigest(canonicalBytes []byte) string {
	sum := sha256.Sum256(canonicalBytes)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// NewRequestID generates a random elevation request ID formatted as "elev_<24-hex>".
func NewRequestID() (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate elevation request id: %w", err)
	}
	return "elev_" + hex.EncodeToString(b[:]), nil
}

// ValidRequestID reports whether id matches the canonical "elev_<24-hex>" identifier format.
func ValidRequestID(id string) bool {
	return requestIDPattern.MatchString(id)
}

// ValidArgsDigest reports whether digest matches "sha256:<64-hex>".
func ValidArgsDigest(digest string) bool {
	return argsDigestPattern.MatchString(digest)
}

// ValidStatus reports whether status is a recognized elevation request lifecycle state.
func ValidStatus(status string) bool {
	switch status {
	case StatusPending, StatusApproved, StatusDenied, StatusExpired, StatusConsumed, StatusRevoked:
		return true
	default:
		return false
	}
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

func validatePendingInput(req *Request, now time.Time, defaultTTL time.Duration) error {
	if req == nil {
		return fmt.Errorf("%w: request is required", ErrInvalid)
	}
	if err := validatePendingCoreFields(req); err != nil {
		return err
	}
	if err := validateApproverSelectors(req); err != nil {
		return err
	}
	if req.GrantTTLSeconds < 0 || (req.GrantTTLSeconds > 0 && (req.GrantTTLSeconds < MinGrantTTLSeconds || req.GrantTTLSeconds > MaxGrantTTLSeconds)) {
		return fmt.Errorf("%w: grant_ttl_seconds must be 0 or between %d and %d", ErrInvalid, MinGrantTTLSeconds, MaxGrantTTLSeconds)
	}
	if req.GrantTTLSeconds == 0 {
		req.GrantTTLSeconds = DefaultGrantTTLSeconds
	}
	if req.MaxUses < 0 || req.MaxUses > MaxMaxUses {
		return fmt.Errorf("%w: max_uses must be between 0 and %d", ErrInvalid, MaxMaxUses)
	}
	if req.MaxUses == 0 {
		req.MaxUses = DefaultMaxUses
	}
	return normalizePendingExpiry(req, now, defaultTTL)
}

func validatePendingCoreFields(req *Request) error {
	if req.ID != "" && !ValidRequestID(req.ID) {
		return fmt.Errorf("%w: invalid id %q", ErrInvalid, req.ID)
	}
	if req.TenantID == "" || !isPrintableBounded(req.TenantID, maxShortFieldBytes, false) {
		return fmt.Errorf("%w: invalid tenant_id", ErrInvalid)
	}
	if req.PrincipalID == "" || !isPrintableBounded(req.PrincipalID, maxShortFieldBytes, false) {
		return fmt.Errorf("%w: invalid principal_id", ErrInvalid)
	}
	if req.CanonicalURI == "" || !isPrintableBounded(req.CanonicalURI, maxURIFieldBytes, false) {
		return fmt.Errorf("%w: invalid canonical_uri", ErrInvalid)
	}
	if req.Plane == "" || !isPrintableBounded(req.Plane, 64, false) {
		return fmt.Errorf("%w: invalid plane", ErrInvalid)
	}
	if req.ArgsDigest != "" && !ValidArgsDigest(req.ArgsDigest) {
		return fmt.Errorf("%w: invalid args_digest", ErrInvalid)
	}
	for name, val := range map[string]string{
		"resource_id":         req.ResourceID,
		"action":              req.Action,
		"actor_id":            req.ActorID,
		"access_point_id":     req.AccessPointID,
		"policy_id":           req.PolicyID,
		"rule_id":             req.RuleID,
		"policy_context_hash": req.PolicyContextHash,
		"request_id":          req.RequestID,
	} {
		if val != "" && !isPrintableBounded(val, maxURIFieldBytes, false) {
			return fmt.Errorf("%w: invalid %s", ErrInvalid, name)
		}
	}
	if req.Justification != "" && !isPrintableBounded(req.Justification, maxURIFieldBytes, true) {
		return fmt.Errorf("%w: invalid justification", ErrInvalid)
	}
	return nil
}

func validateApproverSelectors(req *Request) error {
	if err := validateRoleGroupList("approver_roles", "approver_groups", req.ApproverRoles, req.ApproverGroups); err != nil {
		return err
	}
	if len(req.ApproverRequirements) > maxSelectorItems {
		return fmt.Errorf("%w: approver_requirements exceeds max %d", ErrInvalid, maxSelectorItems)
	}
	for i, r := range req.ApproverRequirements {
		if r.PolicyID != "" && !isPrintableBounded(r.PolicyID, maxURIFieldBytes, false) {
			return fmt.Errorf("%w: invalid approver_requirements[%d].policy_id", ErrInvalid, i)
		}
		if r.RuleID != "" && !isPrintableBounded(r.RuleID, maxURIFieldBytes, false) {
			return fmt.Errorf("%w: invalid approver_requirements[%d].rule_id", ErrInvalid, i)
		}
		if err := validateRoleGroupList("approver_requirements.approver_roles", "approver_requirements.approver_groups", r.ApproverRoles, r.ApproverGroups); err != nil {
			return err
		}
	}
	return nil
}

func validateRoleGroupList(roleField, groupField string, roles, groups []string) error {
	if len(roles) > maxSelectorItems {
		return fmt.Errorf("%w: %s exceeds max %d", ErrInvalid, roleField, maxSelectorItems)
	}
	for _, role := range roles {
		if role == "" || !isPrintableBounded(role, 64, false) {
			return fmt.Errorf("%w: invalid approver role %q", ErrInvalid, role)
		}
	}
	if len(groups) > maxSelectorItems {
		return fmt.Errorf("%w: %s exceeds max %d", ErrInvalid, groupField, maxSelectorItems)
	}
	for _, grp := range groups {
		if grp == "" || !isPrintableBounded(grp, maxShortFieldBytes, false) {
			return fmt.Errorf("%w: invalid approver group %q", ErrInvalid, grp)
		}
	}
	return nil
}

func normalizePendingExpiry(req *Request, now time.Time, defaultTTL time.Duration) error {
	if req.ExpiresAt.IsZero() {
		req.ExpiresAt = now.Add(defaultTTL)
		return nil
	}
	req.ExpiresAt = req.ExpiresAt.UTC()
	if !req.ExpiresAt.After(now) {
		return fmt.Errorf("%w: expires_at must be in the future", ErrInvalid)
	}
	if req.ExpiresAt.Sub(now) > MaxRequestTTL {
		return fmt.Errorf("%w: expires_at exceeds maximum request TTL", ErrInvalid)
	}
	return nil
}
