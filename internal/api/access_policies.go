package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/capability"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/memplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/trust"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
	"go.opentelemetry.io/otel/attribute"
)

// AccessPolicyKind is the control-plane resource kind for access policies.
const AccessPolicyKind = accesspolicy.Kind

const maxAccessPolicyAuditEntries = 16

func marshalModelApprovalArgs(surfaceID, modelID, opID, alias string, reqBody []byte) []byte {
	payload := map[string]any{
		"surface_id": surfaceID,
		"model":      modelID,
		"operation":  opID,
		"alias":      alias,
	}
	trimmed := bytes.TrimSpace(reqBody)
	if len(trimmed) > 0 {
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.UseNumber()
		var parsed any
		if err := dec.Decode(&parsed); err == nil {
			var trailing any
			if tErr := dec.Decode(&trailing); tErr == io.EOF {
				payload["payload"] = parsed
			} else {
				sum := sha256.Sum256(trimmed)
				payload["payload_sha256"] = hex.EncodeToString(sum[:])
			}
		} else {
			sum := sha256.Sum256(trimmed)
			payload["payload_sha256"] = hex.EncodeToString(sum[:])
		}
	}
	raw, _ := json.Marshal(payload)
	return raw
}

func (h *ConnectedHandler) validateAccessPolicy(id string, raw []byte) error {
	policy, err := accesspolicy.DecodePolicy(raw)
	if err != nil {
		return err
	}
	if policy.ID != "" && id != "" && policy.ID != id {
		return fmt.Errorf("policy id %q does not match resource id %q", policy.ID, id)
	}
	return nil
}

type compiledPolicySnapshot struct {
	useVersion  bool
	version     uint64
	fingerprint string
	compiled    []*accesspolicy.CompiledPolicy
}

func (h *ConnectedHandler) invalidateAccessPolicyCache(tenant string) {
	if h == nil || tenant == "" {
		return
	}
	h.policyCacheMu.Lock()
	delete(h.policyCache, tenant)
	h.policyCacheMu.Unlock()
}

func policyRecordsFingerprint(records []resources.Record) string {
	if len(records) == 0 {
		return ""
	}
	ordered := make([]resources.Record, len(records))
	copy(ordered, records)
	slices.SortFunc(ordered, func(a, b resources.Record) int {
		return strings.Compare(a.ID, b.ID)
	})
	var b strings.Builder
	for _, rec := range ordered {
		fmt.Fprintf(&b, "%s@%d#%d;", rec.ID, rec.Revision, len(rec.Spec))
	}
	return b.String()
}

func buildCompiledPolicySnapshot(records []resources.Record, useVersion bool, ver uint64, fp string) (compiledPolicySnapshot, error) {
	if len(records) == 0 {
		return compiledPolicySnapshot{useVersion: useVersion, version: ver, fingerprint: fp}, nil
	}
	compiled := make([]*accesspolicy.CompiledPolicy, 0, len(records))
	for _, rec := range records {
		policy, cp, err := accesspolicy.CompileRawPolicy(rec.Spec)
		if err != nil {
			return compiledPolicySnapshot{}, fmt.Errorf("stored access policy %q is invalid: %w", rec.ID, err)
		}
		if policy.ID == "" {
			cp.Policy.ID = rec.ID
		}
		compiled = append(compiled, cp)
	}
	return compiledPolicySnapshot{
		useVersion:  useVersion,
		version:     ver,
		fingerprint: fp,
		compiled:    compiled,
	}, nil
}

func (h *ConnectedHandler) accessPolicySnapshot(ctx context.Context, tenant string) (compiledPolicySnapshot, error) {
	if h == nil || h.Store == nil || tenant == "" {
		return compiledPolicySnapshot{}, nil
	}
	if vs, ok := h.Store.(resources.VersionedStore); ok {
		ver := vs.KindVersion(tenant, AccessPolicyKind)
		h.policyCacheMu.RLock()
		entry, cached := h.policyCache[tenant]
		h.policyCacheMu.RUnlock()
		if cached && entry.useVersion && entry.version == ver {
			return entry, nil
		}
		records, err := h.Store.List(ctx, tenant, AccessPolicyKind)
		if err != nil {
			h.invalidateAccessPolicyCache(tenant)
			return compiledPolicySnapshot{}, err
		}
		snap, err := buildCompiledPolicySnapshot(records, true, ver, "")
		if err != nil {
			h.invalidateAccessPolicyCache(tenant)
			return compiledPolicySnapshot{}, err
		}
		if vs.KindVersion(tenant, AccessPolicyKind) == ver {
			h.policyCacheMu.Lock()
			if h.policyCache == nil {
				h.policyCache = make(map[string]compiledPolicySnapshot)
			}
			if vs.KindVersion(tenant, AccessPolicyKind) == ver {
				h.policyCache[tenant] = snap
			}
			h.policyCacheMu.Unlock()
		}
		return snap, nil
	}

	records, err := h.Store.List(ctx, tenant, AccessPolicyKind)
	if err != nil {
		h.invalidateAccessPolicyCache(tenant)
		return compiledPolicySnapshot{}, err
	}
	fp := policyRecordsFingerprint(records)
	h.policyCacheMu.RLock()
	entry, cached := h.policyCache[tenant]
	h.policyCacheMu.RUnlock()
	if cached && !entry.useVersion && entry.fingerprint == fp {
		return entry, nil
	}
	snap, err := buildCompiledPolicySnapshot(records, false, 0, fp)
	if err != nil {
		h.invalidateAccessPolicyCache(tenant)
		return compiledPolicySnapshot{}, err
	}
	h.policyCacheMu.Lock()
	if h.policyCache == nil {
		h.policyCache = make(map[string]compiledPolicySnapshot)
	}
	h.policyCache[tenant] = snap
	h.policyCacheMu.Unlock()
	return snap, nil
}

func (h *ConnectedHandler) compiledAccessPolicies(ctx context.Context, tenant string) ([]*accesspolicy.CompiledPolicy, error) {
	snap, err := h.accessPolicySnapshot(ctx, tenant)
	if err != nil {
		return nil, err
	}
	return snap.compiled, nil
}

