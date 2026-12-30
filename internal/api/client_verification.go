package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// clientVerificationWindow is how old a ledger record may be and still prove
// that a client registration is connected.
const clientVerificationWindow = 15 * time.Minute

// clientVerificationSkew allows for clock skew between replicas. Ledger records
// are stamped by the server; a record finished more than this after now is
// treated as not proving the request.
const clientVerificationSkew = time.Minute

// judgeClientExchange decides from ledger records whether one request with a
// token for clientID reached accessPoint and succeeded. It rechecks tenant,
// request id, source and plane on every record and ignores others. A false
// found means there is nothing to judge, so the caller must store nothing.
// The ledger's client id is not limited to registered clients, so it is
// compared with clientID here.
func judgeClientExchange(tenant, clientID, accessPoint, requestID string, now time.Time, records []usageledger.Record) (status, reason string, found bool) {
	// An empty argument would match records that lack the same value.
	if tenant == "" || clientID == "" || accessPoint == "" || requestID == "" {
		return "", "request_not_found", false
	}
	cutoff := now.Add(-clientVerificationWindow)
	latest := now.Add(clientVerificationSkew)
	var matched, rightClient, rightAccessPoint bool
	for i := range records {
		r := &records[i]
		if r.TenantID != tenant || r.RequestID != requestID ||
			r.Source != usageledger.SourceManaged || r.Plane != usageledger.PlaneLLM {
			continue
		}
		matched = true
		if r.FinishedAt.Before(cutoff) || r.FinishedAt.After(latest) {
			continue
		}
		found = true
		if r.ClientID != clientID {
			continue
		}
		rightClient = true
		if r.AccessPointID != accessPoint {
			continue
		}
		rightAccessPoint = true
		// All three conditions hold on this one record.
		if r.Status == usageledger.StatusOK {
			return clientplex.VerificationVerified, "", true
		}
	}
	switch {
	case !matched:
		return "", "request_not_found", false
	case !found:
		return "", "request_too_old", false
	case !rightClient:
		return clientplex.VerificationFailed, "wrong_client", true
	case !rightAccessPoint:
		return clientplex.VerificationFailed, "wrong_access_point", true
	}
	return clientplex.VerificationFailed, "request_not_successful", true
}

type clientVerificationRequest struct {
	RequestID            string `json:"request_id"`
	RegistrationRevision uint64 `json:"registration_revision"`
}

// clientVerificationTarget is the saved state one verification is judged
// against.
type clientVerificationTarget struct {
	clientID            string
	accessPoint         string
	registrationRev     uint64
	accessPointRevision uint64
}

// Verify judges one earlier request from the tenant's own usage ledger and
// stores the result for the registration. The caller only names the request;
// nothing else it says is trusted. A failed result answers 200 and replaces an
// earlier success. When nothing can be judged, nothing is stored.
// POST /api/v1/clients/registrations/{id}/verification
func (h *ClientHandler) Verify(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenantID(w, r)
	if !ok {
		return
	}
	var req clientVerificationRequest
	if e := clientReadJSON(r, &req); e != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", e.Error())
		return
	}
	if h.ledger == nil {
		verificationUnavailable(w, r, "usage ledger is not available")
		return
	}
	if !requestIDPattern.MatchString(req.RequestID) {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", "request_id is not a valid request id")
		return
	}
	if req.RegistrationRevision == 0 {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", "registration_revision is required")
		return
	}
	target, ok := h.verificationTarget(w, r, tenant, req.RegistrationRevision)
	if !ok {
		return
	}
	page, e := h.ledger.List(r.Context(), tenant, usageledger.Query{
		Filter: usageledger.Filter{RequestID: req.RequestID},
		Limit:  50,
	})
	if e != nil {
		verificationUnavailable(w, r, "usage ledger is not available")
		return
	}
	clock := h.now
	if clock == nil {
		clock = time.Now
	}
	now := clock().UTC()
	status, reason, found := judgeClientExchange(tenant, target.clientID, target.accessPoint, req.RequestID, now, page.Records)
	switch {
	case !found && reason == "request_too_old":
		Error(w, r, http.StatusConflict, "VERIFICATION_REQUEST_TOO_OLD", "the request finished more than 15 minutes ago, or is dated after this check; send a new one")
		return
	// An incomplete page may hide a successful record, so it cannot record a failure.
	case !found || (page.NextCursor != "" && status != clientplex.VerificationVerified):
		Error(w, r, http.StatusConflict, "VERIFICATION_REQUEST_NOT_FOUND", "no usage record can be judged for this request id")
		return
	}
	result := clientplex.Verification{
		Status:               status,
		Reason:               reason,
		CheckedAt:            now,
		RequestID:            req.RequestID,
		RegistrationRevision: target.registrationRev,
		AccessPointID:        target.accessPoint,
		AccessPointRevision:  target.accessPointRevision,
	}
	if e := h.storeVerification(r.Context(), tenant, target.clientID, result); e != nil {
		if errors.Is(e, resources.ErrConflict) {
			Error(w, r, http.StatusConflict, "REVISION_CONFLICT", "client verification changed; verify again")
			return
		}
		verificationUnavailable(w, r, "client verification store is not available")
		return
	}
	JSON(w, http.StatusOK, result)
}

