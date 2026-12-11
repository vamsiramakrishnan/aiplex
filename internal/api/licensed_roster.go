package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/roster"
)

// Licensed-roster sync modes.
const (
	RosterSyncModeReplace = "replace"
	RosterSyncModeUpsert  = "upsert"
)

// LicensedRosterList is one prefix-scoped page of seats in a licensed-user roster.
type LicensedRosterList struct {
	RosterID      string        `json:"roster_id"`
	Items         []roster.Seat `json:"items"`
	NextCursor    string        `json:"next_cursor,omitempty"`
	TotalReturned int           `json:"total_returned"`
}

// LicensedRosterSyncRequest imports or reconciles a licensed-user seat roster.
type LicensedRosterSyncRequest struct {
	RosterID string        `json:"roster_id,omitempty"`
	Mode     string        `json:"mode,omitempty"`
	Seats    []roster.Seat `json:"seats"`
}

// LicensedRosterSyncReceipt returns a compact (< 2 KiB) summary of one sync run.
type LicensedRosterSyncReceipt struct {
	RosterID    string `json:"roster_id"`
	Mode        string `json:"mode"`
	Received    int    `json:"received"`
	Upserted    int    `json:"upserted"`
	Deleted     int    `json:"deleted"`
	ActiveSeats int    `json:"active_seats"`
	Chunks      int    `json:"chunks"`
	ChunkSize   int    `json:"chunk_size"`
}

// LicensedRosterDeleteReceipt summarizes a roster deletion operation.
type LicensedRosterDeleteReceipt struct {
	RosterID string `json:"roster_id"`
	Deleted  int    `json:"deleted"`
	Chunks   int    `json:"chunks"`
}

func (h *UsageHandler) now() time.Time {
	if h != nil && h.Now != nil {
		return h.Now().UTC()
	}
	return time.Now().UTC()
}

func (h *UsageHandler) requireRosterAdmin(w http.ResponseWriter, r *http.Request) (string, bool) {
	if h.Tenant == nil {
		Error(w, r, http.StatusServiceUnavailable, "ROSTER_UNAVAILABLE", "licensed roster storage is unavailable")
		return "", false
	}
	tenant, err := h.Tenant(r)
	if err != nil || tenant == "" {
		Error(w, r, http.StatusForbidden, "TENANT_REQUIRED", "verified tenant binding required")
		return "", false
	}
	access := GetWIFAccess(r.Context())
	if access == nil {
		if !h.Development {
			Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
			return "", false
		}
	} else {
		identity := GetWIFIdentity(r.Context())
		if identity == nil || identity.PrincipalID == "" {
			Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
			return "", false
		}
		if identity.ActorID != "" || !privilegedOrDevelopment(r, h.Development, models.RoleAdmin) {
			Error(w, r, http.StatusForbidden, "FORBIDDEN", "licensed roster administration requires the admin role")
			return "", false
		}
	}
	if h.Store == nil {
		Error(w, r, http.StatusServiceUnavailable, "ROSTER_UNAVAILABLE", "licensed roster storage is unavailable")
		return "", false
	}
	return tenant, true
}

func rosterStoreError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, resources.ErrConflict):
		Error(w, r, http.StatusConflict, "REVISION_CONFLICT", "resource revision changed")
	default:
		Error(w, r, http.StatusServiceUnavailable, "ROSTER_UNAVAILABLE", "licensed roster storage is unavailable")
	}
}

// ListLicensedRoster serves GET /api/v1/usage/licensed-roster.
func (h *UsageHandler) ListLicensedRoster(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.requireRosterAdmin(w, r)
	if !ok {
		return
	}
	rosterID := strings.TrimSpace(r.URL.Query().Get("roster_id"))
	if rosterID == "" {
		rosterID = roster.DefaultRosterID
	}
	if !roster.ValidRosterID(rosterID) {
		usageQueryError(w, r, "roster_id must match [A-Za-z0-9][A-Za-z0-9._-]{0,63}")
		return
	}
	q, _, ok := resourcePageQuery(w, r)
	if !ok {
		return
	}
	page, seats, err := roster.ListSeatsPage(r.Context(), h.Store, tenant, rosterID, q)
	if err != nil {
		if errors.Is(err, resources.ErrInvalidQuery) {
			Error(w, r, http.StatusBadRequest, "INVALID_PAGE", err.Error())
			return
		}
		rosterStoreError(w, r, err)
		return
	}
	JSON(w, http.StatusOK, LicensedRosterList{
		RosterID:      rosterID,
		Items:         seats,
		NextCursor:    page.NextCursor,
		TotalReturned: len(seats),
	})
}

// SyncLicensedRoster serves POST /api/v1/usage/licensed-roster:sync.
func (h *UsageHandler) SyncLicensedRoster(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.requireRosterAdmin(w, r)
	if !ok {
		return
	}
	req, rosterID, mode, ok := h.parseLicensedRosterSyncRequest(w, r)
	if !ok {
		return
	}
	now := h.now()
	ops, incomingIDs, ok := buildLicensedRosterSyncOps(w, r, tenant, rosterID, req.Seats, now)
	if !ok {
		return
	}
	receipt := LicensedRosterSyncReceipt{
		RosterID:  rosterID,
		Mode:      mode,
		Received:  len(req.Seats),
		ChunkSize: resources.MaxBatchChunkOps,
	}
	if !h.commitLicensedRosterSync(w, r, tenant, rosterID, mode, ops, incomingIDs, now, &receipt) {
		return
	}
	JSON(w, http.StatusOK, receipt)
}

