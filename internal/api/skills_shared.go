package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/skillsplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/trust"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

var reservedSkillIDs = map[string]bool{
	"servers":     true,
	"invocations": true,
}

func isReservedSkillID(id string) bool {
	return reservedSkillIDs[strings.ToLower(strings.TrimSpace(id))]
}

func ensureRequestID(r *http.Request) (*http.Request, string) {
	if rid := GetRequestID(r.Context()); rid != "" {
		return r, rid
	}
	rid := "req-" + processRequestToken + "-" + formatUint(processRequestCounter.Add(1))
	ctx := context.WithValue(r.Context(), keyRequestID, rid)
	return r.WithContext(ctx), rid
}

func newChildRequestContext(ctx context.Context, parentReqID string) (context.Context, string) {
	childID := "req-" + processRequestToken + "-" + formatUint(processRequestCounter.Add(1))
	ctx = withParentRequestID(ctx, parentReqID)
	ctx = context.WithValue(ctx, keyRequestID, childID)
	return ctx, childID
}

func (h *ConnectedHandler) flushLedger() {
	if h != nil && h.Ledger != nil {
		h.Ledger.Flush()
	}
}

// SharedSkillView augments skillsplex.Skill with its current digest-pinned trust summary.
type SharedSkillView struct {
	*skillsplex.Skill
	Version string        `json:"version,omitempty"`
	Digest  string        `json:"digest,omitempty"`
	Trust   trust.Summary `json:"trust"`
}

func newSharedSkillView(sk *skillsplex.Skill, sum trust.Summary) SharedSkillView {
	var ver, dig string
	if sk != nil {
		ver = sk.LatestVersion
		dig = sk.LatestDigest
	}
	return SharedSkillView{Skill: sk, Version: ver, Digest: dig, Trust: sum}
}

// SharedSkillPublishResponse returns updated skill metadata, the published version, and its trust summary.
type SharedSkillPublishResponse struct {
	*skillsplex.Skill
	Version          string                   `json:"version,omitempty"`
	Digest           string                   `json:"digest,omitempty"`
	PublishedVersion *skillsplex.SkillVersion `json:"published_version"`
	Trust            trust.Summary            `json:"trust"`
}

// SharedSkillBundleResponse is the managed bundle payload served on control-plane and access-point bundle fetches.
type SharedSkillBundleResponse struct {
	ID          string                 `json:"id"`
	Name        string                 `json:"name"`
	Description string                 `json:"description,omitempty"`
	Version     string                 `json:"version"`
	Digest      string                 `json:"digest"`
	Visibility  sharing.Visibility     `json:"visibility"`
	Owner       sharing.Owner          `json:"owner"`
	Provenance  sharing.Provenance     `json:"provenance"`
	Trust       trust.Summary          `json:"trust"`
	RequestID   string                 `json:"request_id"`
	Files       []skillsplex.SkillFile `json:"files"`
}

func (h *ConnectedHandler) skillTierLookup(tenant string) skillsplex.TierLookup {
	return func(ctx context.Context, skillID, digest string) (string, error) {
		ts := h.trustService()
		if ts == nil {
			return trust.TierUnverified, nil
		}
		var owner sharing.Owner
		var prov sharing.Provenance
		if h.Store != nil {
			if rec, err := h.Store.Get(ctx, tenant, skillsplex.KindSkill, skillID); err == nil {
				var sk struct {
					Owner      sharing.Owner      `json:"owner"`
					Provenance sharing.Provenance `json:"provenance"`
				}
				_ = json.Unmarshal(rec.Spec, &sk)
				owner = sk.Owner
				prov = sk.Provenance
			}
		}
		sum, err := evaluateTrustWithQuarantineAlert(ctx, h.Store, h.alertSink(), ts, trust.Target{
			TenantID:     tenant,
			Plane:        usageledger.PlaneSkills,
			ResourceID:   skillID,
			TargetDigest: digest,
			Owner:        owner,
			Provenance:   prov,
		})
		if err != nil {
			return "", err
		}
		return sum.Tier, nil
	}
}

func (h *ConnectedHandler) evaluateSkillTrust(ctx context.Context, tenant string, sk *skillsplex.Skill, digest string) (trust.Summary, error) {
	if digest == "" && sk != nil {
		digest = sk.LatestDigest
	}
	ts := h.trustService()
	if ts == nil {
		return trust.Summary{Tier: trust.TierUnverified, Digest: digest}, nil
	}
	var owner sharing.Owner
	var prov sharing.Provenance
	var skillID string
	if sk != nil {
		owner = sk.Owner
		prov = sk.Provenance
		skillID = sk.ID
	}
	return evaluateTrustWithQuarantineAlert(ctx, h.Store, h.alertSink(), ts, trust.Target{
		TenantID:     tenant,
		Plane:        usageledger.PlaneSkills,
		ResourceID:   skillID,
		TargetDigest: digest,
		Owner:        owner,
		Provenance:   prov,
	})
}

func writeSkillsPlexError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, sharing.ErrUnauthorized):
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
	case errors.Is(err, sharing.ErrForbidden), errors.Is(err, skillsplex.ErrForbidden):
		if strings.HasSuffix(err.Error(), ": quarantined") || strings.Contains(err.Error(), "is quarantined") {
			Error(w, r, http.StatusForbidden, "TRUST_POLICY_DENIED", err.Error())
			return
		}
		Error(w, r, http.StatusForbidden, "SHARE_ACCESS_DENIED", err.Error())
	case errors.Is(err, skillsplex.ErrVersionNotFound):
		Error(w, r, http.StatusNotFound, "SKILL_VERSION_NOT_FOUND", err.Error())
	case errors.Is(err, skillsplex.ErrNotFound), errors.Is(err, resources.ErrNotFound), errors.Is(err, trust.ErrNotFound):
		Error(w, r, http.StatusNotFound, "SKILL_NOT_FOUND", "skill not found")
	case errors.Is(err, skillsplex.ErrAlreadyExists):
		Error(w, r, http.StatusConflict, "ALREADY_EXISTS", err.Error())
	case errors.Is(err, skillsplex.ErrVersionImmutable):
		Error(w, r, http.StatusConflict, "VERSION_IMMUTABLE", err.Error())
	case errors.Is(err, skillsplex.ErrConflict), errors.Is(err, resources.ErrConflict):
		Error(w, r, http.StatusConflict, "REVISION_CONFLICT", err.Error())
	case errors.Is(err, skillsplex.ErrInvalid),
		errors.Is(err, sharing.ErrInvalidOwner),
		errors.Is(err, sharing.ErrInvalidGrant),
		errors.Is(err, sharing.ErrInvalidVisibility),
		errors.Is(err, trust.ErrInvalid):
		Error(w, r, http.StatusBadRequest, "INVALID_SKILL", err.Error())
	default:
		Error(w, r, http.StatusInternalServerError, "INTERNAL", "skill operation failed")
	}
}

