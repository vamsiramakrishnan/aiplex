package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	mrand "math/rand/v2"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/agentfederation"
	"github.com/vamsiramakrishnan/aiplex/pkg/fleet"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

const (
	fleetMaxBody      = 64 << 10
	fleetPageSize     = 1000
	fleetMaxScanLimit = 50000
	fleetIngestTries  = 8
	fleetLedgerLimit  = 50
	fleetDevelopmentP = "development"
)

// fleetScanLimit bounds the records a status or decision walk reads per kind.
// A walk that reaches it fails closed. It is a variable only so a test can
// lower it.
var fleetScanLimit = fleetMaxScanLimit

// MountFleet mounts /api/v1/fleet: rings, rollouts, enrolled devices, device
// and developer receipts, and rollout decisions. Operators read; admins write
// and decide; any verified caller may post a receipt, and the handler checks
// the receipt's origin against the caller's credential.
func (h *ConnectedHandler) MountFleet(r chi.Router) {
	r.Route("/fleet", func(r chi.Router) {
		r.Get("/rings", h.fleetList(fleet.KindRing))
		r.Get("/rings/{id}", h.fleetGet(fleet.KindRing))
		r.Put("/rings/{id}", h.fleetRingPut)
		r.Delete("/rings/{id}", h.fleetRingDelete)

		r.Get("/rollouts", h.fleetList(fleet.KindRollout))
		r.Get("/rollouts/{id}", h.fleetGet(fleet.KindRollout))
		r.Put("/rollouts/{id}", h.fleetRolloutPut)
		r.Delete("/rollouts/{id}", h.fleetRolloutDelete)
		r.Get("/rollouts/{id}/status", h.fleetRolloutStatus)
		r.Post("/rollouts/{id}/decisions", h.fleetDecide)

		r.Get("/devices", h.fleetList(fleet.KindDevice))
		r.Post("/devices", h.fleetDeviceEnroll)
		r.Get("/devices/{id}", h.fleetDeviceGet)
		r.Put("/devices/{id}", h.fleetDevicePut)
		r.Delete("/devices/{id}", h.fleetDeviceDelete)

		r.Post("/receipts", h.fleetReceipt)
	})
}

func (h *ConnectedHandler) fleetNow() time.Time {
	if h.fleetClock != nil {
		return h.fleetClock().UTC()
	}
	return time.Now().UTC()
}

func (h *ConnectedHandler) fleetRand() io.Reader {
	if h.fleetRandom != nil {
		return h.fleetRandom
	}
	return rand.Reader
}

// fleetErr writes an error with optional details. It never echoes a request
// body, token or presence code: callers pass fixed messages or field errors.
func fleetErr(w http.ResponseWriter, r *http.Request, status int, code, message string, details map[string]any) {
	JSON(w, status, models.APIError{Code: code, Message: message, Details: details, RequestID: GetRequestID(r.Context()), TraceID: telemetry.TraceID(r.Context())})
}

// fleetFieldErr writes a validation failure with code, naming the field when
// the error carries one. Errors that are not field errors get a fixed message
// so a malformed body is never echoed.
func fleetFieldErr(w http.ResponseWriter, r *http.Request, code string, err error) {
	var fe *fleet.FieldError
	if errors.As(err, &fe) {
		fleetErr(w, r, http.StatusBadRequest, code, err.Error(), map[string]any{"field": fe.Field})
		return
	}
	fleetErr(w, r, http.StatusBadRequest, code, "the request body is not valid for this resource", nil)
}

func fleetStoreErr(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, resources.ErrNotFound):
		Error(w, r, http.StatusNotFound, "NOT_FOUND", "resource not found")
	case errors.Is(err, resources.ErrConflict):
		Error(w, r, http.StatusConflict, "REVISION_CONFLICT", "resource revision changed")
	default:
		Error(w, r, http.StatusServiceUnavailable, "FLEET_UNAVAILABLE", "fleet resources are unavailable")
	}
}

func (h *ConnectedHandler) fleetRequireOperator(w http.ResponseWriter, r *http.Request) bool {
	if h.isOperator(r) {
		return true
	}
	if GetWIFAccess(r.Context()) == nil {
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified role context required")
		return false
	}
	Error(w, r, http.StatusForbidden, "FORBIDDEN", "fleet reads require the admin or deployer role")
	return false
}

func (h *ConnectedHandler) fleetRequireAdmin(w http.ResponseWriter, r *http.Request) bool {
	if h.isAdmin(r) {
		return true
	}
	if GetWIFAccess(r.Context()) == nil {
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified role context required")
		return false
	}
	Error(w, r, http.StatusForbidden, "FORBIDDEN", "fleet changes require the admin role")
	return false
}

func fleetReadBody(r *http.Request) ([]byte, bool) {
	payload, err := io.ReadAll(io.LimitReader(r.Body, fleetMaxBody+1))
	if err != nil || len(payload) > fleetMaxBody {
		return nil, false
	}
	return payload, true
}

// fleetRequiredRevision parses If-Match and requires a revision above zero.
func fleetRequiredRevision(w http.ResponseWriter, r *http.Request) (uint64, bool) {
	expected, err := revision(r)
	if err != nil || expected == 0 {
		Error(w, r, http.StatusPreconditionRequired, "REVISION_REQUIRED", "If-Match revision required")
		return 0, false
	}
	return expected, true
}

func fleetETag(w http.ResponseWriter, rev uint64) { w.Header().Set("ETag", fmt.Sprintf("\"%d\"", rev)) }

func (h *ConnectedHandler) fleetPrincipal(r *http.Request) (principal, actor string) {
	if id := GetWIFIdentity(r.Context()); id != nil && id.PrincipalID != "" {
		return id.PrincipalID, id.ActorID
	}
	if h.Development {
		return fleetDevelopmentP, ""
	}
	return "", ""
}

// ---- generic reads --------------------------------------------------------