// verificationTarget loads the registration and its access point in the tenant.
// It writes the refusal itself and returns false when they cannot be verified.
func (h *ClientHandler) verificationTarget(w http.ResponseWriter, r *http.Request, tenant string, revision uint64) (clientVerificationTarget, bool) {
	var none clientVerificationTarget
	unsupported := func(message string) (clientVerificationTarget, bool) {
		Error(w, r, http.StatusConflict, "VERIFICATION_UNSUPPORTED", message)
		return none, false
	}
	id := r.PathValue("id")
	record, e := h.store.Get(r.Context(), tenant, clientplex.Kind, id)
	if e != nil {
		h.failure(w, r, e)
		return none, false
	}
	var reg clientplex.Registration
	if e := json.Unmarshal(record.Spec, &reg); e != nil || reg.ID != id || record.TenantID != tenant {
		return unsupported("saved client registration cannot be verified")
	}
	if revision != record.Revision {
		Error(w, r, http.StatusConflict, "REVISION_CONFLICT", "client registration changed; read the current revision")
		return none, false
	}
	if (reg.Mode != "gateway" && reg.Mode != "gateway-bridge") || reg.DestinationRef == "" {
		return unsupported("only gateway registrations with an access point can be verified")
	}
	accessPoint, e := h.store.Get(r.Context(), tenant, AccessPointKind, reg.DestinationRef)
	if errors.Is(e, resources.ErrNotFound) {
		return unsupported("destination_ref is not an access point")
	}
	if e != nil {
		verificationUnavailable(w, r, "access point store is not available")
		return none, false
	}
	return clientVerificationTarget{
		clientID:            record.ID,
		accessPoint:         reg.DestinationRef,
		registrationRev:     record.Revision,
		accessPointRevision: accessPoint.Revision,
	}, true
}

// storeVerification replaces the registration's verification record. A write
// that raced another one returns resources.ErrConflict.
func (h *ClientHandler) storeVerification(ctx context.Context, tenant, id string, v clientplex.Verification) error {
	existing, e := h.store.Get(ctx, tenant, clientplex.VerificationKind, id)
	if e != nil && !errors.Is(e, resources.ErrNotFound) {
		return e
	}
	// A missing record has revision zero, which creates it.
	var expected uint64
	if e == nil {
		expected = existing.Revision
	}
	spec, e := json.Marshal(v)
	if e != nil {
		return e
	}
	_, e = h.store.Put(ctx, resources.Record{TenantID: tenant, Kind: clientplex.VerificationKind, ID: id, Spec: spec}, expected)
	return e
}

// stampVerification applies the stored verification to a plan of the saved
// registration. ApplyVerification upgrades the plan only while the registration
// and access point revisions still match. A store error leaves the plan
// configured-unverified.
func (h *ClientHandler) stampVerification(ctx context.Context, tenant string, record resources.Record, reg clientplex.Registration, plan *clientplex.Plan) {
	saved, e := h.store.Get(ctx, tenant, clientplex.VerificationKind, record.ID)
	if errors.Is(e, resources.ErrNotFound) {
		return
	}
	var v clientplex.Verification
	if e == nil {
		e = json.Unmarshal(saved.Spec, &v)
	}
	if e != nil {
		plan.Warnings = append(plan.Warnings, "verification status unavailable")
		return
	}
	// Revision zero never matches, so an access point that is gone, unreadable
	// or no longer the destination cannot keep the plan verified.
	var accessPointRevision uint64
	if reg.DestinationRef != "" && v.AccessPointID == reg.DestinationRef {
		if accessPoint, e := h.store.Get(ctx, tenant, AccessPointKind, reg.DestinationRef); e == nil {
			accessPointRevision = accessPoint.Revision
		}
	}
	plan.ApplyVerification(v, record.Revision, accessPointRevision)
}

func verificationUnavailable(w http.ResponseWriter, r *http.Request, message string) {
	Error(w, r, http.StatusServiceUnavailable, "VERIFICATION_UNAVAILABLE", message)
}