func (h *ConnectedHandler) accessPolicyCaller(r *http.Request) accesspolicy.Caller {
	var caller accesspolicy.Caller
	if r == nil {
		return caller
	}
	identity := GetWIFIdentity(r.Context())
	access := GetWIFAccess(r.Context())
	call := accessPointCallFrom(r.Context())

	if identity != nil {
		caller.Principal = identity.PrincipalID
		caller.Subject = identity.Subject
		if caller.Subject == "" {
			caller.Subject = identity.PrincipalID
		}
		if identity.Provider != "" {
			caller.AuthMethod = "wif"
		}
		if identity.ActorID != "" {
			caller.Workload = identity.ActorID
		} else if !identity.IsWorkforce {
			caller.Workload = identity.PrincipalID
		}
		if call != nil && call.CallerKind != "" {
			caller.Kind = call.CallerKind
		} else {
			caller.Kind = string(CallerKindOf(identity, ""))
		}
		if view, known := auth.VerifiedIdentityGroups(identity, time.Now()); known {
			caller.GroupsKnown = true
			if len(view.IDs) > 0 {
				caller.Groups = append([]string(nil), view.IDs...)
				refs := make([]accesspolicy.GroupRef, 0, len(view.IDs))
				for _, gid := range view.IDs {
					refs = append(refs, accesspolicy.GroupRef{Source: view.Source, ID: gid})
				}
				caller.GroupRefs = refs
			}
		}
	} else if call != nil && call.CallerKind != "" {
		caller.Kind = call.CallerKind
	}

	if access != nil {
		if len(access.Roles) > 0 && (identity == nil || identity.ActorID == "") && access.Identity.ActorID == "" {
			roles := make([]string, 0, len(access.Roles))
			for _, role := range access.Roles {
				roles = append(roles, string(role))
			}
			caller.Roles = roles
		}
		scopes, scopeErr := h.effectiveScopes(r.Context(), identity, access.Scopes)
		if scopeErr != nil {
			caller.Scopes = auth.IntersectScopePatterns(access.Scopes, nil)
		} else {
			caller.Scopes = scopes
		}
	}
	return caller
}

func (h *ConnectedHandler) evaluateModelAccessPolicy(
	r *http.Request,
	tenant, surfaceID string,
	s modelapi.Surface,
	op modelapi.Operation,
	m modelapi.Metadata,
	usage *usageCapture,
) error {
	if h == nil || h.Store == nil || r == nil {
		return nil
	}
	compiled, err := h.compiledAccessPolicies(r.Context(), tenant)
	if err != nil {
		telemetry.Metrics().RecordAccessPolicy(r.Context(), accesspolicy.PlaneModel, accesspolicy.ModeEnforce, "error")
		usage.accessPolicyDecision("", "", "access_policy_unavailable")
		return &execution.StatusError{
			Status:  http.StatusServiceUnavailable,
			Code:    "ACCESS_POLICY_UNAVAILABLE",
			Message: "access policy evaluation unavailable",
		}
	}
	if len(compiled) == 0 {
		return nil
	}

	modelID := m.Model
	if modelID != "" {
		if norm, normErr := s.ModelID(m.Model); normErr == nil && norm != "" {
			modelID = norm
		}
	}

	var apFacts accesspolicy.AccessPoint
	call := accessPointCallFrom(r.Context())
	if call != nil {
		apFacts.ID = call.ID
		apFacts.Labels = call.labels
	}
	alias := accessPointModelAliasFrom(r.Context())

	in := accesspolicy.EvalInput{
		Plane:       accesspolicy.PlaneModel,
		Now:         time.Now().UTC(),
		Caller:      h.accessPolicyCaller(r),
		AccessPoint: apFacts,
		Request: accesspolicy.RequestFacts{
			TenantID:  tenant,
			Method:    r.Method,
			Path:      r.URL.Path,
			Protocol:  s.Protocol,
			Operation: op.ID,
			Alias:     alias,
			TraceID:   GetRequestID(r.Context()),
		},
		Model: accesspolicy.ModelFacts{
			ID:          modelID,
			Alias:       alias,
			NativeModel: m.Model,
			Provider:    s.EffectiveProvider(),
			Protocol:    s.Protocol,
			Operation:   op.ID,
			SurfaceID:   surfaceID,
			Labels:      s.LabelsForModel(m.Model),
		},
		Surface: accesspolicy.SurfaceFacts{
			ID:        surfaceID,
			Provider:  s.EffectiveProvider(),
			Protocol:  s.Protocol,
			Origin:    s.Origin,
			Location:  s.Location,
			Publisher: s.Publisher,
		},
	}

	dec := accesspolicy.EvaluateCompiledStack(r.Context(), compiled, in)
	if len(dec.AuditHits) > 0 {
		usage.accessPolicyAudit(dec.AuditHits)
		for _, hit := range dec.AuditHits {
			outcome := "deny"
			if hit.Class == accesspolicy.ClassEvalError {
				outcome = "error"
			}
			telemetry.Metrics().RecordAccessPolicy(r.Context(), accesspolicy.PlaneModel, accesspolicy.ModeAudit, outcome)
		}
	}

	enforceEvaluated := dec.Evaluated - len(auditMatchedCount(dec.Matched))
	if !dec.Allowed {
		if dec.Decision == accesspolicy.DecisionRequireApproval {
			telemetry.Metrics().RecordAccessPolicy(r.Context(), accesspolicy.PlaneModel, accesspolicy.ModeEnforce, "require_approval")
			canonURI := modelCapabilityURI(tenant, surfaceID, modelID)
			argsBytes := marshalModelApprovalArgs(surfaceID, modelID, op.ID, alias, m.RequestBody)
			_, _, stepErr := h.resolveStepUpApproval(r.Context(), r, tenant, accesspolicy.PlaneModel, surfaceID, op.ID, canonURI, argsBytes, dec, usage)
			if stepErr == nil {
				telemetry.Metrics().RecordAccessPolicy(r.Context(), accesspolicy.PlaneModel, accesspolicy.ModeEnforce, "allow")
				return nil
			}
			return stepErr
		}
		outcome := "deny"
		if dec.Class == accesspolicy.ClassEvalError {
			outcome = "error"
		}
		telemetry.Metrics().RecordAccessPolicy(r.Context(), accesspolicy.PlaneModel, accesspolicy.ModeEnforce, outcome)
		if dec.Class == accesspolicy.ClassEvalError {
			usage.accessPolicyDecision(dec.PolicyID, dec.RuleID, "access_policy_unavailable")
			msg := "access policy evaluation unavailable"
			if dec.Reason == accesspolicy.ReasonGroupsUnknown {
				msg = "verified group membership is required to evaluate access policy"
			}
			return &execution.StatusError{
				Status:  http.StatusServiceUnavailable,
				Code:    "ACCESS_POLICY_UNAVAILABLE",
				Message: msg,
			}
		}
		usage.accessPolicyDecision(dec.PolicyID, dec.RuleID, "access_policy_denied")
		resID := modelID
		if resID == "" {
			resID = surfaceID
		}
		reason := "access_policy_denied"
		if dec.RuleID != "" {
			reason = "rule:" + dec.RuleID
		}
		emitPolicyDenialAlert(h.alertSink(), tenant, accesspolicy.PlaneModel, resID, reason)
		msg := dec.Message
		if msg == "" {
			msg = "model access denied by access policy"
		}
		return &execution.StatusError{
			Status:  http.StatusForbidden,
			Code:    "ACCESS_POLICY_DENIED",
			Message: msg,
		}
	}
	if enforceEvaluated > 0 {
		telemetry.Metrics().RecordAccessPolicy(r.Context(), accesspolicy.PlaneModel, accesspolicy.ModeEnforce, "allow")
	}
	return nil
}