func (h *ConnectedHandler) fleetList(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !h.fleetRequireOperator(w, r) {
			return
		}
		tenant, ok := h.tenant(w, r)
		if !ok {
			return
		}
		if h.resourcePage(w, r, tenant, kind) {
			return
		}
		records, err := h.Store.List(r.Context(), tenant, kind)
		if err != nil {
			fleetStoreErr(w, r, err)
			return
		}
		if records == nil {
			records = []resources.Record{}
		}
		JSON(w, http.StatusOK, records)
	}
}

func (h *ConnectedHandler) fleetGet(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !h.fleetRequireOperator(w, r) {
			return
		}
		tenant, ok := h.tenant(w, r)
		if !ok {
			return
		}
		rec, err := h.Store.Get(r.Context(), tenant, kind, idParam(r))
		if err != nil {
			fleetStoreErr(w, r, err)
			return
		}
		fleetETag(w, rec.Revision)
		JSON(w, http.StatusOK, rec)
	}
}

// fleetWalk visits every record of a kind in pages, scanning at most
// fleetMaxScan. It reports whether the walk stopped before the end.
func (h *ConnectedHandler) fleetWalk(ctx context.Context, tenant, kind string, visit func(resources.Record)) (truncated bool, err error) {
	cursor, scanned := "", 0
	for {
		page, err := resources.ListPage(ctx, h.Store, tenant, kind, resources.Query{Limit: fleetPageSize, Cursor: cursor})
		if err != nil {
			return false, err
		}
		for _, rec := range page.Records {
			if scanned >= fleetScanLimit {
				return true, nil
			}
			scanned++
			visit(rec)
		}
		if page.NextCursor == "" {
			return false, nil
		}
		if scanned >= fleetScanLimit || page.NextCursor == cursor {
			return true, nil
		}
		cursor = page.NextCursor
	}
}

func fleetDecodeRollout(rec resources.Record) (fleet.Rollout, error) {
	var ro fleet.Rollout
	if err := json.Unmarshal(rec.Spec, &ro); err != nil || ro.ID != rec.ID {
		return fleet.Rollout{}, errors.New("stored rollout is invalid")
	}
	return ro, nil
}

func fleetDecodeDevice(rec resources.Record) (fleet.Device, error) {
	var d fleet.Device
	if err := json.Unmarshal(rec.Spec, &d); err != nil || d.ID != rec.ID {
		return fleet.Device{}, errors.New("stored device is invalid")
	}
	return d, nil
}

func fleetDecodeEvidence(rec resources.Record) (fleet.Evidence, error) {
	var ev fleet.Evidence
	if err := json.Unmarshal(rec.Spec, &ev); err != nil {
		return fleet.Evidence{}, errors.New("stored evidence is invalid")
	}
	if ev.DeviceID == "" {
		ev.DeviceID = rec.ID
	}
	return ev, nil
}

func (h *ConnectedHandler) fleetRingExists(ctx context.Context, tenant, id string) (bool, error) {
	_, err := h.Store.Get(ctx, tenant, fleet.KindRing, id)
	if errors.Is(err, resources.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// ---- rings ----------------------------------------------------------------

func (h *ConnectedHandler) fleetRingPut(w http.ResponseWriter, r *http.Request) {
	if !h.fleetRequireAdmin(w, r) {
		return
	}
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	expected, err := revision(r)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REVISION", "If-Match must be a revision")
		return
	}
	payload, ok := fleetReadBody(r)
	if !ok {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "bounded JSON required")
		return
	}
	ring, err := fleet.DecodeRing(idParam(r), payload)
	if err != nil {
		fleetFieldErr(w, r, "INVALID_SPEC", err)
		return
	}
	spec, _ := json.Marshal(ring)
	rec, err := h.Store.Put(r.Context(), resources.Record{TenantID: tenant, Kind: fleet.KindRing, ID: ring.ID, Spec: spec}, expected)
	if err != nil {
		fleetStoreErr(w, r, err)
		return
	}
	fleetETag(w, rec.Revision)
	JSON(w, http.StatusOK, rec)
}

func (h *ConnectedHandler) fleetRingDelete(w http.ResponseWriter, r *http.Request) {
	if !h.fleetRequireAdmin(w, r) {
		return
	}
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	expected, ok := fleetRequiredRevision(w, r)
	if !ok {
		return
	}
	id := idParam(r)
	inUse := false
	truncated, err := h.fleetWalk(r.Context(), tenant, fleet.KindRollout, func(rec resources.Record) {
		ro, err := fleetDecodeRollout(rec)
		if err != nil {
			// An unreadable rollout might use the ring; fail closed.
			inUse = true
			return
		}
		if ro.Status != nil && ro.Status.State.Terminal() {
			return
		}
		for _, ring := range ro.Rings {
			if ring == id {
				inUse = true
			}
		}
	})
	if err != nil {
		fleetStoreErr(w, r, err)
		return
	}
	devTruncated, err := h.fleetWalk(r.Context(), tenant, fleet.KindDevice, func(rec resources.Record) {
		d, err := fleetDecodeDevice(rec)
		if err != nil || d.Ring == id {
			// An unreadable device might use the ring; fail closed.
			inUse = true
		}
	})
	if err != nil {
		fleetStoreErr(w, r, err)
		return
	}
	if inUse || truncated || devTruncated {
		fleetErr(w, r, http.StatusConflict, "FLEET_RING_IN_USE", "a rollout that is not completed or rolled back, or an enrolled device, lists this ring", map[string]any{"ring": id})
		return
	}
	if err := h.Store.Delete(r.Context(), tenant, fleet.KindRing, id, expected); err != nil {
		fleetStoreErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- rollouts -------------------------------------------------------------

type fleetClaimSpec struct {
	Rollout string `json:"rollout"`
}

func (h *ConnectedHandler) fleetRolloutPut(w http.ResponseWriter, r *http.Request) {
	if !h.fleetRequireAdmin(w, r) {
		return
	}
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	expected, err := revision(r)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REVISION", "If-Match must be a revision")
		return
	}
	payload, ok := fleetReadBody(r)
	if !ok {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "bounded JSON required")
		return
	}
	id := idParam(r)
	ro, err := fleet.DecodeRollout(id, payload)
	if err != nil {
		fleetFieldErr(w, r, "INVALID_SPEC", err)
		return
	}
	if expected > 0 {
		h.fleetRolloutUpdate(w, r, tenant, ro, expected)
		return
	}
	h.fleetRolloutCreate(w, r, tenant, ro)
}