func (h *UsageHandler) parseLicensedRosterSyncRequest(w http.ResponseWriter, r *http.Request) (LicensedRosterSyncRequest, string, string, bool) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, MaxBulkControlBodyBytes+1))
	var maxBytesErr *http.MaxBytesError
	if errors.As(err, &maxBytesErr) || int64(len(raw)) > MaxBulkControlBodyBytes {
		Error(w, r, http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", fmt.Sprintf("request body exceeds %d bytes", MaxBulkControlBodyBytes))
		return LicensedRosterSyncRequest{}, "", "", false
	}
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "bounded JSON required")
		return LicensedRosterSyncRequest{}, "", "", false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "JSON object required")
		return LicensedRosterSyncRequest{}, "", "", false
	}
	if err := modelapi.ValidateJSON(trimmed); err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", err.Error())
		return LicensedRosterSyncRequest{}, "", "", false
	}
	var req LicensedRosterSyncRequest
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", err.Error())
		return LicensedRosterSyncRequest{}, "", "", false
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "trailing JSON data")
		return LicensedRosterSyncRequest{}, "", "", false
	}
	rosterID, mode, ok := validateLicensedRosterSyncHeader(w, r, req)
	return req, rosterID, mode, ok
}

func validateLicensedRosterSyncHeader(w http.ResponseWriter, r *http.Request, req LicensedRosterSyncRequest) (string, string, bool) {
	rosterID := strings.TrimSpace(req.RosterID)
	if rosterID == "" {
		rosterID = roster.DefaultRosterID
	}
	if !roster.ValidRosterID(rosterID) {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "roster_id must match [A-Za-z0-9][A-Za-z0-9._-]{0,63}")
		return "", "", false
	}
	mode := strings.TrimSpace(req.Mode)
	if mode == "" {
		mode = RosterSyncModeReplace
	}
	if mode != RosterSyncModeReplace && mode != RosterSyncModeUpsert {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "mode must be replace or upsert")
		return "", "", false
	}
	if mode == RosterSyncModeUpsert && len(req.Seats) == 0 {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "at least 1 seat is required for mode=upsert")
		return "", "", false
	}
	if len(req.Seats) > roster.MaxRosterSyncSeats {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", fmt.Sprintf("at most %d seats permitted per sync request", roster.MaxRosterSyncSeats))
		return "", "", false
	}
	return rosterID, mode, true
}

func buildLicensedRosterSyncOps(w http.ResponseWriter, r *http.Request, tenant, rosterID string, seats []roster.Seat, now time.Time) ([]resources.BatchOp, map[string]struct{}, bool) {
	seenPrincipals := make(map[string]struct{}, len(seats))
	ops := make([]resources.BatchOp, 0, len(seats))
	incomingIDs := make(map[string]struct{}, len(seats))

	for i, seat := range seats {
		if seat.RosterID != "" && strings.TrimSpace(seat.RosterID) != rosterID {
			Error(w, r, http.StatusBadRequest, "INVALID_SPEC", fmt.Sprintf("seats/%d/roster_id %q must match %q", i, seat.RosterID, rosterID))
			return nil, nil, false
		}
		seat = normalizeSyncedSeat(seat, rosterID, now)
		if err := seat.Validate(); err != nil {
			Error(w, r, http.StatusBadRequest, "INVALID_SPEC", fmt.Sprintf("seats/%d: %v", i, err))
			return nil, nil, false
		}
		if _, dup := seenPrincipals[seat.PrincipalID]; dup {
			Error(w, r, http.StatusBadRequest, "INVALID_SPEC", fmt.Sprintf("seats/%d: duplicate principal_id %q", i, seat.PrincipalID))
			return nil, nil, false
		}
		seenPrincipals[seat.PrincipalID] = struct{}{}

		id := roster.SeatResourceID(rosterID, seat.PrincipalID)
		spec, merr := json.Marshal(seat)
		if merr != nil {
			Error(w, r, http.StatusBadRequest, "INVALID_SPEC", merr.Error())
			return nil, nil, false
		}
		incomingIDs[id] = struct{}{}
		ops = append(ops, resources.BatchOp{
			Record: resources.Record{
				TenantID: tenant,
				Kind:     roster.KindSeat,
				ID:       id,
				Spec:     spec,
			},
			Unconditional: true,
		})
	}
	return ops, incomingIDs, true
}