func auditMatchedCount(decisions []accesspolicy.Decision) []accesspolicy.Decision {
	var out []accesspolicy.Decision
	for _, d := range decisions {
		if d.Mode == accesspolicy.ModeAudit {
			out = append(out, d)
		}
	}
	return out
}

func (c *usageCapture) accessPolicyDecision(policyID, ruleID, class string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if class != "" && c.errorCode == "" {
		c.errorCode = class
	}
	if class != "" && c.record.ProviderStatus == 0 && len(c.record.Attempts) == 0 {
		c.notSent = true
	}
	if policyID != "" && len(policyID) <= 128 {
		c.record.PolicyID = policyID
	}
	if ruleID != "" && len(ruleID) <= 128 {
		c.record.PolicyRule = ruleID
	}
	c.mu.Unlock()
}

func (c *usageCapture) accessPolicyAudit(hits []accesspolicy.Decision) {
	if c == nil || len(hits) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, hit := range hits {
		if len(c.record.AuditPolicyRules) >= maxAccessPolicyAuditEntries {
			return
		}
		entry := hit.PolicyID
		if hit.RuleID != "" {
			if entry != "" {
				entry += "/" + hit.RuleID
			} else {
				entry = hit.RuleID
			}
		}
		if entry == "" || len(entry) > 256 || slices.Contains(c.record.AuditPolicyRules, entry) {
			continue
		}
		c.record.AuditPolicyRules = append(c.record.AuditPolicyRules, entry)
	}
}

func accessPolicySpanAttributes(record usageledger.Record) []attribute.KeyValue {
	var attrs []attribute.KeyValue
	if record.PolicyID != "" {
		attrs = append(attrs, attribute.String(telemetry.AttrAccessPolicyID, record.PolicyID))
	}
	if record.PolicyRule != "" {
		attrs = append(attrs, attribute.String(telemetry.AttrAccessPolicyRule, record.PolicyRule))
	}
	switch record.ErrorClass {
	case "access_policy_denied":
		attrs = append(attrs, attribute.String(telemetry.AttrAccessPolicyDecision, "deny"))
	case "access_policy_unavailable":
		attrs = append(attrs, attribute.String(telemetry.AttrAccessPolicyDecision, "error"))
	}
	return attrs
}

// AccessPolicyExplainRequest requests a dry-run stack evaluation against tenant policies
// and an optional unsaved candidate policy without writing ledger records.
type AccessPolicyExplainRequest struct {
	Input     accesspolicy.EvalInput `json:"input"`
	Candidate *accesspolicy.Policy   `json:"candidate,omitempty"`
}

// AccessPolicyProjectRequest requests effective model visibility and enforcement
// for a single caller group on a configured access point.
type AccessPolicyProjectRequest struct {
	AccessPointID string                `json:"access_point_id"`
	Group         accesspolicy.GroupRef `json:"group"`
	Now           *time.Time            `json:"now,omitempty"`
}

// AccessPolicyTestRequest dry-runs a single saved or inline policy against sample facts.
type AccessPolicyTestRequest struct {
	Policy *accesspolicy.Policy   `json:"policy,omitempty"`
	Input  accesspolicy.EvalInput `json:"input"`
}

// ExplainAccessPolicy handles POST /api/v1/policies/explain without modifying store or ledger state.
func (h *ConnectedHandler) ExplainAccessPolicy(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	var req AccessPolicyExplainRequest
	if err := h.decodeStrictRequestJSON(r, &req); err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	if !accesspolicy.ValidPlane(req.Input.Plane) {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", "input.plane must be model, tool, skill, agent, or memory")
		return
	}
	var candCompiled *accesspolicy.CompiledPolicy
	if req.Candidate != nil {
		var cErr error
		candCompiled, cErr = accesspolicy.CompilePolicy(*req.Candidate)
		if cErr != nil {
			Error(w, r, http.StatusBadRequest, "INVALID_POLICY", cErr.Error())
			return
		}
	}
	compiled, err := h.compiledAccessPolicies(r.Context(), tenant)
	if err != nil {
		writeAccessPolicyLoadError(w, r, err)
		return
	}
	if candCompiled != nil {
		filtered := make([]*accesspolicy.CompiledPolicy, 0, len(compiled)+1)
		for _, cp := range compiled {
			if req.Candidate.ID != "" && cp.Policy.ID == req.Candidate.ID {
				continue
			}
			filtered = append(filtered, cp)
		}
		filtered = append(filtered, candCompiled)
		compiled = filtered
	}
	dec := accesspolicy.EvaluateCompiledStack(r.Context(), compiled, req.Input)
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusOK, dec)
}

func writeAccessPolicyLoadError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, accesspolicy.ErrInvalidPolicy) || errors.Is(err, accesspolicy.ErrInvalidExpression) {
		Error(w, r, http.StatusConflict, "INVALID_STORED_POLICY", "stored access policy no longer validates; save it again")
		return
	}
	Error(w, r, http.StatusServiceUnavailable, "POLICY_STORE_UNAVAILABLE", "access policy store unavailable")
}

// ProjectAccessPolicy handles POST /api/v1/policies/project to simulate effective group models.
func (h *ConnectedHandler) ProjectAccessPolicy(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	var req AccessPolicyProjectRequest
	if err := h.decodeStrictRequestJSON(r, &req); err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	if strings.TrimSpace(req.AccessPointID) == "" || strings.TrimSpace(req.Group.ID) == "" {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", "access_point_id and group.id are required")
		return
	}
	now := time.Now().UTC()
	if req.Now != nil && !req.Now.IsZero() {
		now = req.Now.UTC()
	}
	out, status, code, msg := h.projectAccessPointForGroupHTTP(r.Context(), tenant, req.AccessPointID, req.Group, now)
	if status != 0 {
		Error(w, r, status, code, msg)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusOK, out)
}