func (h *ConnectedHandler) fleetRolloutUpdate(w http.ResponseWriter, r *http.Request, tenant string, next fleet.Rollout, expected uint64) {
	cur, err := h.Store.Get(r.Context(), tenant, fleet.KindRollout, next.ID)
	if err != nil {
		fleetStoreErr(w, r, err)
		return
	}
	if cur.Revision != expected {
		Error(w, r, http.StatusConflict, "REVISION_CONFLICT", "resource revision changed")
		return
	}
	current, err := fleetDecodeRollout(cur)
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "FLEET_UNAVAILABLE", "fleet resources are unavailable")
		return
	}
	merged, err := fleet.Update(current, next)
	if err != nil {
		if errors.Is(err, fleet.ErrImmutable) {
			Error(w, r, http.StatusConflict, "FLEET_ROLLOUT_IMMUTABLE", err.Error())
			return
		}
		fleetStoreErr(w, r, err)
		return
	}
	spec, _ := json.Marshal(merged)
	rec, err := h.Store.Put(r.Context(), resources.Record{TenantID: tenant, Kind: fleet.KindRollout, ID: next.ID, Spec: spec}, expected)
	if err != nil {
		fleetStoreErr(w, r, err)
		return
	}
	fleetETag(w, rec.Revision)
	JSON(w, http.StatusOK, rec)
}

func (h *ConnectedHandler) fleetRolloutCreate(w http.ResponseWriter, r *http.Request, tenant string, ro fleet.Rollout) {
	ctx := r.Context()
	for i, ring := range ro.Rings {
		ok, err := h.fleetRingExists(ctx, tenant, ring)
		if err != nil {
			fleetStoreErr(w, r, err)
			return
		}
		if !ok {
			fleetErr(w, r, http.StatusBadRequest, "INVALID_SPEC", fmt.Sprintf("ring %q does not exist", ring), map[string]any{"field": fmt.Sprintf("rings[%d]", i)})
			return
		}
	}
	if _, err := h.Store.Get(ctx, tenant, AccessPointKind, ro.AccessPoint); err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			fleetErr(w, r, http.StatusBadRequest, "INVALID_SPEC", fmt.Sprintf("access point %q does not exist", ro.AccessPoint), map[string]any{"field": "access_point"})
			return
		}
		fleetStoreErr(w, r, err)
		return
	}

	// The rollout record is written first, so a claim whose owner record is
	// missing is genuinely orphaned and may be taken over. Then the claims
	// are taken. Any failure undoes both.
	principal, actor := h.fleetPrincipal(r)
	created2 := fleet.Create(ro, principal, actor, "", h.fleetNow())
	spec, _ := json.Marshal(created2)
	rolloutRec, err := h.Store.Put(ctx, resources.Record{TenantID: tenant, Kind: fleet.KindRollout, ID: ro.ID, Spec: spec}, 0)
	if err != nil {
		fleetStoreErr(w, r, err)
		return
	}

	type claimRef struct{ ring, os string }
	var taken []claimRef
	// undo deletes the claims this create took, then the rollout record, so a
	// claim never names a missing rollout for longer than this call. A
	// failure here leaves at worst an orphaned claim, which the next create
	// takes over.
	undo := func() {
		for _, c := range taken {
			if rec, err := h.Store.Get(ctx, tenant, fleet.KindClaim, fleet.ClaimID(c.ring, c.os)); err == nil {
				var cs fleetClaimSpec
				if json.Unmarshal(rec.Spec, &cs) == nil && cs.Rollout == ro.ID {
					_ = h.Store.Delete(ctx, tenant, fleet.KindClaim, rec.ID, rec.Revision)
				}
			}
		}
		_ = h.Store.Delete(ctx, tenant, fleet.KindRollout, ro.ID, rolloutRec.Revision)
	}
	overlap := func(ring, os, msg string) {
		undo()
		fleetErr(w, r, http.StatusConflict, "FLEET_ROLLOUT_OVERLAP", msg, map[string]any{"ring": ring, "os": os})
	}
	claimSpec, _ := json.Marshal(fleetClaimSpec{Rollout: ro.ID})
	for _, ring := range ro.Rings {
		for _, b := range ro.Bundles {
			cid := fleet.ClaimID(ring, b.OS)
			existing, err := h.Store.Get(ctx, tenant, fleet.KindClaim, cid)
			switch {
			case errors.Is(err, resources.ErrNotFound):
				taken = append(taken, claimRef{ring, b.OS})
				if _, err = h.Store.Put(ctx, resources.Record{TenantID: tenant, Kind: fleet.KindClaim, ID: cid, Spec: claimSpec}, 0); err != nil {
					if errors.Is(err, resources.ErrConflict) {
						overlap(ring, b.OS, "another rollout covers this ring and operating system")
						return
					}
					undo()
					fleetStoreErr(w, r, err)
					return
				}
				continue
			case err != nil:
				undo()
				fleetStoreErr(w, r, err)
				return
			}
			var cs fleetClaimSpec
			if json.Unmarshal(existing.Spec, &cs) != nil {
				cs = fleetClaimSpec{} // unreadable claim: treated as stale
			}
			if cs.Rollout == ro.ID {
				taken = append(taken, claimRef{ring, b.OS})
				continue
			}
			stale, err := h.fleetClaimStale(ctx, tenant, cs.Rollout, ring, b.OS)
			if err != nil {
				undo()
				fleetStoreErr(w, r, err)
				return
			}
			if !stale {
				overlap(ring, b.OS, "another rollout that is not completed or rolled back covers this ring and operating system")
				return
			}
			taken = append(taken, claimRef{ring, b.OS})
			if _, err = h.Store.Put(ctx, resources.Record{TenantID: tenant, Kind: fleet.KindClaim, ID: cid, Spec: claimSpec}, existing.Revision); err != nil {
				if errors.Is(err, resources.ErrConflict) {
					overlap(ring, b.OS, "another rollout covers this ring and operating system")
					return
				}
				undo()
				fleetStoreErr(w, r, err)
				return
			}
		}
	}
	// Re-read every claim: one taken over in the meantime no longer names us.
	for _, c := range taken {
		rec, err := h.Store.Get(ctx, tenant, fleet.KindClaim, fleet.ClaimID(c.ring, c.os))
		if err != nil {
			undo()
			if errors.Is(err, resources.ErrNotFound) {
				fleetErr(w, r, http.StatusConflict, "FLEET_ROLLOUT_OVERLAP", "another rollout covers this ring and operating system", map[string]any{"ring": c.ring, "os": c.os})
				return
			}
			fleetStoreErr(w, r, err)
			return
		}
		var cs fleetClaimSpec
		if json.Unmarshal(rec.Spec, &cs) != nil || cs.Rollout != ro.ID {
			overlap(c.ring, c.os, "another rollout covers this ring and operating system")
			return
		}
	}
	fleetETag(w, rolloutRec.Revision)
	JSON(w, http.StatusOK, rolloutRec)
}