func normalizeSyncedSeat(seat roster.Seat, rosterID string, now time.Time) roster.Seat {
	seat.RosterID = rosterID
	seat.PrincipalID = strings.TrimSpace(seat.PrincipalID)
	seat.DisplayName = strings.TrimSpace(seat.DisplayName)
	seat.Email = strings.TrimSpace(seat.Email)
	seat.Department = strings.TrimSpace(seat.Department)
	seat.Tier = strings.TrimSpace(seat.Tier)
	seat.Status = strings.TrimSpace(seat.Status)
	if seat.Status == "" {
		seat.Status = roster.StatusActive
	}
	if seat.EffectiveFrom != nil {
		ef := seat.EffectiveFrom.UTC()
		seat.EffectiveFrom = &ef
	}
	if seat.EffectiveUntil != nil {
		eu := seat.EffectiveUntil.UTC()
		seat.EffectiveUntil = &eu
	}
	seat.UpdatedAt = now
	return seat
}

func (h *UsageHandler) commitLicensedRosterSync(w http.ResponseWriter, r *http.Request, tenant, rosterID, mode string, ops []resources.BatchOp, incomingIDs map[string]struct{}, now time.Time, receipt *LicensedRosterSyncReceipt) bool {
	if len(ops) > 0 {
		chunks, cerr := splitBatchOps(tenant, roster.KindSeat, ops)
		if cerr != nil {
			Error(w, r, http.StatusBadRequest, "INVALID_SPEC", cerr.Error())
			return false
		}
		for _, chunk := range chunks {
			if _, perr := resources.ApplyChunkedBatch(r.Context(), h.Store, tenant, roster.KindSeat, chunk); perr != nil {
				rosterStoreError(w, r, perr)
				return false
			}
			receipt.Upserted += len(chunk)
			receipt.Chunks++
		}
	}
	if mode == RosterSyncModeReplace {
		deleted, delChunks, derr := h.deleteRosterPrefixExcluding(r, tenant, rosterID, incomingIDs)
		if derr != nil {
			rosterStoreError(w, r, derr)
			return false
		}
		receipt.Deleted = deleted
		receipt.Chunks += delChunks
	}
	activeSeats, err := roster.LoadActiveSeats(r.Context(), h.Store, tenant, rosterID, now)
	if err != nil {
		rosterStoreError(w, r, err)
		return false
	}
	receipt.ActiveSeats = len(activeSeats)
	return true
}

// DeleteLicensedRoster serves DELETE /api/v1/usage/licensed-roster/{roster_id}.
func (h *UsageHandler) DeleteLicensedRoster(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.requireRosterAdmin(w, r)
	if !ok {
		return
	}
	rosterID := strings.TrimSpace(chi.URLParam(r, "roster_id"))
	if !roster.ValidRosterID(rosterID) {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "roster_id must match [A-Za-z0-9][A-Za-z0-9._-]{0,63}")
		return
	}
	deleted, chunks, err := h.deleteRosterPrefixExcluding(r, tenant, rosterID, nil)
	if err != nil {
		rosterStoreError(w, r, err)
		return
	}
	JSON(w, http.StatusOK, LicensedRosterDeleteReceipt{
		RosterID: rosterID,
		Deleted:  deleted,
		Chunks:   chunks,
	})
}

func (h *UsageHandler) deleteRosterPrefixExcluding(r *http.Request, tenant, rosterID string, keep map[string]struct{}) (int, int, error) {
	ctx := r.Context()
	prefix := roster.SeatResourcePrefix(rosterID)
	const maxCASRetries = 8

	var totalDeleted int
	var totalChunks int
	for attempt := 0; attempt < maxCASRetries; attempt++ {
		var toDelete []resources.BatchOp
		cursor := ""
		for {
			page, err := resources.ListPage(ctx, h.Store, tenant, roster.KindSeat, resources.Query{
				Prefix: prefix,
				Limit:  resources.MaxLimit,
				Cursor: cursor,
			})
			if err != nil {
				return totalDeleted, totalChunks, err
			}
			for _, rec := range page.Records {
				if _, ok := keep[rec.ID]; ok {
					continue
				}
				toDelete = append(toDelete, resources.BatchOp{
					Record: resources.Record{
						TenantID: tenant,
						Kind:     roster.KindSeat,
						ID:       rec.ID,
					},
					Expected: rec.Revision,
					Delete:   true,
				})
			}
			if page.NextCursor == "" {
				break
			}
			cursor = page.NextCursor
		}

		if len(toDelete) == 0 {
			return totalDeleted, totalChunks, nil
		}
		sort.Slice(toDelete, func(i, j int) bool {
			return toDelete[i].Record.ID < toDelete[j].Record.ID
		})
		chunks, err := splitBatchOps(tenant, roster.KindSeat, toDelete)
		if err != nil {
			return totalDeleted, totalChunks, err
		}
		var conflict bool
		for _, chunk := range chunks {
			if _, perr := resources.ApplyChunkedBatch(ctx, h.Store, tenant, roster.KindSeat, chunk); perr != nil {
				if errors.Is(perr, resources.ErrConflict) {
					conflict = true
					break
				}
				return totalDeleted, totalChunks, perr
			}
			totalDeleted += len(chunk)
			totalChunks++
		}
		if !conflict {
			return totalDeleted, totalChunks, nil
		}
	}
	return totalDeleted, totalChunks, resources.ErrConflict
}