// ProjectAccessPointForGroup evaluates effective allowed vs denied models on an
// access point for one group without mutating store or ledger state.
func (h *ConnectedHandler) ProjectAccessPointForGroup(ctx context.Context, tenant, apID string, group accesspolicy.GroupRef, now time.Time) (accesspolicy.GroupProjection, error) {
	out, status, code, msg := h.projectAccessPointForGroupHTTP(ctx, tenant, apID, group, now)
	if status != 0 {
		return accesspolicy.GroupProjection{}, &execution.StatusError{Status: status, Code: code, Message: msg}
	}
	return out, nil
}

func (h *ConnectedHandler) projectAccessPointForGroupHTTP(ctx context.Context, tenant, apID string, group accesspolicy.GroupRef, now time.Time) (accesspolicy.GroupProjection, int, string, string) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	apRec, err := h.Store.Get(ctx, tenant, AccessPointKind, apID)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return accesspolicy.GroupProjection{}, http.StatusNotFound, "NOT_FOUND", "resource not found"
		}
		return accesspolicy.GroupProjection{}, http.StatusServiceUnavailable, "RESOURCE_STORE_UNAVAILABLE", "resource store unavailable"
	}
	var ap AccessPoint
	if err := json.Unmarshal(apRec.Spec, &ap); err != nil {
		return accesspolicy.GroupProjection{}, http.StatusConflict, "INVALID_ACCESS_POINT", "stored access point specification is invalid"
	}
	if ap.ID == "" {
		ap.ID = apRec.ID
	}
	compiled, err := h.compiledAccessPolicies(ctx, tenant)
	if err != nil {
		if errors.Is(err, accesspolicy.ErrInvalidPolicy) || errors.Is(err, accesspolicy.ErrInvalidExpression) {
			return accesspolicy.GroupProjection{}, http.StatusConflict, "INVALID_STORED_POLICY", "stored access policy no longer validates; save it again"
		}
		return accesspolicy.GroupProjection{}, http.StatusServiceUnavailable, "POLICY_STORE_UNAVAILABLE", "access policy store unavailable"
	}
	apFacts := accesspolicy.AccessPoint{
		ID:     ap.ID,
		Labels: ap.Labels,
	}
	out := accesspolicy.GroupProjection{
		Group: group,
	}
	for _, entry := range ap.Models {
		var candidates []accesspolicy.ModelFacts
		for _, backend := range entry.allBackends() {
			conn, cErr := h.accessPointSurface(ctx, tenant, backend.SurfaceRef)
			if cErr != nil {
				continue
			}
			modelID, mErr := conn.Surface.ModelID(backend.NativeModel)
			if mErr != nil {
				continue
			}
			candidates = append(candidates, accesspolicy.ModelFacts{
				ID:          modelID,
				Alias:       entry.Name,
				NativeModel: backend.NativeModel,
				Provider:    conn.Surface.EffectiveProvider(),
				Protocol:    conn.Surface.Protocol,
				SurfaceID:   backend.SurfaceRef,
				Labels:      conn.Surface.LabelsForModel(backend.NativeModel),
			})
		}
		if len(candidates) == 0 {
			continue
		}
		proj, pErr := accesspolicy.ProjectCompiledForGroup(ctx, compiled, apFacts, group, candidates, now)
		if pErr != nil {
			return accesspolicy.GroupProjection{}, http.StatusBadRequest, "INVALID_REQUEST", pErr.Error()
		}
		anyConditional := false
		for _, m := range proj.Allowed {
			if m.Conditional {
				anyConditional = true
			}
		}
		for _, m := range proj.Denied {
			if m.Conditional {
				anyConditional = true
			}
		}
		if len(proj.Allowed) > 0 {
			chosen := proj.Allowed[0]
			chosen.Conditional = anyConditional
			out.Allowed = append(out.Allowed, chosen)
		} else if len(proj.Denied) > 0 {
			chosen := proj.Denied[0]
			chosen.Conditional = anyConditional
			out.Denied = append(out.Denied, chosen)
		}
	}
	return out, 0, "", ""
}

// TestAccessPolicy handles POST /api/v1/policies/{id}/test to dry-run a single policy.
func (h *ConnectedHandler) TestAccessPolicy(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	id := idParam(r)
	var req AccessPolicyTestRequest
	if err := h.decodeStrictRequestJSON(r, &req); err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	if !accesspolicy.ValidPlane(req.Input.Plane) {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", "input.plane must be model, tool, skill, agent, or memory")
		return
	}

	var policy accesspolicy.Policy
	if req.Policy != nil {
		policy = *req.Policy
		if policy.ID == "" {
			policy.ID = id
		}
	} else {
		record, err := h.Store.Get(r.Context(), tenant, AccessPolicyKind, id)
		if err != nil {
			resourceError(w, r, err)
			return
		}
		decoded, err := accesspolicy.DecodePolicy(record.Spec)
		if err != nil {
			Error(w, r, http.StatusConflict, "INVALID_STORED_POLICY", "the stored access policy no longer validates; save it again")
			return
		}
		policy = decoded
		if policy.ID == "" {
			policy.ID = record.ID
		}
	}

	compiled, err := accesspolicy.CompilePolicy(policy)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_POLICY", err.Error())
		return
	}
	dec := compiled.Evaluate(r.Context(), req.Input)
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusOK, dec)
}

func (h *ConnectedHandler) decodeStrictRequestJSON(r *http.Request, dst any) error {
	maxBytes := h.maxControlBodyBytes()
	if maxBytes <= 0 {
		maxBytes = 4 << 20
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	if err != nil {
		return fmt.Errorf("unreadable request body")
	}
	if int64(len(data)) > maxBytes {
		return fmt.Errorf("request body exceeds maximum size")
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid JSON payload: %v", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return fmt.Errorf("unexpected trailing JSON token")
	}
	return nil
}

func policyCode(code string) bool {
	upper := strings.ToUpper(code)
	return strings.HasPrefix(upper, "ACCESS_POLICY_") || strings.HasPrefix(upper, "APPROVAL_")
}

func isServerStatusError(err error) bool {
	var status *execution.StatusError
	return errors.As(err, &status) && status != nil && status.Status >= http.StatusInternalServerError
}

func accessPolicyTrustFacts(sum trust.Summary) *accesspolicy.TrustFacts {
	tf := &accesspolicy.TrustFacts{
		Available:                  sum.Tier != "" || sum.TotalManagedUses > 0 || sum.Attested || sum.Quarantined,
		Verified:                   sum.Tier == trust.TierVerified,
		Tier:                       sum.Tier,
		Digest:                     sum.Digest,
		Attested:                   sum.Attested,
		Quarantined:                sum.Quarantined,
		HasMetrics:                 sum.DeduplicatedUses > 0 || sum.TrustScore != nil || sum.SuccessRate != nil || sum.WilsonLowerBound != nil,
		DeduplicatedUses:           sum.DeduplicatedUses,
		DistinctPrincipals:         sum.DistinctPrincipals,
		DistinctNonOwnerPrincipals: sum.DistinctNonOwnerPrincipals,
	}
	if sum.TrustScore != nil {
		v := *sum.TrustScore
		tf.TrustScore = &v
		vScore := *sum.TrustScore
		tf.Score = &vScore
	}
	if sum.SuccessRate != nil {
		v := *sum.SuccessRate
		tf.SuccessRate = &v
	}
	if sum.WilsonLowerBound != nil {
		v := *sum.WilsonLowerBound
		tf.WilsonLowerBound = &v
	}
	if sum.DistinctGroups != nil {
		v := *sum.DistinctGroups
		tf.DistinctGroups = &v
	}
	return tf
}

func accessPolicyMapTags(tags map[string]string) []string {
	if len(tags) == 0 {
		return nil
	}
	keys := make([]string, 0, len(tags))
	for k := range tags {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+tags[k])
	}
	return out
}