// fleetClaimStale reports whether the rollout named by a claim no longer owns
// the ring and OS: it is missing, terminal, or does not cover them.
func (h *ConnectedHandler) fleetClaimStale(ctx context.Context, tenant, rolloutID, ring, os string) (bool, error) {
	if rolloutID == "" {
		return true, nil
	}
	rec, err := h.Store.Get(ctx, tenant, fleet.KindRollout, rolloutID)
	if errors.Is(err, resources.ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	other, err := fleetDecodeRollout(rec)
	if err != nil {
		return false, nil // unreadable: fail closed, keep the claim
	}
	if other.Status != nil && other.Status.State.Terminal() {
		return true, nil
	}
	_, _, covered := fleet.ExpectedDigest(other, ring, os)
	return !covered, nil
}

func (h *ConnectedHandler) fleetRolloutDelete(w http.ResponseWriter, r *http.Request) {
	if !h.fleetRequireAdmin(w, r) {
		return
	}
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	expected, ok := fleetRequiredRevision(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	rec, err := h.Store.Get(ctx, tenant, fleet.KindRollout, idParam(r))
	if err != nil {
		fleetStoreErr(w, r, err)
		return
	}
	if rec.Revision != expected {
		Error(w, r, http.StatusConflict, "REVISION_CONFLICT", "resource revision changed")
		return
	}
	ro, err := fleetDecodeRollout(rec)
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "FLEET_UNAVAILABLE", "fleet resources are unavailable")
		return
	}
	if ro.Status == nil || !ro.Status.State.Terminal() {
		Error(w, r, http.StatusConflict, "FLEET_ROLLOUT_ACTIVE", "only a completed or rolled back rollout can be deleted")
		return
	}
	if err := h.Store.Delete(ctx, tenant, fleet.KindRollout, ro.ID, expected); err != nil {
		fleetStoreErr(w, r, err)
		return
	}
	for _, ring := range ro.Rings {
		for _, b := range ro.Bundles {
			c, err := h.Store.Get(ctx, tenant, fleet.KindClaim, fleet.ClaimID(ring, b.OS))
			if err != nil {
				continue
			}
			var cs fleetClaimSpec
			if json.Unmarshal(c.Spec, &cs) == nil && cs.Rollout == ro.ID {
				_ = h.Store.Delete(ctx, tenant, fleet.KindClaim, c.ID, c.Revision) // best effort
			}
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// fleetReport builds the rollout report from the tenant's rings, devices and
// evidence. A store walk that stops early marks the report truncated and
// clears every gate, so a partial view can never open a gate.
func (h *ConnectedHandler) fleetReport(ctx context.Context, tenant string, ro fleet.Rollout, rev uint64) (fleet.RolloutReport, error) {
	ringRecs, err := h.Store.List(ctx, tenant, fleet.KindRing)
	if err != nil {
		return fleet.RolloutReport{}, err
	}
	rings := map[string]fleet.Ring{}
	for _, rec := range ringRecs {
		var ring fleet.Ring
		if json.Unmarshal(rec.Spec, &ring) == nil && ring.ID == rec.ID {
			rings[rec.ID] = ring
		}
	}
	var devices []fleet.Device
	devTrunc, err := h.fleetWalk(ctx, tenant, fleet.KindDevice, func(rec resources.Record) {
		if d, err := fleetDecodeDevice(rec); err == nil {
			devices = append(devices, d)
		}
	})
	if err != nil {
		return fleet.RolloutReport{}, err
	}
	byRecord := map[string]fleet.Evidence{}
	evTrunc, err := h.fleetWalk(ctx, tenant, fleet.KindEvidence, func(rec resources.Record) {
		if ev, err := fleetDecodeEvidence(rec); err == nil {
			byRecord[rec.ID] = ev
		}
	})
	if err != nil {
		return fleet.RolloutReport{}, err
	}
	// Each device sees only the evidence of its own current enrollment.
	evidence := map[string]fleet.Evidence{}
	for _, d := range devices {
		if !fleetEnrolled(d) {
			continue
		}
		if ev, ok := byRecord[fleet.EvidenceID(d.ID, d.EnrollmentID)]; ok && ev.EnrollmentID == d.EnrollmentID {
			ev.DeviceID = d.ID
			evidence[d.ID] = ev
		}
	}
	rep := fleet.Evaluate(ro, rev, rings, devices, evidence, h.fleetNow())
	if devTrunc || evTrunc {
		rep.Truncated = true
	}
	if rep.Truncated {
		no := false
		for i := range rep.Rings {
			if rep.Rings[i].GateMet != nil {
				v := no
				rep.Rings[i].GateMet = &v
			}
		}
	}
	return rep, nil
}

func (h *ConnectedHandler) fleetRolloutStatus(w http.ResponseWriter, r *http.Request) {
	if !h.fleetRequireOperator(w, r) {
		return
	}
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	rec, err := h.Store.Get(r.Context(), tenant, fleet.KindRollout, idParam(r))
	if err != nil {
		fleetStoreErr(w, r, err)
		return
	}
	ro, err := fleetDecodeRollout(rec)
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "FLEET_UNAVAILABLE", "fleet resources are unavailable")
		return
	}
	rep, err := h.fleetReport(r.Context(), tenant, ro, rec.Revision)
	if err != nil {
		fleetStoreErr(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusOK, rep)
}

func (h *ConnectedHandler) fleetDecide(w http.ResponseWriter, r *http.Request) {
	if !h.fleetRequireAdmin(w, r) {
		return
	}
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	expected, ok := fleetRequiredRevision(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	rec, err := h.Store.Get(ctx, tenant, fleet.KindRollout, idParam(r))
	if err != nil {
		fleetStoreErr(w, r, err)
		return
	}
	if rec.Revision != expected {
		Error(w, r, http.StatusConflict, "REVISION_CONFLICT", "resource revision changed")
		return
	}
	payload, ok := fleetReadBody(r)
	if !ok {
		Error(w, r, http.StatusBadRequest, "FLEET_DECISION_INVALID", "bounded JSON required")
		return
	}
	req, err := fleet.DecodeDecision(payload)
	if err != nil {
		fleetFieldErr(w, r, "FLEET_DECISION_INVALID", err)
		return
	}
	current, err := fleetDecodeRollout(rec)
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "FLEET_UNAVAILABLE", "fleet resources are unavailable")
		return
	}
	rep, err := h.fleetReport(ctx, tenant, current, rec.Revision)
	if err != nil {
		fleetStoreErr(w, r, err)
		return
	}
	principal, actor := h.fleetPrincipal(r)
	next, decision, err := fleet.Decide(current, rec.Revision, req, rep, principal, actor, h.fleetNow())
	if err != nil {
		var ge *fleet.GateError
		switch {
		case errors.As(err, &ge):
			fleetErr(w, r, http.StatusConflict, "FLEET_GATE_UNMET", "a ring gate is not met; set override_gate with a reason to proceed", map[string]any{"gate": ge.Result})
		case errors.Is(err, fleet.ErrTransitionInvalid):
			state := ""
			if current.Status != nil {
				state = string(current.Status.State)
			}
			fleetErr(w, r, http.StatusConflict, "FLEET_TRANSITION_INVALID", err.Error(), map[string]any{"state": state, "action": string(req.Action)})
		case errors.Is(err, fleet.ErrRollbackUnavailable):
			Error(w, r, http.StatusConflict, "FLEET_ROLLBACK_UNAVAILABLE", err.Error())
		default:
			Error(w, r, http.StatusServiceUnavailable, "FLEET_UNAVAILABLE", "fleet resources are unavailable")
		}
		return
	}
	spec, _ := json.Marshal(next)
	saved, err := h.Store.Put(ctx, resources.Record{TenantID: tenant, Kind: fleet.KindRollout, ID: current.ID, Spec: spec}, expected)
	if err != nil {
		fleetStoreErr(w, r, err)
		return
	}
	res := fleet.DecisionResult{Decision: decision, Revision: saved.Revision, Rollout: next}
	if req.Action == fleet.ActionRollback {
		res.Notices = []string{fleet.RollbackNotice}
	}
	fleetETag(w, saved.Revision)
	JSON(w, http.StatusOK, res)
}

// ---- devices --------------------------------------------------------------

// fleetRolloutFor resolves the rollout that currently covers a ring and OS
// through its claim. A claim that points at a rollout that no longer covers
// them does not count. It returns nil when no rollout covers the device.
func (h *ConnectedHandler) fleetRolloutFor(ctx context.Context, tenant, ring, os string) (*fleet.Rollout, error) {
	c, err := h.Store.Get(ctx, tenant, fleet.KindClaim, fleet.ClaimID(ring, os))
	if errors.Is(err, resources.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var cs fleetClaimSpec
	if json.Unmarshal(c.Spec, &cs) != nil || cs.Rollout == "" {
		return nil, nil
	}
	rec, err := h.Store.Get(ctx, tenant, fleet.KindRollout, cs.Rollout)
	if errors.Is(err, resources.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	ro, err := fleetDecodeRollout(rec)
	if err != nil {
		return nil, nil
	}
	if _, _, covered := fleet.ExpectedDigest(ro, ring, os); !covered {
		return nil, nil
	}
	return &ro, nil
}

// fleetEnrolled reports whether a stored device record carries everything an
// enrollment by agent identity binding pins. A record without an enrollment
// ID, agent or binding is not enrolled: it must be enrolled again.
func fleetEnrolled(d fleet.Device) bool {
	return d.EnrollmentID != "" && d.Agent != "" && d.Binding != ""
}

// fleetEvidence reads the evidence of the device's current enrollment. A
// record written under another enrollment is treated as missing.
func (h *ConnectedHandler) fleetEvidence(ctx context.Context, tenant string, dev fleet.Device) (*fleet.Evidence, uint64, error) {
	if !fleetEnrolled(dev) {
		return nil, 0, nil
	}
	rec, err := h.Store.Get(ctx, tenant, fleet.KindEvidence, fleet.EvidenceID(dev.ID, dev.EnrollmentID))
	if errors.Is(err, resources.ErrNotFound) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	ev, err := fleetDecodeEvidence(rec)
	if err != nil {
		return nil, 0, err
	}
	if ev.EnrollmentID != dev.EnrollmentID {
		return nil, 0, nil
	}
	ev.DeviceID = dev.ID
	return &ev, rec.Revision, nil
}

// FleetDeviceDetail is the response of GET /api/v1/fleet/devices/{id}.
type FleetDeviceDetail struct {
	Device    resources.Record   `json:"device"`
	RolloutID string             `json:"rollout_id,omitempty"`
	Report    fleet.DeviceReport `json:"report"`
}

func (h *ConnectedHandler) fleetDeviceGet(w http.ResponseWriter, r *http.Request) {
	if !h.fleetRequireOperator(w, r) {
		return
	}
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	rec, err := h.Store.Get(ctx, tenant, fleet.KindDevice, idParam(r))
	if err != nil {
		fleetStoreErr(w, r, err)
		return
	}
	dev, err := fleetDecodeDevice(rec)
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "FLEET_UNAVAILABLE", "fleet resources are unavailable")
		return
	}
	ro, err := h.fleetRolloutFor(ctx, tenant, dev.Ring, dev.OS)
	if err != nil {
		fleetStoreErr(w, r, err)
		return
	}
	ev, _, err := h.fleetEvidence(ctx, tenant, dev)
	if err != nil {
		fleetStoreErr(w, r, err)
		return
	}
	var pub *fleet.Evidence
	if ev != nil {
		p := ev.Public()
		pub = &p
	}
	out := FleetDeviceDetail{Device: rec, Report: fleet.DeriveDevice(dev, pub, ro, h.fleetNow())}
	if ro != nil {
		out.RolloutID = ro.ID
	}
	fleetETag(w, rec.Revision)
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusOK, out)
}