func decodeControlJSON(r *http.Request, maxBytes int64, dst any) error {
	if maxBytes <= 0 {
		maxBytes = 4 << 20
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	if err != nil {
		return fmt.Errorf("%w: unreadable request body", skillsplex.ErrInvalid)
	}
	if int64(len(data)) > maxBytes {
		return errBodyTooLarge
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("%w: %v", skillsplex.ErrInvalid, err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("%w: trailing JSON data", skillsplex.ErrInvalid)
	}
	return nil
}

var errBodyTooLarge = errors.New("request body exceeds maximum size")

func parseSkillListFilter(r *http.Request) (skillsplex.ListFilter, string, string, error) {
	q := r.URL.Query()
	filter := skillsplex.ListFilter{
		OwnerPrincipalID: strings.TrimSpace(q.Get("owner")),
		OwnerGroup:       strings.TrimSpace(q.Get("owner_group")),
		Visibility:       sharing.Visibility(strings.TrimSpace(q.Get("visibility"))),
		Query:            strings.TrimSpace(q.Get("q")),
	}
	if filter.Visibility != "" &&
		filter.Visibility != sharing.VisibilityPrivate &&
		filter.Visibility != sharing.VisibilityShared &&
		filter.Visibility != sharing.VisibilityTenant {
		return filter, "", "", fmt.Errorf("visibility must be one of private, shared, tenant")
	}
	createdByKind := strings.TrimSpace(q.Get("created_by_kind"))
	if createdByKind != "" && createdByKind != CallerUser && createdByKind != CallerAgent && createdByKind != CallerClient {
		return filter, "", "", fmt.Errorf("created_by_kind must be one of user, agent, client")
	}
	minTrustTier := strings.TrimSpace(q.Get("min_trust_tier"))
	if minTrustTier != "" {
		if rank, ok := trust.TierRank(minTrustTier); !ok || rank < 0 {
			return filter, "", "", fmt.Errorf("min_trust_tier must be one of unverified, emerging, trusted, verified")
		}
	}
	tags := map[string]string{}
	for _, rawTag := range q["tag"] {
		rawTag = strings.TrimSpace(rawTag)
		if rawTag == "" {
			continue
		}
		if k, v, ok := strings.Cut(rawTag, "="); ok {
			tags[strings.TrimSpace(k)] = strings.TrimSpace(v)
		} else if k, v, ok := strings.Cut(rawTag, ":"); ok {
			tags[strings.TrimSpace(k)] = strings.TrimSpace(v)
		} else {
			tags[rawTag] = "true"
		}
	}
	for key, vals := range q {
		if tagKey, ok := strings.CutPrefix(key, "tag."); ok && tagKey != "" && len(vals) > 0 {
			tags[tagKey] = vals[len(vals)-1]
		}
	}
	if len(tags) > 0 {
		filter.Tags = tags
	}
	return filter, createdByKind, minTrustTier, nil
}

func (h *ConnectedHandler) listVisibleSkillViews(
	ctx context.Context,
	tenant string,
	caller sharing.Caller,
	filter skillsplex.ListFilter,
	createdByKind string,
	minTrustTier string,
	ap *AccessPoint,
	skillRules *toolpolicy.Set,
) ([]SharedSkillView, error) {
	svc := h.skillsPlexService()
	if svc == nil {
		return []SharedSkillView{}, nil
	}
	tierFn := h.skillTierLookup(tenant)
	items, err := svc.ListVisible(ctx, caller, filter, tierFn)
	if err != nil {
		return nil, err
	}
	compiledPolicies, pErr := h.compiledAccessPolicies(ctx, tenant)
	if pErr != nil {
		return nil, pErr
	}
	out := make([]SharedSkillView, 0, len(items))
	pCaller := policyCallerFromSharing(caller)
	now := h.now()
	for _, sk := range items {
		if createdByKind != "" && sk.Provenance.CreatedByCallerKind != createdByKind {
			continue
		}
		tags := accessPolicyMapTags(sk.Tags)
		var readable []skillsplex.VersionSummary
		var chosen *skillsplex.VersionSummary
		var chosenSum trust.Summary
		for _, vs := range sk.Versions {
			sum, err := h.evaluateSkillTrust(ctx, tenant, sk, vs.Digest)
			if err != nil {
				return nil, err
			}
			if !svc.CanReadVersion(caller, sk, vs.Version, vs.Digest, sum.Tier) {
				continue
			}
			readable = append(readable, vs)
			if minTrustTier != "" && !trust.MeetTier(sum.Tier, minTrustTier) {
				continue
			}
			if ap != nil {
				if sum.Quarantined || sum.Tier == trust.TierQuarantined {
					continue
				}
				if ap.MinSkillTrustTier != "" && !trust.MeetTier(sum.Tier, ap.MinSkillTrustTier) {
					continue
				}
				if skillRules.Len() > 0 {
					tf := sum.ToolPolicyFacts()
					facts := toolpolicy.Facts{
						ToolName:        sk.ID,
						ToolConnection:  "skillsplex",
						Caller:          pCaller,
						AccessPointID:   ap.ID,
						AccessPointTags: ap.Labels,
						Time:            now,
						Trust:           &tf,
					}
					if skillRules.Hidden(ctx, facts) {
						continue
					}
				}
			}
			if !skillVisibleCompiledByAccessPolicy(ctx, compiledPolicies, tenant, caller, accesspolicy.SkillFacts{
				ID:         sk.ID,
				Name:       sk.Name,
				Owner:      sk.Owner.PrincipalID,
				TenantID:   tenant,
				Visibility: string(sk.Visibility),
				Tags:       tags,
				Trust:      *accessPolicyTrustFacts(sum),
			}, ap, now) {
				continue
			}
			vsCopy := vs
			chosen = &vsCopy
			chosenSum = sum
		}
		if chosen == nil || len(readable) == 0 {
			continue
		}
		viewSk := sk.Clone()
		viewSk.Versions = readable
		viewSk.LatestVersion = chosen.Version
		viewSk.LatestDigest = chosen.Digest
		out = append(out, newSharedSkillView(viewSk, chosenSum))
	}
	return out, nil
}

// ListSharedSkills serves GET /api/v1/skills.
func (h *ConnectedHandler) ListSharedSkills(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	caller, err := h.sharingCaller(r, tenant)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	filter, createdByKind, minTrustTier, err := parseSkillListFilter(r)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_FILTER", err.Error())
		return
	}
	views, err := h.listVisibleSkillViews(r.Context(), tenant, caller, filter, createdByKind, minTrustTier, nil, nil)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	JSON(w, http.StatusOK, map[string]any{"shared_skills": views})
}

type createSkillRequest struct {
	ID          string                 `json:"id,omitempty"`
	Name        string                 `json:"name,omitempty"`
	Description string                 `json:"description,omitempty"`
	Tags        map[string]string      `json:"tags,omitempty"`
	Triggers    []string               `json:"triggers,omitempty"`
	Version     string                 `json:"version,omitempty"`
	Notes       string                 `json:"notes,omitempty"`
	Files       []skillsplex.SkillFile `json:"files"`
	Owner       sharing.Owner          `json:"owner,omitempty"`
	Visibility  sharing.Visibility     `json:"visibility,omitempty"`
	Grants      []sharing.Grant        `json:"grants,omitempty"`
}

func (h *ConnectedHandler) createSharedSkillForCaller(w http.ResponseWriter, r *http.Request, tenant string, caller sharing.Caller) {
	svc := h.skillsPlexService()
	if svc == nil {
		Error(w, r, http.StatusServiceUnavailable, "STORE_UNAVAILABLE", "skill registry unavailable")
		return
	}
	var req createSkillRequest
	maxBytes := int64(skillsplex.MaxBundleJSONBytes)
	if err := decodeControlJSON(r, maxBytes, &req); err != nil {
		if errors.Is(err, errBodyTooLarge) {
			Error(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", err.Error())
			return
		}
		writeSkillsPlexError(w, r, err)
		return
	}
	id := strings.TrimSpace(req.ID)
	if id == "" && skillsplex.ValidSlug(strings.TrimSpace(req.Name)) {
		id = strings.TrimSpace(req.Name)
	}
	if isReservedSkillID(id) {
		Error(w, r, http.StatusBadRequest, "INVALID_SKILL", fmt.Sprintf("skill id %q is reserved", id))
		return
	}
	tags := req.Tags
	if len(req.Triggers) > 0 {
		if tags == nil {
			tags = map[string]string{}
		}
		if _, exists := tags["triggers"]; !exists {
			joined := strings.Join(req.Triggers, ",")
			if len(joined) <= 128 {
				tags["triggers"] = joined
			}
		}
	}
	sk, ver, err := svc.Create(r.Context(), caller, skillsplex.CreateInput{
		ID:          id,
		Name:        req.Name,
		Description: req.Description,
		Tags:        tags,
		Version:     req.Version,
		Notes:       req.Notes,
		Files:       req.Files,
		Owner:       req.Owner,
		Visibility:  req.Visibility,
		Grants:      req.Grants,
	})
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	sum, err := h.evaluateSkillTrust(r.Context(), tenant, sk, ver.Digest)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	w.Header().Set("ETag", fmt.Sprintf("%q", strconv.FormatUint(sk.Revision, 10)))
	JSON(w, http.StatusCreated, newSharedSkillView(sk, sum))
}

// CreateSharedSkill serves POST /api/v1/skills.
func (h *ConnectedHandler) CreateSharedSkill(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	caller, err := h.sharingCaller(r, tenant)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	h.createSharedSkillForCaller(w, r, tenant, caller)
}

// GetSharedSkill serves GET /api/v1/skills/{id}.
func (h *ConnectedHandler) GetSharedSkill(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	caller, err := h.sharingCaller(r, tenant)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	h.getSharedSkillForCaller(w, r, tenant, caller, idParam(r))
}

func (h *ConnectedHandler) getSharedSkillForCaller(w http.ResponseWriter, r *http.Request, tenant string, caller sharing.Caller, id string) {
	svc := h.skillsPlexService()
	if svc == nil {
		Error(w, r, http.StatusServiceUnavailable, "STORE_UNAVAILABLE", "skill registry unavailable")
		return
	}
	tierFn := h.skillTierLookup(tenant)
	sk, err := svc.Get(r.Context(), caller, id, tierFn)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	viewSk := sk.Clone()
	var readable []skillsplex.VersionSummary
	var topSum trust.Summary
	for _, vs := range sk.Versions {
		sum, tErr := h.evaluateSkillTrust(r.Context(), tenant, sk, vs.Digest)
		if tErr != nil {
			writeSkillsPlexError(w, r, tErr)
			return
		}
		if svc.CanReadVersion(caller, sk, vs.Version, vs.Digest, sum.Tier) {
			readable = append(readable, vs)
			topSum = sum
		}
	}
	if len(readable) == 0 {
		writeSkillsPlexError(w, r, skillsplex.ErrForbidden)
		return
	}
	top := readable[len(readable)-1]
	viewSk.Versions = readable
	viewSk.LatestVersion = top.Version
	viewSk.LatestDigest = top.Digest
	w.Header().Set("ETag", fmt.Sprintf("%q", strconv.FormatUint(sk.Revision, 10)))
	JSON(w, http.StatusOK, newSharedSkillView(viewSk, topSum))
}

type publishSkillVersionRequest struct {
	ID               string                 `json:"id,omitempty"`
	Name             string                 `json:"name,omitempty"`
	Visibility       sharing.Visibility     `json:"visibility,omitempty"`
	Owner            *sharing.Owner         `json:"owner,omitempty"`
	Grants           []sharing.Grant        `json:"grants,omitempty"`
	Tags             map[string]string      `json:"tags,omitempty"`
	Triggers         []string               `json:"triggers,omitempty"`
	Version          string                 `json:"version,omitempty"`
	Notes            string                 `json:"notes,omitempty"`
	Description      *string                `json:"description,omitempty"`
	Files            []skillsplex.SkillFile `json:"files"`
	Revision         *uint64                `json:"revision,omitempty"`
	ExpectedRevision *uint64                `json:"expected_revision,omitempty"`
}

func resolveCASRevision(r *http.Request, revA, revB *uint64) (uint64, bool, error) {
	if strings.TrimSpace(r.Header.Get("If-Match")) != "" {
		rev, err := revision(r)
		if err != nil || rev == 0 {
			return 0, true, fmt.Errorf("invalid If-Match revision")
		}
		return rev, true, nil
	}
	if revA != nil {
		if *revA == 0 {
			return 0, true, fmt.Errorf("revision must be positive")
		}
		return *revA, true, nil
	}
	if revB != nil {
		if *revB == 0 {
			return 0, true, fmt.Errorf("expected_revision must be positive")
		}
		return *revB, true, nil
	}
	return 0, false, nil
}

func (h *ConnectedHandler) publishSkillVersionForCaller(w http.ResponseWriter, r *http.Request, tenant string, caller sharing.Caller, id string) {
	svc := h.skillsPlexService()
	if svc == nil {
		Error(w, r, http.StatusServiceUnavailable, "STORE_UNAVAILABLE", "skill registry unavailable")
		return
	}
	var req publishSkillVersionRequest
	maxBytes := int64(skillsplex.MaxBundleJSONBytes)
	if err := decodeControlJSON(r, maxBytes, &req); err != nil {
		if errors.Is(err, errBodyTooLarge) {
			Error(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", err.Error())
			return
		}
		writeSkillsPlexError(w, r, err)
		return
	}
	if bodyID := strings.TrimSpace(req.ID); bodyID != "" && bodyID != id {
		Error(w, r, http.StatusBadRequest, "INVALID_SKILL", fmt.Sprintf("skill id %q in body does not match path %q", bodyID, id))
		return
	}
	expectedRev, _, revErr := resolveCASRevision(r, req.Revision, req.ExpectedRevision)
	if revErr != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REVISION", revErr.Error())
		return
	}
	existedBefore := false
	if existing, gErr := svc.Get(r.Context(), caller, id, h.skillTierLookup(tenant)); gErr == nil && req.Version != "" {
		for _, vs := range existing.Versions {
			if vs.Version == req.Version {
				existedBefore = true
				break
			}
		}
	}
	sk, ver, err := svc.PublishVersion(r.Context(), caller, id, skillsplex.PublishVersionInput{
		Version:          req.Version,
		Notes:            req.Notes,
		Description:      req.Description,
		Files:            req.Files,
		ExpectedRevision: expectedRev,
	}, h.skillTierLookup(tenant))
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	sum, err := h.evaluateSkillTrust(r.Context(), tenant, sk, ver.Digest)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	status := http.StatusCreated
	if existedBefore {
		status = http.StatusOK
	}
	w.Header().Set("ETag", fmt.Sprintf("%q", strconv.FormatUint(sk.Revision, 10)))
	JSON(w, status, SharedSkillPublishResponse{
		Skill:            sk,
		Version:          ver.Version,
		Digest:           ver.Digest,
		PublishedVersion: ver,
		Trust:            sum,
	})
}

// PublishSharedSkillVersion serves POST /api/v1/skills/{id}/versions.
func (h *ConnectedHandler) PublishSharedSkillVersion(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	caller, err := h.sharingCaller(r, tenant)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	h.publishSkillVersionForCaller(w, r, tenant, caller, idParam(r))
}

type updateSharesRequest struct {
	Visibility       sharing.Visibility `json:"visibility,omitempty"`
	Grants           []sharing.Grant    `json:"grants"`
	Owner            *sharing.Owner     `json:"owner,omitempty"`
	Revision         *uint64            `json:"revision,omitempty"`
	ExpectedRevision *uint64            `json:"expected_revision,omitempty"`
}

func (h *ConnectedHandler) updateSkillSharesForCaller(w http.ResponseWriter, r *http.Request, tenant string, caller sharing.Caller, id string) {
	svc := h.skillsPlexService()
	if svc == nil {
		Error(w, r, http.StatusServiceUnavailable, "STORE_UNAVAILABLE", "skill registry unavailable")
		return
	}
	var req updateSharesRequest
	if err := decodeControlJSON(r, h.maxControlBodyBytes(), &req); err != nil {
		if errors.Is(err, errBodyTooLarge) {
			Error(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", err.Error())
			return
		}
		writeSkillsPlexError(w, r, err)
		return
	}
	expectedRev, explicitCAS, revErr := resolveCASRevision(r, req.Revision, req.ExpectedRevision)
	if revErr != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REVISION", revErr.Error())
		return
	}
	if !explicitCAS {
		rec, err := h.Store.Get(r.Context(), tenant, skillsplex.KindSkill, id)
		if err != nil {
			writeSkillsPlexError(w, r, err)
			return
		}
		expectedRev = rec.Revision
	}
	sk, err := svc.UpdateSharing(r.Context(), caller, id, expectedRev, req.Visibility, req.Grants, req.Owner, h.skillTierLookup(tenant))
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	sum, err := h.evaluateSkillTrust(r.Context(), tenant, sk, sk.LatestDigest)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	w.Header().Set("ETag", fmt.Sprintf("%q", strconv.FormatUint(sk.Revision, 10)))
	JSON(w, http.StatusOK, newSharedSkillView(sk, sum))
}

// UpdateSharedSkillShares serves PUT /api/v1/skills/{id}/shares.
func (h *ConnectedHandler) UpdateSharedSkillShares(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	caller, err := h.sharingCaller(r, tenant)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	h.updateSkillSharesForCaller(w, r, tenant, caller, idParam(r))
}

type forkResourceRequest struct {
	NewID          string             `json:"new_id"`
	NewName        string             `json:"new_name,omitempty"`
	Description    string             `json:"description,omitempty"`
	Version        string             `json:"version,omitempty"`
	SourceVersion  string             `json:"source_version,omitempty"`
	InitialVersion string             `json:"initial_version,omitempty"`
	Owner          sharing.Owner      `json:"owner,omitempty"`
	Visibility     sharing.Visibility `json:"visibility,omitempty"`
	Grants         []sharing.Grant    `json:"grants,omitempty"`
}

func resolveSkillForkVersions(src *skillsplex.Skill, req forkResourceRequest) (sourceVer, initialVer string) {
	sourceVer = strings.TrimSpace(req.SourceVersion)
	initialVer = strings.TrimSpace(req.InitialVersion)
	ver := strings.TrimSpace(req.Version)
	if ver == "" {
		return sourceVer, initialVer
	}
	if sourceVer != "" {
		if initialVer == "" {
			initialVer = ver
		}
		return sourceVer, initialVer
	}
	if strings.HasPrefix(ver, "sha256:") || ver == "latest" {
		return ver, initialVer
	}
	if src != nil {
		for _, vs := range src.Versions {
			if vs.Version == ver {
				if initialVer == "" {
					initialVer = ver
				}
				return ver, initialVer
			}
		}
	}
	if initialVer == "" {
		initialVer = ver
	}
	return sourceVer, initialVer
}

func (h *ConnectedHandler) forkSkillForCaller(w http.ResponseWriter, r *http.Request, tenant string, caller sharing.Caller, sourceID string) {
	svc := h.skillsPlexService()
	if svc == nil {
		Error(w, r, http.StatusServiceUnavailable, "STORE_UNAVAILABLE", "skill registry unavailable")
		return
	}
	var req forkResourceRequest
	if err := decodeControlJSON(r, h.maxControlBodyBytes(), &req); err != nil {
		if errors.Is(err, errBodyTooLarge) {
			Error(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", err.Error())
			return
		}
		writeSkillsPlexError(w, r, err)
		return
	}
	if isReservedSkillID(req.NewID) {
		Error(w, r, http.StatusBadRequest, "INVALID_SKILL", fmt.Sprintf("skill id %q is reserved", req.NewID))
		return
	}
	src, _ := svc.Get(r.Context(), caller, sourceID, h.skillTierLookup(tenant))
	srcVer, initVer := resolveSkillForkVersions(src, req)
	sk, ver, err := svc.Fork(r.Context(), caller, sourceID, skillsplex.ForkInput{
		NewID:          strings.TrimSpace(req.NewID),
		NewName:        req.NewName,
		Description:    req.Description,
		SourceVersion:  srcVer,
		InitialVersion: initVer,
		Owner:          req.Owner,
		Visibility:     req.Visibility,
		Grants:         req.Grants,
	}, h.skillTierLookup(tenant))
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	sum, err := h.evaluateSkillTrust(r.Context(), tenant, sk, ver.Digest)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	w.Header().Set("ETag", fmt.Sprintf("%q", strconv.FormatUint(sk.Revision, 10)))
	JSON(w, http.StatusCreated, newSharedSkillView(sk, sum))
}

// ForkSharedSkill serves POST /api/v1/skills/{id}/fork.
func (h *ConnectedHandler) ForkSharedSkill(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	caller, err := h.sharingCaller(r, tenant)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	h.forkSkillForCaller(w, r, tenant, caller, idParam(r))
}

func resolveSkillTargetDigest(sk *skillsplex.Skill, versionParam, digestParam string) (string, error) {
	versionParam = strings.TrimSpace(versionParam)
	digestParam = strings.TrimSpace(digestParam)
	if digestParam != "" {
		if !sharing.ValidDigest(digestParam) {
			return "", fmt.Errorf("%w: invalid sha256 digest", skillsplex.ErrInvalid)
		}
		if versionParam != "" {
			for _, vs := range sk.Versions {
				if vs.Version == versionParam {
					if vs.Digest != digestParam {
						return "", fmt.Errorf("%w: version %q does not match digest %s", skillsplex.ErrInvalid, versionParam, digestParam)
					}
					return digestParam, nil
				}
			}
			return "", skillsplex.ErrVersionNotFound
		}
		for _, vs := range sk.Versions {
			if vs.Digest == digestParam {
				return digestParam, nil
			}
		}
		return "", skillsplex.ErrVersionNotFound
	}
	if versionParam == "" || versionParam == "latest" {
		return sk.LatestDigest, nil
	}
	if strings.HasPrefix(versionParam, "sha256:") {
		return resolveSkillTargetDigest(sk, "", versionParam)
	}
	for _, vs := range sk.Versions {
		if vs.Version == versionParam {
			return vs.Digest, nil
		}
	}
	return "", skillsplex.ErrVersionNotFound
}

func (h *ConnectedHandler) getSkillTrustForCaller(w http.ResponseWriter, r *http.Request, tenant string, caller sharing.Caller, id string) {
	svc := h.skillsPlexService()
	if svc == nil {
		Error(w, r, http.StatusServiceUnavailable, "STORE_UNAVAILABLE", "skill registry unavailable")
		return
	}
	sk, err := svc.Get(r.Context(), caller, id, h.skillTierLookup(tenant))
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	verQuery := strings.TrimSpace(r.URL.Query().Get("version"))
	digQuery := strings.TrimSpace(r.URL.Query().Get("digest"))
	if (verQuery == "" || verQuery == "latest") && digQuery == "" {
		var chosenSum trust.Summary
		found := false
		for _, vs := range sk.Versions {
			sum, tErr := h.evaluateSkillTrust(r.Context(), tenant, sk, vs.Digest)
			if tErr != nil {
				writeSkillsPlexError(w, r, tErr)
				return
			}
			if svc.CanReadVersion(caller, sk, vs.Version, vs.Digest, sum.Tier) {
				chosenSum = sum
				found = true
			}
		}
		if !found {
			writeSkillsPlexError(w, r, skillsplex.ErrForbidden)
			return
		}
		JSON(w, http.StatusOK, chosenSum)
		return
	}
	if digQuery != "" && !sharing.ValidDigest(digQuery) {
		writeSkillsPlexError(w, r, fmt.Errorf("%w: invalid sha256 digest", skillsplex.ErrInvalid))
		return
	}
	if strings.HasPrefix(verQuery, "sha256:") {
		if !sharing.ValidDigest(verQuery) {
			writeSkillsPlexError(w, r, fmt.Errorf("%w: invalid sha256 digest", skillsplex.ErrInvalid))
			return
		}
		if digQuery != "" && digQuery != verQuery {
			writeSkillsPlexError(w, r, fmt.Errorf("%w: version %q does not match digest %s", skillsplex.ErrInvalid, verQuery, digQuery))
			return
		}
		digQuery = verQuery
		verQuery = ""
	}
	if verQuery != "" {
		for _, vs := range sk.Versions {
			if vs.Version == verQuery {
				sum, tErr := h.evaluateSkillTrust(r.Context(), tenant, sk, vs.Digest)
				if tErr != nil {
					writeSkillsPlexError(w, r, tErr)
					return
				}
				if !svc.CanReadVersion(caller, sk, vs.Version, vs.Digest, sum.Tier) {
					writeSkillsPlexError(w, r, skillsplex.ErrForbidden)
					return
				}
				if digQuery != "" && vs.Digest != digQuery {
					writeSkillsPlexError(w, r, fmt.Errorf("%w: version %q does not match digest %s", skillsplex.ErrInvalid, verQuery, digQuery))
					return
				}
				JSON(w, http.StatusOK, sum)
				return
			}
		}
		writeSkillsPlexError(w, r, skillsplex.ErrVersionNotFound)
		return
	}
	sum, err := h.evaluateSkillTrust(r.Context(), tenant, sk, digQuery)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	matchedAny := false
	for _, vs := range sk.Versions {
		if vs.Digest == digQuery {
			matchedAny = true
			if svc.CanReadVersion(caller, sk, vs.Version, vs.Digest, sum.Tier) {
				JSON(w, http.StatusOK, sum)
				return
			}
		}
	}
	if matchedAny {
		writeSkillsPlexError(w, r, skillsplex.ErrForbidden)
		return
	}
	writeSkillsPlexError(w, r, skillsplex.ErrVersionNotFound)
}

// GetSharedSkillTrust serves GET /api/v1/skills/{id}/trust.
func (h *ConnectedHandler) GetSharedSkillTrust(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	caller, err := h.sharingCaller(r, tenant)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	h.getSkillTrustForCaller(w, r, tenant, caller, idParam(r))
}

type trustGovernanceRequest struct {
	Version     string `json:"version,omitempty"`
	Digest      string `json:"digest,omitempty"`
	Notes       string `json:"notes,omitempty"`
	Reason      string `json:"reason,omitempty"`
	AllVersions bool   `json:"all_versions,omitempty"`
}

func decodeOptionalGovernanceJSON(r *http.Request, maxBytes int64) (trustGovernanceRequest, error) {
	var req trustGovernanceRequest
	if r.Body == nil || r.Body == http.NoBody {
		return req, nil
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	if err != nil {
		return req, fmt.Errorf("%w: unreadable request body", trust.ErrInvalid)
	}
	if int64(len(data)) > maxBytes {
		return req, errBodyTooLarge
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return req, nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return req, fmt.Errorf("%w: %v", trust.ErrInvalid, err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return req, fmt.Errorf("%w: trailing JSON data", trust.ErrInvalid)
	}
	return req, nil
}

func (h *ConnectedHandler) loadSkillRecordForGovernance(ctx context.Context, tenant, id string) (*skillsplex.Skill, error) {
	if h == nil || h.Store == nil {
		return nil, skillsplex.ErrNotFound
	}
	rec, err := h.Store.Get(ctx, tenant, skillsplex.KindSkill, id)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return nil, skillsplex.ErrNotFound
		}
		return nil, err
	}
	var sk skillsplex.Skill
	if err := json.Unmarshal(rec.Spec, &sk); err != nil || sk.TenantID != tenant || sk.ID != id {
		return nil, skillsplex.ErrInvalid
	}
	sk.Revision = rec.Revision
	return &sk, nil
}

// AttestSharedSkill serves POST /api/v1/skills/{id}/attest (RouteAdmin).
func (h *ConnectedHandler) AttestSharedSkill(w http.ResponseWriter, r *http.Request) {
	if !privilegedOrDevelopment(r, h.Development, models.RoleAdmin) {
		Error(w, r, http.StatusForbidden, "FORBIDDEN", "administrator role required to attest skill versions")
		return
	}
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	caller, err := h.sharingCaller(r, tenant)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	if caller.CallerKind == sharing.CallerAgent {
		Error(w, r, http.StatusForbidden, "FORBIDDEN", "agent callers cannot attest skill versions")
		return
	}
	caller.IsAdmin = true
	req, err := decodeOptionalGovernanceJSON(r, h.maxControlBodyBytes())
	if err != nil {
		if errors.Is(err, errBodyTooLarge) {
			Error(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", err.Error())
			return
		}
		writeSkillsPlexError(w, r, err)
		return
	}
	id := idParam(r)
	sk, err := h.loadSkillRecordForGovernance(r.Context(), tenant, id)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	verParam := req.Version
	if verParam == "" {
		verParam = r.URL.Query().Get("version")
	}
	digParam := req.Digest
	if digParam == "" {
		digParam = r.URL.Query().Get("digest")
	}
	targetDigest, err := resolveSkillTargetDigest(sk, verParam, digParam)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	ts := h.trustService()
	if ts == nil {
		Error(w, r, http.StatusServiceUnavailable, "STORE_UNAVAILABLE", "trust service unavailable")
		return
	}
	att, err := ts.Attest(r.Context(), caller, usageledger.PlaneSkills, sk.ID, targetDigest, req.Notes)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	sum, err := h.evaluateSkillTrust(r.Context(), tenant, sk, targetDigest)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	JSON(w, http.StatusOK, map[string]any{"attestation": att, "trust": sum})
}

// RevokeSharedSkillAttestation serves DELETE /api/v1/skills/{id}/attest (RouteAdmin).
func (h *ConnectedHandler) RevokeSharedSkillAttestation(w http.ResponseWriter, r *http.Request) {
	if !privilegedOrDevelopment(r, h.Development, models.RoleAdmin) {
		Error(w, r, http.StatusForbidden, "FORBIDDEN", "administrator role required to revoke skill attestations")
		return
	}
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	caller, err := h.sharingCaller(r, tenant)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	if caller.CallerKind == sharing.CallerAgent {
		Error(w, r, http.StatusForbidden, "FORBIDDEN", "agent callers cannot revoke skill attestations")
		return
	}
	caller.IsAdmin = true
	req, err := decodeOptionalGovernanceJSON(r, h.maxControlBodyBytes())
	if err != nil {
		if errors.Is(err, errBodyTooLarge) {
			Error(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", err.Error())
			return
		}
		writeSkillsPlexError(w, r, err)
		return
	}
	id := idParam(r)
	sk, err := h.loadSkillRecordForGovernance(r.Context(), tenant, id)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	verParam := req.Version
	if verParam == "" {
		verParam = r.URL.Query().Get("version")
	}
	digParam := req.Digest
	if digParam == "" {
		digParam = r.URL.Query().Get("digest")
	}
	targetDigest, err := resolveSkillTargetDigest(sk, verParam, digParam)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	ts := h.trustService()
	if ts == nil {
		Error(w, r, http.StatusServiceUnavailable, "STORE_UNAVAILABLE", "trust service unavailable")
		return
	}
	if err := ts.RevokeAttestation(r.Context(), caller, usageledger.PlaneSkills, sk.ID, targetDigest); err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	sum, err := h.evaluateSkillTrust(r.Context(), tenant, sk, targetDigest)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	JSON(w, http.StatusOK, map[string]any{"revoked": true, "digest": targetDigest, "trust": sum})
}

// QuarantineSharedSkill serves POST /api/v1/skills/{id}/quarantine (RouteOperator).
func (h *ConnectedHandler) QuarantineSharedSkill(w http.ResponseWriter, r *http.Request) {
	if !privilegedOrDevelopment(r, h.Development, models.RoleAdmin, models.RoleDeployer) {
		Error(w, r, http.StatusForbidden, "FORBIDDEN", "operator role required to quarantine skills")
		return
	}
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	caller, err := h.sharingCaller(r, tenant)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	if caller.CallerKind == sharing.CallerAgent {
		Error(w, r, http.StatusForbidden, "FORBIDDEN", "agent callers cannot quarantine skills")
		return
	}
	opCaller := caller
	opCaller.IsAdmin = true
	req, err := decodeOptionalGovernanceJSON(r, h.maxControlBodyBytes())
	if err != nil {
		if errors.Is(err, errBodyTooLarge) {
			Error(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", err.Error())
			return
		}
		writeSkillsPlexError(w, r, err)
		return
	}
	id := idParam(r)
	sk, err := h.loadSkillRecordForGovernance(r.Context(), tenant, id)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	var targetDigest string
	if !req.AllVersions && r.URL.Query().Get("all_versions") != "true" {
		verParam := req.Version
		if verParam == "" {
			verParam = r.URL.Query().Get("version")
		}
		digParam := req.Digest
		if digParam == "" {
			digParam = r.URL.Query().Get("digest")
		}
		targetDigest, err = resolveSkillTargetDigest(sk, verParam, digParam)
		if err != nil {
			writeSkillsPlexError(w, r, err)
			return
		}
	}
	ts := h.trustService()
	if ts == nil {
		Error(w, r, http.StatusServiceUnavailable, "STORE_UNAVAILABLE", "trust service unavailable")
		return
	}
	reason := req.Reason
	if reason == "" {
		reason = req.Notes
	}
	wasQuarantined := isTrustRecordQuarantined(r.Context(), h.Store, tenant, usageledger.PlaneSkills, sk.ID, targetDigest)
	q, err := ts.Quarantine(r.Context(), opCaller, usageledger.PlaneSkills, sk.ID, targetDigest, reason)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	if q.Active && !wasQuarantined {
		emitTrustQuarantinedAlert(h.alertSink(), tenant, usageledger.PlaneSkills, sk.ID, q.Digest, q.Reason)
	}
	evalDigest := targetDigest
	if evalDigest == "" {
		evalDigest = sk.LatestDigest
	}
	sum, err := h.evaluateSkillTrust(r.Context(), tenant, sk, evalDigest)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	JSON(w, http.StatusOK, map[string]any{"quarantine": q, "trust": sum})
}

// ClearSharedSkillQuarantine serves DELETE /api/v1/skills/{id}/quarantine (RouteOperator).
func (h *ConnectedHandler) ClearSharedSkillQuarantine(w http.ResponseWriter, r *http.Request) {
	if !privilegedOrDevelopment(r, h.Development, models.RoleAdmin, models.RoleDeployer) {
		Error(w, r, http.StatusForbidden, "FORBIDDEN", "operator role required to clear skill quarantine")
		return
	}
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	caller, err := h.sharingCaller(r, tenant)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	if caller.CallerKind == sharing.CallerAgent {
		Error(w, r, http.StatusForbidden, "FORBIDDEN", "agent callers cannot clear skill quarantine")
		return
	}
	opCaller := caller
	opCaller.IsAdmin = true
	req, err := decodeOptionalGovernanceJSON(r, h.maxControlBodyBytes())
	if err != nil {
		if errors.Is(err, errBodyTooLarge) {
			Error(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", err.Error())
			return
		}
		writeSkillsPlexError(w, r, err)
		return
	}
	id := idParam(r)
	sk, err := h.loadSkillRecordForGovernance(r.Context(), tenant, id)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	var targetDigest string
	if !req.AllVersions && r.URL.Query().Get("all_versions") != "true" {
		verParam := req.Version
		if verParam == "" {
			verParam = r.URL.Query().Get("version")
		}
		digParam := req.Digest
		if digParam == "" {
			digParam = r.URL.Query().Get("digest")
		}
		targetDigest, err = resolveSkillTargetDigest(sk, verParam, digParam)
		if err != nil {
			writeSkillsPlexError(w, r, err)
			return
		}
	}
	ts := h.trustService()
	if ts == nil {
		Error(w, r, http.StatusServiceUnavailable, "STORE_UNAVAILABLE", "trust service unavailable")
		return
	}
	reason := req.Reason
	if reason == "" {
		reason = req.Notes
	}
	q, err := ts.ClearQuarantine(r.Context(), opCaller, usageledger.PlaneSkills, sk.ID, targetDigest, reason)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	evalDigest := targetDigest
	if evalDigest == "" {
		evalDigest = sk.LatestDigest
	}
	sum, err := h.evaluateSkillTrust(r.Context(), tenant, sk, evalDigest)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	JSON(w, http.StatusOK, map[string]any{"quarantine": q, "trust": sum})
}

func skillAccessPolicyFacts(sk *skillsplex.Skill, sum trust.Summary) accesspolicy.SkillFacts {
	return accesspolicy.SkillFacts{
		ID:         sk.ID,
		Name:       sk.Name,
		Owner:      sk.Owner.PrincipalID,
		TenantID:   sk.TenantID,
		Visibility: string(sk.Visibility),
		Tags:       accessPolicyMapTags(sk.Tags),
		Trust:      *accessPolicyTrustFacts(sum),
	}
}

func (h *ConnectedHandler) checkSkillTrustAndLocalRules(
	ctx context.Context,
	caller sharing.Caller,
	sk *skillsplex.Skill,
	ver *skillsplex.SkillVersion,
	sum trust.Summary,
	minTier string,
	ap *AccessPoint,
) (allowed bool, ruleID, errClass, message string) {
	if sum.Quarantined || sum.Tier == trust.TierQuarantined {
		reason := sum.QuarantineReason
		if reason == "" {
			reason = "quarantined"
		}
		return false, "quarantine", toolpolicy.ClassDenied, fmt.Sprintf("skill %q version %q (%s) is quarantined: %s", sk.ID, ver.Version, ver.Digest, reason)
	}
	if minTier != "" && !trust.MeetTier(sum.Tier, minTier) {
		return false, "min_skill_trust_tier", toolpolicy.ClassDenied, fmt.Sprintf(
			"skill %q version %q has earned trust tier %q (%d deduplicated uses, %d non-owner principals); at least %q is required",
			sk.ID, ver.Version, sum.Tier, sum.DeduplicatedUses, sum.DistinctNonOwnerPrincipals, minTier,
		)
	}
	if ap != nil && len(ap.SkillRules) > 0 {
		set, err := toolpolicy.CompileCached(ap.SkillRules)
		if err != nil {
			return false, "", toolpolicy.ClassError, "access point skill policy rules could not be evaluated; the request was refused"
		}
		tf := sum.ToolPolicyFacts()
		facts := toolpolicy.Facts{
			ToolName:        sk.ID,
			ToolConnection:  "skillsplex",
			HasArgs:         true,
			Args:            map[string]any{"version": ver.Version, "digest": ver.Digest},
			Caller:          policyCallerFromSharing(caller),
			AccessPointID:   ap.ID,
			AccessPointTags: ap.Labels,
			Time:            h.now(),
			Trust:           &tf,
		}
		dec := set.Evaluate(ctx, facts)
		telemetry.Metrics().RecordToolPolicy(ctx, decisionLabel(dec))
		if !dec.Allowed {
			msg := dec.Message
			if msg == "" {
				msg = fmt.Sprintf("skill %q version %q (tier %q, %d deduplicated uses) denied by access point skill policy", sk.ID, ver.Version, sum.Tier, sum.DeduplicatedUses)
			}
			return false, dec.RuleID, dec.Class, msg
		}
	}
	return true, "", "", ""
}

func (h *ConnectedHandler) checkSkillTrustAndRules(
	ctx context.Context,
	caller sharing.Caller,
	sk *skillsplex.Skill,
	ver *skillsplex.SkillVersion,
	sum trust.Summary,
	minTier string,
	ap *AccessPoint,
) (allowed bool, ruleID, errClass, message string) {
	if ok, ruleID, errClass, msg := h.checkSkillTrustAndLocalRules(ctx, caller, sk, ver, sum, minTier, ap); !ok {
		return false, ruleID, errClass, msg
	}
	if ok, ruleID, errClass, msg := h.evaluateSkillAccessPolicy(ctx, caller.TenantID, caller, skillAccessPolicyFacts(sk, sum), ver.Version, ver.Digest, ap); !ok {
		return false, ruleID, errClass, msg
	}
	return true, "", "", ""
}

func (h *ConnectedHandler) serveManagedSkillBundle(
	w http.ResponseWriter,
	r *http.Request,
	tenant string,
	caller sharing.Caller,
	id string,
	versionParam string,
	digestParam string,
	skillNameFromMetadata bool,
	ap *AccessPoint,
) {
	w, r, _ = ensureDispatchResponseWriter(w, r)
	r = r.WithContext(withStepUpScope(r.Context()))
	svc := h.skillsPlexService()
	if svc == nil {
		Error(w, r, http.StatusServiceUnavailable, "STORE_UNAVAILABLE", "skill registry unavailable")
		return
	}
	selector := strings.TrimSpace(versionParam)
	digestParam = strings.TrimSpace(digestParam)
	if digestParam != "" && !sharing.ValidDigest(digestParam) {
		Error(w, r, http.StatusBadRequest, "INVALID_SKILL", "invalid sha256 digest parameter")
		return
	}
	if selector == "" && digestParam != "" {
		selector = digestParam
	}
	sk, ver, err := svc.GetBundle(r.Context(), caller, id, selector, h.skillTierLookup(tenant))
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	if digestParam != "" && ver.Digest != digestParam {
		Error(w, r, http.StatusForbidden, "DIGEST_MISMATCH", fmt.Sprintf("skill %q version %q has digest %s, expected %s", sk.ID, ver.Version, ver.Digest, digestParam))
		return
	}
	if ap == nil {
		isOperator := caller.IsAdmin || (caller.CallerKind != sharing.CallerAgent && privilegedOrDevelopment(r, h.Development, models.RoleAdmin, models.RoleDeployer))
		if !isOperator && !isResourceOwnerCaller(caller, sk.Owner) {
			Error(w, r, http.StatusForbidden, "ACCESS_POINT_REQUIRED", "non-owner skill bundle pulls must go through an access point (/ap/{apid}/skills/{id}/bundle or ?access_point=<id>)")
			return
		}
	}

	sum, err := h.evaluateSkillTrust(r.Context(), tenant, sk, ver.Digest)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}

	var minTier string
	if ap != nil {
		minTier = ap.MinSkillTrustTier
	}
	allowed, _, errClass, denyMsg := h.checkSkillTrustAndLocalRules(r.Context(), caller, sk, ver, sum, minTier, ap)
	if !allowed {
		status, code := trustOrAccessPolicyHTTPError(errClass)
		Error(w, r, status, code, denyMsg)
		return
	}
	approvedID, _, polErr := h.evaluateSkillAccessPolicyWithStepUp(r.Context(), r, tenant, caller, skillAccessPolicyFacts(sk, sum), ver.Version, ver.Digest, "skills/bundle", ap, nil)
	if polErr != nil {
		writeQuotaFailure(w, r, polErr)
		return
	}

	if ap != nil && ap.QoS != nil && h.Quota == nil {
		Error(w, r, http.StatusServiceUnavailable, "QUOTA_UNAVAILABLE", "access point QoS requires quota enforcement, which is not configured")
		return
	}

	r, reqID := ensureRequestID(r)
	recordedSkillName := sk.ID
	if skillNameFromMetadata && sk.Name != "" {
		recordedSkillName = sk.Name
	}

	attemptID, quotaErr := h.recordManagedSkillBundleUsage(r, tenant, caller, sk, ver, minTier, ap, approvedID, recordedSkillName)
	h.flushLedger()
	if quotaErr != nil {
		writeQuotaFailure(w, r, quotaErr)
		return
	}
	if attemptID != "" {
		w.Header().Set(execution.AttemptHeader, attemptID)
	}
	updatedSum, evalErr := h.evaluateSkillTrust(r.Context(), tenant, sk, ver.Digest)
	if evalErr != nil {
		updatedSum = sum
	}
	JSON(w, http.StatusOK, SharedSkillBundleResponse{
		ID:          sk.ID,
		Name:        sk.Name,
		Description: sk.Description,
		Version:     ver.Version,
		Digest:      ver.Digest,
		Visibility:  sk.Visibility,
		Owner:       sk.Owner,
		Provenance:  sk.Provenance,
		Trust:       updatedSum,
		RequestID:   reqID,
		Files:       ver.Files,
	})
}

func (h *ConnectedHandler) recordManagedSkillBundleUsage(
	r *http.Request,
	tenant string,
	caller sharing.Caller,
	sk *skillsplex.Skill,
	ver *skillsplex.SkillVersion,
	minTier string,
	ap *AccessPoint,
	approvedID, recordedSkillName string,
) (attemptID string, quotaErr error) {
	sink := newBufferedResponseWriter()
	bw, _, usage := h.beginUsage(sink, r, tenant, usageledger.PlaneSkills, sk.ID)
	defer usage.finish()
	usage.set(func(rec *usageledger.Record) {
		rec.Provider = "aiplex-skills"
		rec.Operation = "skills/bundle"
		rec.SkillName = recordedSkillName
		rec.ResourceVersion = ver.Version
		rec.ResourceDigest = ver.Digest
		if rec.CallerKind == "" {
			rec.CallerKind = caller.CallerKind
		}
		if rec.PrincipalID == "" {
			rec.PrincipalID = caller.PrincipalID
		}
	})
	if approvedID != "" {
		usage.setApprovalID(approvedID)
	}
	if h.Quota == nil {
		usage.uncosted()
		bw.WriteHeader(http.StatusOK)
		return "", nil
	}
	rawLease, prepErr := h.prepareSkillQuotaLease(r.Context(), r, tenant, caller, nil, sk, ver, minTier, ap, "")
	if prepErr != nil {
		usage.noteError(prepErr)
		bw.WriteHeader(quotaErrorStatus(prepErr))
		return "", prepErr
	}
	attemptID, quotaErr = settleSkillQuotaLease(r.Context(), usage, rawLease, sk, ver)
	if quotaErr != nil {
		bw.WriteHeader(quotaErrorStatus(quotaErr))
		return "", quotaErr
	}
	bw.WriteHeader(http.StatusOK)
	return attemptID, nil
}

func quotaErrorStatus(err error) int {
	var failure *execution.StatusError
	if errors.As(err, &failure) && failure.Status >= 400 {
		return failure.Status
	}
	return http.StatusServiceUnavailable
}

func writeQuotaFailure(w http.ResponseWriter, r *http.Request, err error) {
	var failure *execution.StatusError
	if errors.As(err, &failure) {
		for k, v := range failure.Headers {
			if strings.TrimSpace(k) != "" && v != "" {
				w.Header().Set(k, v)
			}
		}
		if failure.RetryAfter > 0 {
			seconds := failure.RetryAfter / time.Second
			if failure.RetryAfter%time.Second != 0 {
				seconds++
			}
			w.Header().Set("Retry-After", strconv.FormatInt(int64(seconds), 10))
		}
		Error(w, r, failure.Status, failure.Code, failure.Message)
		return
	}
	Error(w, r, http.StatusServiceUnavailable, "QUOTA_UNAVAILABLE", "quota admission unavailable")
}

func deriveChildIdempotencyKey(parentKey, suffix string) string {
	if parentKey == "" || suffix == "" {
		return parentKey
	}
	combined := parentKey + ":" + suffix
	if len(combined) <= 256 && quotaText(combined, true) {
		return combined
	}
	if digest, err := quotaDigest([]string{parentKey, suffix}); err == nil && digest != "" {
		return "derived-" + digest
	}
	return parentKey
}

func namespaceChildIdempotencyHeader(h http.Header, suffix string) {
	if h == nil || suffix == "" {
		return
	}
	values := h.Values("Idempotency-Key")
	if len(values) == 1 && values[0] != "" {
		h.Set("Idempotency-Key", deriveChildIdempotencyKey(values[0], suffix))
	}
}

func (h *ConnectedHandler) prepareSkillQuotaLease(
	ctx context.Context,
	r *http.Request,
	tenant string,
	caller sharing.Caller,
	ownerCaller *sharing.Caller,
	sk *skillsplex.Skill,
	ver *skillsplex.SkillVersion,
	minTier string,
	ap *AccessPoint,
	idempotencySuffix string,
) (execution.Lease, error) {
	return h.prepareSkillQuotaLeaseForOperation(ctx, r, tenant, caller, ownerCaller, sk, ver, minTier, ap, idempotencySuffix, "skills/bundle")
}

func (h *ConnectedHandler) prepareSkillQuotaLeaseForOperation(
	ctx context.Context,
	r *http.Request,
	tenant string,
	caller sharing.Caller,
	ownerCaller *sharing.Caller,
	sk *skillsplex.Skill,
	ver *skillsplex.SkillVersion,
	minTier string,
	ap *AccessPoint,
	idempotencySuffix string,
	operationID string,
) (execution.Lease, error) {
	if h.Quota == nil {
		return nil, nil
	}
	if strings.TrimSpace(operationID) == "" {
		operationID = "skills/bundle"
	}
	trustedCtx, err := h.trusted(r, sk.ID)
	if err != nil {
		return nil, quotaStatus(http.StatusUnauthorized, "QUOTA_IDENTITY_REQUIRED", "verified quota identity required")
	}
	headers := http.Header{}
	for _, key := range []string{"Idempotency-Key", "X-Aiplex-Funding-Account", "X-Aiplex-Operation-Id"} {
		if values := r.Header.Values(key); len(values) > 0 {
			copied := append([]string(nil), values...)
			if key == "Idempotency-Key" && idempotencySuffix != "" && len(copied) == 1 && copied[0] != "" {
				copied[0] = deriveChildIdempotencyKey(copied[0], idempotencySuffix)
			}
			headers[key] = copied
		}
	}
	configSnap := struct {
		SkillID  string `json:"skill_id"`
		Revision uint64 `json:"revision"`
		Version  string `json:"version"`
		Digest   string `json:"digest"`
	}{sk.ID, sk.Revision, ver.Version, ver.Digest}
	svc := h.skillsPlexService()
	reauthorize := func(callCtx context.Context) error {
		if svc == nil {
			return quotaStatus(http.StatusServiceUnavailable, "QUOTA_SKILL_UNAVAILABLE", "skill registry unavailable")
		}
		tierFn := h.skillTierLookup(tenant)
		if ownerCaller != nil {
			if _, _, oErr := svc.GetBundle(callCtx, *ownerCaller, sk.ID, ver.Version, tierFn); oErr != nil {
				return quotaStatus(http.StatusForbidden, "QUOTA_SKILL_GRANT_REVOKED", "shared agent owner skill access revoked")
			}
		}
		freshSk, freshVer, gErr := svc.GetBundle(callCtx, caller, sk.ID, ver.Version, tierFn)
		if gErr != nil || freshVer.Digest != ver.Digest {
			return quotaStatus(http.StatusForbidden, "QUOTA_SKILL_GRANT_REVOKED", "current skill access required")
		}
		freshSum, tErr := h.evaluateSkillTrust(callCtx, tenant, freshSk, freshVer.Digest)
		if tErr != nil {
			return quotaStatus(http.StatusServiceUnavailable, "QUOTA_SKILL_UNAVAILABLE", "skill trust evaluation unavailable")
		}
		stillAllowed, _, _, _ := h.checkSkillTrustAndLocalRules(callCtx, caller, freshSk, freshVer, freshSum, minTier, ap)
		if !stillAllowed {
			return quotaStatus(http.StatusForbidden, "QUOTA_SKILL_POLICY_DENIED", "skill trust or policy check denied dispatch")
		}
		if _, _, polErr := h.evaluateSkillAccessPolicyWithStepUp(callCtx, r, tenant, caller, skillAccessPolicyFacts(freshSk, freshSum), freshVer.Version, freshVer.Digest, operationID, ap, nil); polErr != nil {
			return polErr
		}
		return nil
	}
	ctx = withAlertSink(ctx, h.alertSink())
	return h.Quota.Prepare(ctx, r, QuotaInvocation{
		Context:       trustedCtx,
		Plane:         usageledger.PlaneSkills,
		ResourceID:    sk.ID,
		OperationID:   operationID,
		Target:        quotaplex.Target{Provider: "aiplex-skills"},
		Method:        r.Method,
		Path:          r.URL.Path,
		RawQuery:      r.URL.RawQuery,
		Body:          []byte(ver.Digest),
		Headers:       headers,
		Configuration: configSnap,
		Reauthorize:   reauthorize,
	})
}

func beginSkillQuotaLease(
	ctx context.Context,
	usage *usageCapture,
	rawLease execution.Lease,
) (execution.Lease, string, error) {
	var attemptID string
	if receipt, ok := rawLease.(execution.Receipt); ok {
		attemptID = receipt.AttemptID()
	}
	lease := rawLease
	if usage != nil {
		lease = usage.wrapLease(rawLease)
	}
	if dispErr := lease.BeforeDispatch(ctx); dispErr != nil {
		_ = finishLease(ctx, usageledger.PlaneSkills, lease, execution.Result{Err: dispErr, NotSent: true})
		return nil, attemptID, dispErr
	}
	return lease, attemptID, nil
}

func finishSkillQuotaLease(
	ctx context.Context,
	lease execution.Lease,
	sk *skillsplex.Skill,
	ver *skillsplex.SkillVersion,
) error {
	if lease == nil {
		return nil
	}
	if obsErr := lease.Observe(ctx, execution.Observation{
		Source:     "upstream",
		ResourceID: sk.ID + "@" + ver.Version,
		Counters:   map[string]int64{"requests": 1},
		Cumulative: true,
		Terminal:   true,
	}); obsErr != nil {
		_ = finishLease(ctx, usageledger.PlaneSkills, lease, execution.Result{Err: obsErr})
		return obsErr
	}
	return finishLease(ctx, usageledger.PlaneSkills, lease, execution.Result{
		StatusCode:       http.StatusOK,
		ResponseComplete: true,
		Terminal:         true,
	})
}

func settleSkillQuotaLease(
	ctx context.Context,
	usage *usageCapture,
	rawLease execution.Lease,
	sk *skillsplex.Skill,
	ver *skillsplex.SkillVersion,
) (string, error) {
	lease, attemptID, dispErr := beginSkillQuotaLease(ctx, usage, rawLease)
	if dispErr != nil {
		return attemptID, dispErr
	}
	if finErr := finishSkillQuotaLease(ctx, lease, sk, ver); finErr != nil {
		return attemptID, finErr
	}
	return attemptID, nil
}

// GetSharedSkillBundle serves GET /api/v1/skills/{id}/versions/{version}.
func (h *ConnectedHandler) GetSharedSkillBundle(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	var targetAP *AccessPoint
	if apID := strings.TrimSpace(r.URL.Query().Get("access_point")); apID != "" {
		resolvedAP, call, status, code, msg, okAP := h.resolveExplicitAccessPoint(r, tenant, apID)
		if !okAP {
			Error(w, r, status, code, msg)
			return
		}
		r = r.WithContext(withAccessPointCall(r.Context(), call))
		targetAP = &resolvedAP
	}
	caller, err := h.sharingCaller(r, tenant)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return
	}
	verParam := chi.URLParam(r, "version")
	if verParam == "" {
		verParam = r.PathValue("version")
	}
	h.serveManagedSkillBundle(w, r, tenant, caller, idParam(r), verParam, r.URL.Query().Get("digest"), false, targetAP)
}

func (h *ConnectedHandler) accessPointSkillGate(w http.ResponseWriter, r *http.Request) (string, AccessPoint, *accessPointCall, sharing.Caller, bool) {
	fail := func(w http.ResponseWriter, r *http.Request, status int, code, message string) {
		Error(w, r, status, code, message)
	}
	tenant, ap, call, ok := h.accessPointGate(w, r, fail)
	if !ok {
		return "", AccessPoint{}, nil, sharing.Caller{}, false
	}
	r = r.WithContext(withAccessPointCall(r.Context(), call))
	if !h.moduleEnabled("skillsplex") {
		Error(w, r, http.StatusNotFound, "MODULE_DISABLED", "skill endpoints are disabled")
		return "", AccessPoint{}, nil, sharing.Caller{}, false
	}
	caller, err := h.sharingCaller(r, tenant)
	if err != nil {
		writeSkillsPlexError(w, r, err)
		return "", AccessPoint{}, nil, sharing.Caller{}, false
	}
	return tenant, ap, call, caller, true
}

// AccessPointCreateSkill serves POST /ap/{apid}/skills.
func (h *ConnectedHandler) AccessPointCreateSkill(w http.ResponseWriter, r *http.Request) {
	tenant, _, call, caller, ok := h.accessPointSkillGate(w, r)
	if !ok {
		return
	}
	r = r.WithContext(withAccessPointCall(r.Context(), call))
	h.createSharedSkillForCaller(w, r, tenant, caller)
}

// AccessPointGetSkill serves GET /ap/{apid}/skills/{id}.
func (h *ConnectedHandler) AccessPointGetSkill(w http.ResponseWriter, r *http.Request) {
	tenant, _, call, caller, ok := h.accessPointSkillGate(w, r)
	if !ok {
		return
	}
	r = r.WithContext(withAccessPointCall(r.Context(), call))
	h.getSharedSkillForCaller(w, r, tenant, caller, idParam(r))
}

// AccessPointPublishSkillVersion serves POST /ap/{apid}/skills/{id}/versions.
func (h *ConnectedHandler) AccessPointPublishSkillVersion(w http.ResponseWriter, r *http.Request) {
	tenant, _, call, caller, ok := h.accessPointSkillGate(w, r)
	if !ok {
		return
	}
	r = r.WithContext(withAccessPointCall(r.Context(), call))
	h.publishSkillVersionForCaller(w, r, tenant, caller, idParam(r))
}

// AccessPointUpdateSkillShares serves PUT /ap/{apid}/skills/{id}/shares.
func (h *ConnectedHandler) AccessPointUpdateSkillShares(w http.ResponseWriter, r *http.Request) {
	tenant, _, call, caller, ok := h.accessPointSkillGate(w, r)
	if !ok {
		return
	}
	r = r.WithContext(withAccessPointCall(r.Context(), call))
	h.updateSkillSharesForCaller(w, r, tenant, caller, idParam(r))
}

// AccessPointForkSkill serves POST /ap/{apid}/skills/{id}/fork.
func (h *ConnectedHandler) AccessPointForkSkill(w http.ResponseWriter, r *http.Request) {
	tenant, _, call, caller, ok := h.accessPointSkillGate(w, r)
	if !ok {
		return
	}
	r = r.WithContext(withAccessPointCall(r.Context(), call))
	h.forkSkillForCaller(w, r, tenant, caller, idParam(r))
}

// AccessPointGetSkillTrust serves GET /ap/{apid}/skills/{id}/trust.
func (h *ConnectedHandler) AccessPointGetSkillTrust(w http.ResponseWriter, r *http.Request) {
	tenant, _, call, caller, ok := h.accessPointSkillGate(w, r)
	if !ok {
		return
	}
	r = r.WithContext(withAccessPointCall(r.Context(), call))
	h.getSkillTrustForCaller(w, r, tenant, caller, idParam(r))
}

// AccessPointGetSkillBundle serves GET /ap/{apid}/skills/{id}/bundle.
func (h *ConnectedHandler) AccessPointGetSkillBundle(w http.ResponseWriter, r *http.Request) {
	tenant, ap, call, caller, ok := h.accessPointSkillGate(w, r)
	if !ok {
		return
	}
	r = r.WithContext(withAccessPointCall(r.Context(), call))
	h.serveManagedSkillBundle(
		w,
		r,
		tenant,
		caller,
		idParam(r),
		r.URL.Query().Get("version"),
		r.URL.Query().Get("digest"),
		true,
		&ap,
	)
}