func cloneBoolPtr(v *bool) *bool {
	if v == nil {
		return nil
	}
	cp := *v
	return &cp
}

func accessPolicyToolAnnotations(a toolpolicy.Annotations) accesspolicy.Annotations {
	return accesspolicy.Annotations{
		ReadOnlyHint:    cloneBoolPtr(a.ReadOnly),
		DestructiveHint: cloneBoolPtr(a.Destructive),
		IdempotentHint:  cloneBoolPtr(a.Idempotent),
		OpenWorldHint:   cloneBoolPtr(a.OpenWorld),
	}
}

func trustOrAccessPolicyHTTPError(errClass string) (int, string) {
	switch errClass {
	case "access_policy_denied":
		return http.StatusForbidden, "ACCESS_POLICY_DENIED"
	case "approval_required":
		return http.StatusForbidden, "APPROVAL_REQUIRED"
	case "access_policy_unavailable":
		return http.StatusServiceUnavailable, "ACCESS_POLICY_UNAVAILABLE"
	default:
		return http.StatusForbidden, "TRUST_POLICY_DENIED"
	}
}

func skillEvalInput(tenant string, caller sharing.Caller, skill accesspolicy.SkillFacts, rawArgs []byte, ap *AccessPoint, now time.Time) accesspolicy.EvalInput {
	var apFacts accesspolicy.AccessPoint
	if ap != nil {
		apFacts = accesspolicy.AccessPoint{ID: ap.ID, Labels: ap.Labels}
	}
	return accesspolicy.EvalInput{
		Plane:       accesspolicy.PlaneSkill,
		Now:         now,
		Caller:      accessPolicyCallerFromSharing(caller),
		AccessPoint: apFacts,
		Request:     accesspolicy.RequestFacts{TenantID: tenant},
		Skill:       skill,
		Args:        rawArgs,
		Trust:       &skill.Trust,
	}
}

func agentEvalInput(tenant string, caller sharing.Caller, agent accesspolicy.AgentFacts, rawArgs []byte, ap *AccessPoint, now time.Time) accesspolicy.EvalInput {
	var apFacts accesspolicy.AccessPoint
	if ap != nil {
		apFacts = accesspolicy.AccessPoint{ID: ap.ID, Labels: ap.Labels}
	}
	return accesspolicy.EvalInput{
		Plane:       accesspolicy.PlaneAgent,
		Now:         now,
		Caller:      accessPolicyCallerFromSharing(caller),
		AccessPoint: apFacts,
		Request:     accesspolicy.RequestFacts{TenantID: tenant},
		Agent:       agent,
		Args:        rawArgs,
		Trust:       &agent.Trust,
	}
}

func recordPlanePolicyOutcome(ctx context.Context, plane string, dec accesspolicy.StackDecision, defaultDenyMsg string) (allowed bool, ruleID, errClass, message string) {
	for _, hit := range dec.AuditHits {
		outcome := "deny"
		if hit.Class == accesspolicy.ClassEvalError {
			outcome = "error"
		}
		telemetry.Metrics().RecordAccessPolicy(ctx, plane, accesspolicy.ModeAudit, outcome)
	}
	enforceEvaluated := dec.Evaluated - len(auditMatchedCount(dec.Matched))
	if !dec.Allowed {
		outcome := "deny"
		class := "access_policy_denied"
		if dec.Class == accesspolicy.ClassEvalError {
			outcome = "error"
			class = "access_policy_unavailable"
		} else if dec.Decision == accesspolicy.DecisionRequireApproval {
			outcome = "require_approval"
			class = "approval_required"
		}
		telemetry.Metrics().RecordAccessPolicy(ctx, plane, accesspolicy.ModeEnforce, outcome)
		msg := dec.Message
		if dec.Class == accesspolicy.ClassEvalError {
			if dec.Reason == accesspolicy.ReasonGroupsUnknown {
				msg = "verified group membership is required to evaluate access policy"
			} else {
				msg = "access policy could not be evaluated; the request was refused"
			}
		} else if msg == "" {
			msg = defaultDenyMsg
		}
		return false, dec.RuleID, class, msg
	}
	if enforceEvaluated > 0 {
		telemetry.Metrics().RecordAccessPolicy(ctx, plane, accesspolicy.ModeEnforce, "allow")
	}
	return true, "", "", ""
}

func (h *ConnectedHandler) evaluateSkillAccessPolicy(
	ctx context.Context,
	tenant string,
	caller sharing.Caller,
	skill accesspolicy.SkillFacts,
	version, digest string,
	ap *AccessPoint,
) (allowed bool, ruleID, errClass, message string) {
	if h == nil || h.Store == nil {
		return true, "", "", ""
	}
	if tenant == "" {
		tenant = caller.TenantID
	}
	compiled, err := h.compiledAccessPolicies(ctx, tenant)
	if err != nil {
		telemetry.Metrics().RecordAccessPolicy(ctx, accesspolicy.PlaneSkill, accesspolicy.ModeEnforce, "error")
		return false, "", "access_policy_unavailable", "access policy evaluation unavailable"
	}
	if len(compiled) == 0 {
		return true, "", "", ""
	}
	var rawArgs []byte
	if version != "" || digest != "" {
		rawArgs, _ = json.Marshal(map[string]any{"version": version, "digest": digest})
	}
	dec := accesspolicy.EvaluateCompiledStack(ctx, compiled, skillEvalInput(tenant, caller, skill, rawArgs, ap, h.now()))
	allowed, ruleID, errClass, msg := recordPlanePolicyOutcome(ctx, accesspolicy.PlaneSkill, dec, fmt.Sprintf("skill %q denied by access policy", skill.ID))
	if !allowed && errClass == "access_policy_denied" {
		reason := "access_policy_denied"
		if ruleID != "" {
			reason = "rule:" + ruleID
		}
		emitPolicyDenialAlert(h.alertSink(), tenant, accesspolicy.PlaneSkill, skill.ID, reason)
	}
	return allowed, ruleID, errClass, msg
}