func (h *ConnectedHandler) fleetDeviceEnroll(w http.ResponseWriter, r *http.Request) {
	if !h.fleetRequireAdmin(w, r) {
		return
	}
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	payload, ok := fleetReadBody(r)
	if !ok {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "bounded JSON required")
		return
	}
	req, err := fleet.DecodeEnroll(payload)
	if err != nil {
		fleetFieldErr(w, r, "INVALID_SPEC", err)
		return
	}
	exists, err := h.fleetRingExists(r.Context(), tenant, req.Ring)
	if err != nil {
		fleetStoreErr(w, r, err)
		return
	}
	if !exists {
		fleetErr(w, r, http.StatusBadRequest, "INVALID_SPEC", fmt.Sprintf("ring %q does not exist", req.Ring), map[string]any{"field": "ring"})
		return
	}
	binding, err := agentfederation.NewStore(h.Store).Get(r.Context(), tenant, req.Agent, req.Binding)
	switch {
	case errors.Is(err, resources.ErrNotFound):
		fleetErr(w, r, http.StatusBadRequest, "FLEET_BINDING_NOT_FOUND", "no such agent identity binding", map[string]any{"field": "binding"})
		return
	case err != nil:
		Error(w, r, http.StatusServiceUnavailable, "FLEET_UNAVAILABLE", "fleet resources are unavailable")
		return
	case binding.Disabled:
		Error(w, r, http.StatusConflict, "FLEET_BINDING_DISABLED", "this agent identity binding is disabled")
		return
	case binding.Issuer == "" || binding.Subject == "":
		Error(w, r, http.StatusConflict, "FLEET_BINDING_UNSUITABLE", "this agent identity binding does not name one workload principal")
		return
	}
	// The principal is derived from the binding, never supplied.
	devicePrincipal := auth.CanonicalPrincipalID(binding.Issuer, auth.FederationPoolID(tenant), binding.Subject)
	enrollment := make([]byte, 16)
	if _, err := io.ReadFull(h.fleetRand(), enrollment); err != nil {
		Error(w, r, http.StatusServiceUnavailable, "FLEET_UNAVAILABLE", "fleet resources are unavailable")
		return
	}
	principal, _ := h.fleetPrincipal(r)
	id := fleet.DeviceID(tenant, devicePrincipal)
	spec, _ := json.Marshal(fleet.Device{ID: id, PrincipalID: devicePrincipal, Agent: req.Agent, Binding: req.Binding, EnrollmentID: hex.EncodeToString(enrollment), Ring: req.Ring, OS: req.OS, EnrolledAt: h.fleetNow(), EnrolledBy: principal})
	rec, err := h.Store.Put(r.Context(), resources.Record{TenantID: tenant, Kind: fleet.KindDevice, ID: id, Spec: spec}, 0)
	if err != nil {
		if errors.Is(err, resources.ErrConflict) {
			Error(w, r, http.StatusConflict, "FLEET_DEVICE_ALREADY_ENROLLED", "this principal is already enrolled")
			return
		}
		fleetStoreErr(w, r, err)
		return
	}
	fleetETag(w, rec.Revision)
	JSON(w, http.StatusCreated, rec)
}