func skillVisibleCompiledByAccessPolicy(
	ctx context.Context,
	compiled []*accesspolicy.CompiledPolicy,
	tenant string,
	caller sharing.Caller,
	skill accesspolicy.SkillFacts,
	ap *AccessPoint,
	now time.Time,
) bool {
	if len(compiled) == 0 {
		return true
	}
	return accesspolicy.VisibleCompiled(ctx, compiled, skillEvalInput(tenant, caller, skill, nil, ap, now))
}

func (h *ConnectedHandler) evaluateAgentAccessPolicy(
	ctx context.Context,
	tenant string,
	caller sharing.Caller,
	agent accesspolicy.AgentFacts,
	rawArgs []byte,
	ap *AccessPoint,
) (allowed bool, ruleID, errClass, message string) {
	if h == nil || h.Store == nil {
		return true, "", "", ""
	}
	if tenant == "" {
		tenant = caller.TenantID
	}
	compiled, err := h.compiledAccessPolicies(ctx, tenant)
	if err != nil {
		telemetry.Metrics().RecordAccessPolicy(ctx, accesspolicy.PlaneAgent, accesspolicy.ModeEnforce, "error")
		return false, "", "access_policy_unavailable", "access policy evaluation unavailable"
	}
	if len(compiled) == 0 {
		return true, "", "", ""
	}
	dec := accesspolicy.EvaluateCompiledStack(ctx, compiled, agentEvalInput(tenant, caller, agent, rawArgs, ap, h.now()))
	allowed, ruleID, errClass, msg := recordPlanePolicyOutcome(ctx, accesspolicy.PlaneAgent, dec, fmt.Sprintf("agent %q denied by access policy", agent.ID))
	if !allowed && errClass == "access_policy_denied" {
		reason := "access_policy_denied"
		if ruleID != "" {
			reason = "rule:" + ruleID
		}
		emitPolicyDenialAlert(h.alertSink(), tenant, accesspolicy.PlaneAgent, agent.ID, reason)
	}
	return allowed, ruleID, errClass, msg
}

func agentVisibleCompiledByAccessPolicy(
	ctx context.Context,
	compiled []*accesspolicy.CompiledPolicy,
	tenant string,
	caller sharing.Caller,
	agent accesspolicy.AgentFacts,
	ap *AccessPoint,
	now time.Time,
) bool {
	if len(compiled) == 0 {
		return true
	}
	return accesspolicy.VisibleCompiled(ctx, compiled, agentEvalInput(tenant, caller, agent, nil, ap, now))
}

func recordAccessPolicyAuditHits(ctx context.Context, plane string, hits []accesspolicy.Decision, usage *usageCapture) {
	if len(hits) == 0 {
		return
	}
	usage.accessPolicyAudit(hits)
	for _, hit := range hits {
		outcome := "deny"
		if hit.Class == accesspolicy.ClassEvalError {
			outcome = "error"
		}
		telemetry.Metrics().RecordAccessPolicy(ctx, plane, accesspolicy.ModeAudit, outcome)
	}
}

func (h *ConnectedHandler) handleAccessPolicyFailure(
	ctx context.Context,
	tenant, plane, resourceID, defaultMsg string,
	dec accesspolicy.StackDecision,
	usage *usageCapture,
) *execution.StatusError {
	outcome := "deny"
	class := "access_policy_denied"
	status := http.StatusForbidden
	code := "ACCESS_POLICY_DENIED"
	msg := dec.Message
	if dec.Class == accesspolicy.ClassEvalError {
		outcome = "error"
		class = "access_policy_unavailable"
		status = http.StatusServiceUnavailable
		code = "ACCESS_POLICY_UNAVAILABLE"
		if dec.Reason == accesspolicy.ReasonGroupsUnknown {
			msg = "verified group membership is required to evaluate access policy"
		} else {
			msg = "access policy evaluation unavailable"
		}
	} else if msg == "" {
		msg = defaultMsg
	}
	telemetry.Metrics().RecordAccessPolicy(ctx, plane, accesspolicy.ModeEnforce, outcome)
	usage.accessPolicyDecision(dec.PolicyID, dec.RuleID, class)
	if class == "access_policy_denied" {
		reason := "access_policy_denied"
		if dec.RuleID != "" {
			reason = "rule:" + dec.RuleID
		}
		emitPolicyDenialAlert(h.alertSink(), tenant, plane, resourceID, reason)
	}
	return &execution.StatusError{
		Status:  status,
		Code:    code,
		Message: msg,
	}
}