func (h *ConnectedHandler) fleetDevicePut(w http.ResponseWriter, r *http.Request) {
	if !h.fleetRequireAdmin(w, r) {
		return
	}
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	expected, ok := fleetRequiredRevision(w, r)
	if !ok {
		return
	}
	payload, ok := fleetReadBody(r)
	if !ok {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "bounded JSON required")
		return
	}
	upd, err := fleet.DecodeDeviceUpdate(payload)
	if err != nil {
		fleetFieldErr(w, r, "INVALID_SPEC", err)
		return
	}
	ctx := r.Context()
	cur, err := h.Store.Get(ctx, tenant, fleet.KindDevice, idParam(r))
	if err != nil {
		fleetStoreErr(w, r, err)
		return
	}
	dev, err := fleetDecodeDevice(cur)
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "FLEET_UNAVAILABLE", "fleet resources are unavailable")
		return
	}
	exists, err := h.fleetRingExists(ctx, tenant, upd.Ring)
	if err != nil {
		fleetStoreErr(w, r, err)
		return
	}
	if !exists {
		fleetErr(w, r, http.StatusBadRequest, "INVALID_SPEC", fmt.Sprintf("ring %q does not exist", upd.Ring), map[string]any{"field": "ring"})
		return
	}
	dev.Ring, dev.OS = upd.Ring, upd.OS
	spec, _ := json.Marshal(dev)
	rec, err := h.Store.Put(ctx, resources.Record{TenantID: tenant, Kind: fleet.KindDevice, ID: dev.ID, Spec: spec}, expected)
	if err != nil {
		fleetStoreErr(w, r, err)
		return
	}
	fleetETag(w, rec.Revision)
	JSON(w, http.StatusOK, rec)
}