func (h *ConnectedHandler) evaluateSkillAccessPolicyWithStepUp(
	ctx context.Context,
	r *http.Request,
	tenant string,
	caller sharing.Caller,
	skill accesspolicy.SkillFacts,
	version, digest, op string,
	ap *AccessPoint,
	usage *usageCapture,
) (string, *stepUpChallenge, *execution.StatusError) {
	if h == nil || h.Store == nil {
		return "", nil, nil
	}
	if tenant == "" {
		tenant = caller.TenantID
	}
	compiled, err := h.compiledAccessPolicies(ctx, tenant)
	if err != nil {
		telemetry.Metrics().RecordAccessPolicy(ctx, accesspolicy.PlaneSkill, accesspolicy.ModeEnforce, "error")
		usage.accessPolicyDecision("", "", "access_policy_unavailable")
		return "", nil, &execution.StatusError{
			Status:  http.StatusServiceUnavailable,
			Code:    "ACCESS_POLICY_UNAVAILABLE",
			Message: "access policy evaluation unavailable",
		}
	}
	if len(compiled) == 0 {
		return "", nil, nil
	}
	var rawArgs []byte
	if version != "" || digest != "" {
		rawArgs, _ = json.Marshal(map[string]any{"version": version, "digest": digest})
	}
	in := skillEvalInput(tenant, caller, skill, rawArgs, ap, h.now().UTC())
	if op != "" {
		in.Request.Operation = op
	}
	if r != nil {
		in.Request.Method = r.Method
		in.Request.Path = r.URL.Path
		in.Request.TraceID = GetRequestID(r.Context())
	}
	dec := accesspolicy.EvaluateCompiledStack(ctx, compiled, in)
	recordAccessPolicyAuditHits(ctx, accesspolicy.PlaneSkill, dec.AuditHits, usage)
	enforceEvaluated := dec.Evaluated - len(auditMatchedCount(dec.Matched))
	if !dec.Allowed {
		if dec.Decision == accesspolicy.DecisionRequireApproval {
			telemetry.Metrics().RecordAccessPolicy(ctx, accesspolicy.PlaneSkill, accesspolicy.ModeEnforce, "require_approval")
			canonURI := capability.ForSkill(tenant, skill.ID).WithSubresource(op).String()
			if canonURI == "" {
				canonURI = capability.ForSkill(tenant, skill.ID).String()
			}
			approvedID, ch, stepErr := h.resolveStepUpApproval(ctx, r, tenant, accesspolicy.PlaneSkill, skill.ID, op, canonURI, rawArgs, dec, usage)
			if stepErr == nil {
				if enforceEvaluated > 0 {
					telemetry.Metrics().RecordAccessPolicy(ctx, accesspolicy.PlaneSkill, accesspolicy.ModeEnforce, "allow")
				}
				return approvedID, nil, nil
			}
			return "", ch, stepErr
		}
		return "", nil, h.handleAccessPolicyFailure(ctx, tenant, accesspolicy.PlaneSkill, skill.ID, fmt.Sprintf("skill %q denied by access policy", skill.ID), dec, usage)
	}
	if enforceEvaluated > 0 {
		telemetry.Metrics().RecordAccessPolicy(ctx, accesspolicy.PlaneSkill, accesspolicy.ModeEnforce, "allow")
	}
	return "", nil, nil
}

func (h *ConnectedHandler) evaluateAgentAccessPolicyWithStepUp(
	ctx context.Context,
	r *http.Request,
	tenant string,
	caller sharing.Caller,
	agent accesspolicy.AgentFacts,
	op string,
	rawArgs []byte,
	ap *AccessPoint,
	usage *usageCapture,
) (string, *stepUpChallenge, *execution.StatusError) {
	if h == nil || h.Store == nil {
		return "", nil, nil
	}
	if tenant == "" {
		tenant = caller.TenantID
	}
	compiled, err := h.compiledAccessPolicies(ctx, tenant)
	if err != nil {
		telemetry.Metrics().RecordAccessPolicy(ctx, accesspolicy.PlaneAgent, accesspolicy.ModeEnforce, "error")
		usage.accessPolicyDecision("", "", "access_policy_unavailable")
		return "", nil, &execution.StatusError{
			Status:  http.StatusServiceUnavailable,
			Code:    "ACCESS_POLICY_UNAVAILABLE",
			Message: "access policy evaluation unavailable",
		}
	}
	if len(compiled) == 0 {
		return "", nil, nil
	}
	in := agentEvalInput(tenant, caller, agent, rawArgs, ap, h.now().UTC())
	if op != "" {
		in.Request.Operation = op
	}
	if r != nil {
		in.Request.Method = r.Method
		in.Request.Path = r.URL.Path
		in.Request.TraceID = GetRequestID(r.Context())
	}
	dec := accesspolicy.EvaluateCompiledStack(ctx, compiled, in)
	recordAccessPolicyAuditHits(ctx, accesspolicy.PlaneAgent, dec.AuditHits, usage)
	enforceEvaluated := dec.Evaluated - len(auditMatchedCount(dec.Matched))
	if !dec.Allowed {
		if dec.Decision == accesspolicy.DecisionRequireApproval {
			telemetry.Metrics().RecordAccessPolicy(ctx, accesspolicy.PlaneAgent, accesspolicy.ModeEnforce, "require_approval")
			resID := agent.ID
			if resID == "" {
				resID = agent.Name
			}
			canonURI := capability.ForAgent(tenant, resID).WithSubresource(op).String()
			if canonURI == "" {
				canonURI = capability.ForAgent(tenant, resID).String()
			}
			approvedID, ch, stepErr := h.resolveStepUpApproval(ctx, r, tenant, accesspolicy.PlaneAgent, resID, op, canonURI, rawArgs, dec, usage)
			if stepErr == nil {
				if enforceEvaluated > 0 {
					telemetry.Metrics().RecordAccessPolicy(ctx, accesspolicy.PlaneAgent, accesspolicy.ModeEnforce, "allow")
				}
				return approvedID, nil, nil
			}
			return "", ch, stepErr
		}
		return "", nil, h.handleAccessPolicyFailure(ctx, tenant, accesspolicy.PlaneAgent, agent.ID, fmt.Sprintf("agent %q denied by access policy", agent.ID), dec, usage)
	}
	if enforceEvaluated > 0 {
		telemetry.Metrics().RecordAccessPolicy(ctx, accesspolicy.PlaneAgent, accesspolicy.ModeEnforce, "allow")
	}
	return "", nil, nil
}

func (h *ConnectedHandler) evaluateDirectAgentAccessPolicy(
	ctx context.Context,
	r *http.Request,
	tenant, connID, agentName, op, provider string,
	sum trust.Summary,
	rawArgs []byte,
	usage *usageCapture,
) error {
	if h == nil || h.Store == nil || r == nil {
		return nil
	}
	compiled, err := h.compiledAccessPolicies(ctx, tenant)
	if err != nil {
		telemetry.Metrics().RecordAccessPolicy(ctx, accesspolicy.PlaneAgent, accesspolicy.ModeEnforce, "error")
		usage.accessPolicyDecision("", "", "access_policy_unavailable")
		return &execution.StatusError{
			Status:  http.StatusServiceUnavailable,
			Code:    "ACCESS_POLICY_UNAVAILABLE",
			Message: "access policy evaluation unavailable",
		}
	}
	if len(compiled) == 0 {
		return nil
	}
	var apFacts accesspolicy.AccessPoint
	if call := accessPointCallFrom(r.Context()); call != nil {
		apFacts.ID = call.ID
		apFacts.Labels = call.labels
	}
	if agentName == "" {
		agentName = connID
	}
	tf := accessPolicyTrustFacts(sum)
	in := accesspolicy.EvalInput{
		Plane:       accesspolicy.PlaneAgent,
		Now:         h.now().UTC(),
		Caller:      h.accessPolicyCaller(r),
		AccessPoint: apFacts,
		Request: accesspolicy.RequestFacts{
			TenantID:  tenant,
			Method:    r.Method,
			Path:      r.URL.Path,
			Operation: op,
			TraceID:   GetRequestID(r.Context()),
		},
		Agent: accesspolicy.AgentFacts{
			ID:       connID,
			Name:     agentName,
			TenantID: tenant,
			Protocol: provider,
			Trust:    *tf,
		},
		Args:  rawArgs,
		Trust: tf,
	}
	dec := accesspolicy.EvaluateCompiledStack(ctx, compiled, in)
	recordAccessPolicyAuditHits(ctx, accesspolicy.PlaneAgent, dec.AuditHits, usage)
	enforceEvaluated := dec.Evaluated - len(auditMatchedCount(dec.Matched))
	if !dec.Allowed {
		if dec.Decision == accesspolicy.DecisionRequireApproval {
			telemetry.Metrics().RecordAccessPolicy(ctx, accesspolicy.PlaneAgent, accesspolicy.ModeEnforce, "require_approval")
			resID := connID
			if resID == "" {
				resID = agentName
			}
			canonURI := capability.ForAgent(tenant, resID).WithSubresource(op).String()
			if canonURI == "" {
				canonURI = capability.ForAgent(tenant, resID).String()
			}
			_, _, stepErr := h.resolveStepUpApproval(ctx, r, tenant, accesspolicy.PlaneAgent, resID, op, canonURI, rawArgs, dec, usage)
			if stepErr == nil {
				if enforceEvaluated > 0 {
					telemetry.Metrics().RecordAccessPolicy(ctx, accesspolicy.PlaneAgent, accesspolicy.ModeEnforce, "allow")
				}
				return nil
			}
			return stepErr
		}
		resID := connID
		if resID == "" {
			resID = agentName
		}
		return h.handleAccessPolicyFailure(ctx, tenant, accesspolicy.PlaneAgent, resID, "agent access denied by access policy", dec, usage)
	}
	if enforceEvaluated > 0 {
		telemetry.Metrics().RecordAccessPolicy(ctx, accesspolicy.PlaneAgent, accesspolicy.ModeEnforce, "allow")
	}
	return nil
}

func (h *ConnectedHandler) evaluateMemoryAccessPolicy(
	ctx context.Context,
	r *http.Request,
	tenant string,
	ns *memplex.NamespaceSpec,
	key, op string,
	rawArgs []byte,
	usage *usageCapture,
) (string, *stepUpChallenge, *execution.StatusError) {
	if h == nil || h.Store == nil || r == nil || ns == nil {
		return "", nil, nil
	}
	compiled, err := h.compiledAccessPolicies(ctx, tenant)
	if err != nil {
		telemetry.Metrics().RecordAccessPolicy(ctx, accesspolicy.PlaneMemory, accesspolicy.ModeEnforce, "error")
		usage.accessPolicyDecision("", "", "access_policy_unavailable")
		return "", nil, &execution.StatusError{
			Status:  http.StatusServiceUnavailable,
			Code:    "ACCESS_POLICY_UNAVAILABLE",
			Message: "access policy evaluation unavailable",
		}
	}
	if len(compiled) == 0 {
		return "", nil, nil
	}
	var apFacts accesspolicy.AccessPoint
	if call := accessPointCallFrom(r.Context()); call != nil {
		apFacts.ID = call.ID
		apFacts.Labels = call.labels
	}
	in := accesspolicy.EvalInput{
		Plane:       accesspolicy.PlaneMemory,
		Now:         h.now().UTC(),
		Caller:      h.accessPolicyCaller(r),
		AccessPoint: apFacts,
		Request: accesspolicy.RequestFacts{
			TenantID:  tenant,
			Method:    r.Method,
			Path:      r.URL.Path,
			Operation: op,
			TraceID:   GetRequestID(r.Context()),
		},
		Memory: accesspolicy.MemoryFacts{
			Namespace:  ns.ID,
			Key:        key,
			Operation:  op,
			Visibility: string(ns.Visibility),
			Tags:       accessPolicyMapTags(ns.Tags),
		},
		Args: rawArgs,
	}
	dec := accesspolicy.EvaluateCompiledStack(ctx, compiled, in)
	recordAccessPolicyAuditHits(ctx, accesspolicy.PlaneMemory, dec.AuditHits, usage)
	enforceEvaluated := dec.Evaluated - len(auditMatchedCount(dec.Matched))
	if !dec.Allowed {
		if dec.Decision == accesspolicy.DecisionRequireApproval {
			telemetry.Metrics().RecordAccessPolicy(ctx, accesspolicy.PlaneMemory, accesspolicy.ModeEnforce, "require_approval")
			canonURI := capability.ForMemory(tenant, ns.ID).WithSubresource(op).String()
			if len(rawArgs) == 0 && key != "" {
				rawArgs, _ = json.Marshal(map[string]string{"namespace": ns.ID, "key": key, "operation": op})
			}
			approvedID, ch, stepErr := h.resolveStepUpApproval(ctx, r, tenant, accesspolicy.PlaneMemory, ns.ID, op, canonURI, rawArgs, dec, usage)
			if stepErr == nil {
				if enforceEvaluated > 0 {
					telemetry.Metrics().RecordAccessPolicy(ctx, accesspolicy.PlaneMemory, accesspolicy.ModeEnforce, "allow")
				}
				return approvedID, nil, nil
			}
			return "", ch, stepErr
		}
		return "", nil, h.handleAccessPolicyFailure(ctx, tenant, accesspolicy.PlaneMemory, ns.ID, "memory access denied by access policy", dec, usage)
	}
	if enforceEvaluated > 0 {
		telemetry.Metrics().RecordAccessPolicy(ctx, accesspolicy.PlaneMemory, accesspolicy.ModeEnforce, "allow")
	}
	return "", nil, nil
}

type agentPolicyNameCtxKey struct{}

func withAgentPolicyName(ctx context.Context, name string) context.Context {
	name = strings.TrimSpace(name)
	if ctx == nil {
		ctx = context.Background()
	}
	if name == "" {
		return ctx
	}
	return context.WithValue(ctx, agentPolicyNameCtxKey{}, name)
}

func agentPolicyNameFrom(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	name, _ := ctx.Value(agentPolicyNameCtxKey{}).(string)
	return name
}

func modelCapabilityURI(tenant, surfaceID, modelID string) string {
	base := capability.ForModel(tenant, surfaceID)
	if modelID == "" {
		return base.String()
	}
	if sub, ver, ok := strings.Cut(modelID, "@"); ok && sub != "" && ver != "" {
		if u := base.WithSubresource(sub).WithVersion(ver).String(); u != "" {
			return u
		}
	}
	if u := base.WithSubresource(modelID).String(); u != "" {
		return u
	}
	return base.String()
}