func (h *ConnectedHandler) fleetDeviceDelete(w http.ResponseWriter, r *http.Request) {
	if !h.fleetRequireAdmin(w, r) {
		return
	}
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	expected, ok := fleetRequiredRevision(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	id := idParam(r)
	var gone fleet.Device
	if drec, err := h.Store.Get(ctx, tenant, fleet.KindDevice, id); err == nil && drec.Revision == expected {
		gone, _ = fleetDecodeDevice(drec)
	}
	if err := h.Store.Delete(ctx, tenant, fleet.KindDevice, id, expected); err != nil {
		fleetStoreErr(w, r, err)
		return
	}
	// Best effort, and only the deleted enrollment's own record at the
	// revision read: it can never reach a later enrollment's key.
	if gone.EnrollmentID != "" {
		key := fleet.EvidenceID(gone.ID, gone.EnrollmentID)
		if ev, err := h.Store.Get(ctx, tenant, fleet.KindEvidence, key); err == nil {
			_ = h.Store.Delete(ctx, tenant, fleet.KindEvidence, key, ev.Revision)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- receipts -------------------------------------------------------------

func (h *ConnectedHandler) fleetReceipt(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	identity := GetWIFIdentity(ctx)
	if identity == nil || identity.PrincipalID == "" {
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "a verified credential is required")
		return
	}
	payload, ok := fleetReadBody(r)
	if !ok {
		Error(w, r, http.StatusBadRequest, "FLEET_RECEIPT_INVALID", "bounded JSON required")
		return
	}
	rec, err := fleet.DecodeReceipt(payload)
	if err != nil {
		fleetFieldErr(w, r, "FLEET_RECEIPT_INVALID", err)
		return
	}
	now := h.fleetNow()
	if err := rec.ValidateTime(now); err != nil {
		code := "FLEET_RECEIPT_INVALID"
		switch {
		case errors.Is(err, fleet.ErrClockSkew):
			code = "FLEET_RECEIPT_CLOCK_SKEW"
		case errors.Is(err, fleet.ErrTooOld):
			code = "FLEET_RECEIPT_TOO_OLD"
		}
		fleetErr(w, r, http.StatusBadRequest, code, err.Error(), map[string]any{"field": "observed_at"})
		return
	}

	var (
		device fleet.Device
		ev     *fleet.Evidence
		id     string
	)
	origin := fleet.OriginOf(rec.Kind)
	if origin == fleet.OriginDevice {
		// The device's own credential, never a person. A device credential
		// from an agent identity binding carries the agent registration as
		// its actor (internal/auth/federation.go), so an actor is expected
		// here; enrollment of the exact principal and binding is what
		// admits the device.
		ref, err := auth.FederatedBinding(identity, tenant, now)
		if err != nil {
			Error(w, r, http.StatusForbidden, "FLEET_DEVICE_CREDENTIAL_REQUIRED", "device receipts need the device's agent identity binding credential")
			return
		}
		id = fleet.DeviceID(tenant, identity.PrincipalID)
		if rec.DeviceID != "" && rec.DeviceID != id {
			Error(w, r, http.StatusForbidden, "FLEET_DEVICE_MISMATCH", "device_id is not the caller's enrolled device")
			return
		}
		drec, err := h.Store.Get(ctx, tenant, fleet.KindDevice, id)
		if errors.Is(err, resources.ErrNotFound) {
			fleetErr(w, r, http.StatusForbidden, "FLEET_DEVICE_NOT_ENROLLED", "the caller's principal is not an enrolled device", map[string]any{"principal_id": identity.PrincipalID})
			return
		}
		if err != nil {
			fleetStoreErr(w, r, err)
			return
		}
		if device, err = fleetDecodeDevice(drec); err != nil {
			Error(w, r, http.StatusServiceUnavailable, "FLEET_UNAVAILABLE", "fleet resources are unavailable")
			return
		}
		if !fleetEnrolled(device) {
			fleetErr(w, r, http.StatusForbidden, "FLEET_DEVICE_NOT_ENROLLED", "the device's enrollment predates agent identity bindings; enroll it again", map[string]any{"principal_id": identity.PrincipalID})
			return
		}
		if device.Agent != ref.Agent || device.Binding != ref.Binding || device.PrincipalID != identity.PrincipalID {
			Error(w, r, http.StatusForbidden, "FLEET_DEVICE_BINDING_MISMATCH", "the credential is not the agent identity binding this device was enrolled with")
			return
		}
	} else {
		if !identity.IsWorkforce || identity.ActorID != "" {
			Error(w, r, http.StatusForbidden, "FLEET_DEVELOPER_CREDENTIAL_REQUIRED", "this evidence must be reported with a developer's own credential")
			return
		}
		if rec.DeviceID == "" {
			fleetErr(w, r, http.StatusBadRequest, "FLEET_RECEIPT_INVALID", "device_id is required on a developer receipt", map[string]any{"field": "device_id"})
			return
		}
		id = rec.DeviceID
		rejected := func() {
			Error(w, r, http.StatusForbidden, "FLEET_PRESENCE_REJECTED", "the device or its presence code was not accepted")
		}
		drec, err := h.Store.Get(ctx, tenant, fleet.KindDevice, id)
		if errors.Is(err, resources.ErrNotFound) {
			rejected()
			return
		}
		if err != nil {
			fleetStoreErr(w, r, err)
			return
		}
		if device, err = fleetDecodeDevice(drec); err != nil {
			Error(w, r, http.StatusServiceUnavailable, "FLEET_UNAVAILABLE", "fleet resources are unavailable")
			return
		}
		if !fleetEnrolled(device) {
			fleetErr(w, r, http.StatusForbidden, "FLEET_DEVICE_NOT_ENROLLED", "the device's enrollment predates agent identity bindings; enroll it again", nil)
			return
		}
		if ev, _, err = h.fleetEvidence(ctx, tenant, device); err != nil {
			fleetStoreErr(w, r, err)
			return
		}
		if ev == nil || rec.PresenceCode == "" || !ev.PresenceValid(rec.PresenceCode, now) {
			rejected()
			return
		}
	}

	if err := rec.ValidatePaths(device.OS); err != nil {
		fleetFieldErr(w, r, "FLEET_RECEIPT_INVALID", err)
		return
	}
	ro, err := h.fleetRolloutFor(ctx, tenant, device.Ring, device.OS)
	if err != nil {
		fleetStoreErr(w, r, err)
		return
	}
	expectedDigest := ""
	if ro != nil {
		expectedDigest, _, _ = fleet.ExpectedDigest(*ro, device.Ring, device.OS)
	}

	var verdict *fleet.ExchangeVerdict
	if rec.Kind == fleet.EvidenceInference || rec.Kind == fleet.EvidenceContentPolicy {
		if ro == nil {
			Error(w, r, http.StatusConflict, "FLEET_DEVICE_NOT_IN_ROLLOUT", "no rollout covers this device, so there is no access point to check")
			return
		}
		if ev == nil || ev.SignIn == nil || ev.SignIn.PrincipalID != identity.PrincipalID {
			Error(w, r, http.StatusConflict, "FLEET_SIGN_IN_REQUIRED", "report a sign-in from this device before reporting an exchange")
			return
		}
		if h.Ledger == nil {
			Error(w, r, http.StatusServiceUnavailable, "USAGE_LEDGER_UNAVAILABLE", "the usage ledger is not available, so the exchange cannot be checked")
			return
		}
		requestID := ""
		if rec.Inference != nil {
			requestID = rec.Inference.RequestID
		} else if rec.ContentPolicy != nil {
			requestID = rec.ContentPolicy.RequestID
		}
		page, err := h.Ledger.Store().List(ctx, tenant, usageledger.Query{Filter: usageledger.Filter{RequestID: requestID, PrincipalID: identity.PrincipalID}, Limit: fleetLedgerLimit})
		if err != nil {
			Error(w, r, http.StatusServiceUnavailable, "USAGE_LEDGER_UNAVAILABLE", "the usage ledger could not be read, so the exchange cannot be checked")
			return
		}
		v := fleet.ClassifyExchange(rec.Kind, tenant, ro.AccessPoint, identity.PrincipalID, requestID, page.Records)
		verdict = &v
	}

	callerKind := "user"
	ictx := fleet.IngestContext{Now: now, PrincipalID: identity.PrincipalID, CallerKind: callerKind, Rollout: ro, ExpectedDigest: expectedDigest, Exchange: verdict}
	if origin == fleet.OriginDevice {
		ictx.CallerKind = "agent"
		code, err := fleet.NewPresenceCode(h.fleetRand())
		if err != nil {
			Error(w, r, http.StatusServiceUnavailable, "FLEET_UNAVAILABLE", "fleet resources are unavailable")
			return
		}
		ictx.NewPresenceCode = code
	}

	for attempt := 0; attempt < fleetIngestTries; attempt++ {
		cur, expected, err := h.fleetEvidence(ctx, tenant, device)
		if err != nil {
			fleetStoreErr(w, r, err)
			return
		}
		base := fleet.Evidence{DeviceID: id, EnrollmentID: device.EnrollmentID}
		if cur != nil {
			base = *cur
		}
		next, res, err := fleet.Ingest(base, rec, ictx)
		if err != nil {
			switch {
			case errors.Is(err, fleet.ErrReceiptConflict):
				Error(w, r, http.StatusConflict, "FLEET_RECEIPT_CONFLICT", err.Error())
			case errors.Is(err, fleet.ErrSignInRequired):
				Error(w, r, http.StatusConflict, "FLEET_SIGN_IN_REQUIRED", err.Error())
			default:
				Error(w, r, http.StatusServiceUnavailable, "FLEET_UNAVAILABLE", "fleet resources are unavailable")
			}
			return
		}
		next.EnrollmentID = device.EnrollmentID
		spec, _ := json.Marshal(next)
		evKey := fleet.EvidenceID(device.ID, device.EnrollmentID)
		put, err := h.Store.Put(ctx, resources.Record{TenantID: tenant, Kind: fleet.KindEvidence, ID: evKey, Spec: spec}, expected)
		if err == nil {
			// The device may have been deleted or enrolled again since it
			// was read. Remove exactly the record this receipt wrote (a
			// conflict means someone else already moved on) and refuse.
			devRec, gerr := h.Store.Get(ctx, tenant, fleet.KindDevice, id)
			cur := fleet.Device{}
			if gerr == nil {
				cur, gerr = fleetDecodeDevice(devRec)
			}
			if gerr != nil || cur.EnrollmentID != device.EnrollmentID {
				_ = h.Store.Delete(ctx, tenant, fleet.KindEvidence, evKey, put.Revision)
				if gerr == nil || errors.Is(gerr, resources.ErrNotFound) {
					fleetErr(w, r, http.StatusForbidden, "FLEET_DEVICE_NOT_ENROLLED", "the device was removed or enrolled again while this receipt was recorded", map[string]any{"principal_id": identity.PrincipalID})
					return
				}
				fleetStoreErr(w, r, gerr)
				return
			}
		}
		if errors.Is(err, resources.ErrConflict) {
			// Back off with jitter so colliding receipts for one device
			// spread out instead of retrying in lockstep.
			select {
			case <-ctx.Done():
			case <-time.After(time.Duration(mrand.Int64N(int64(500*time.Microsecond)<<attempt)) + time.Microsecond):
			}
			continue
		}
		if err != nil {
			fleetStoreErr(w, r, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		JSON(w, http.StatusOK, res)
		return
	}
	w.Header().Set("Retry-After", "1")
	Error(w, r, http.StatusServiceUnavailable, "FLEET_EVIDENCE_BUSY", "concurrent receipts for this device kept colliding; retry")
}
