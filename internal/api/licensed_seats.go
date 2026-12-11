package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

const (
	maxSingleLicensedSeatBodyBytes = 64 << 10
	maxBulkLicensedSeatsBodyBytes  = 16 << 20
	maxBulkLicensedSeats           = 20_000
	licensedSeatBatchChunkSize     = 1_000
)

type bulkLicensedSeatsRequest struct {
	Seats []usageledger.LicensedSeat `json:"seats"`
}

type bulkLicensedSeatRowError struct {
	Index  int    `json:"index"`
	SeatID string `json:"seat_id,omitempty"`
	Error  string `json:"error"`
}

type bulkLicensedSeatsResponse struct {
	Total   int                        `json:"total"`
	Created int                        `json:"created"`
	Updated int                        `json:"updated"`
	Failed  int                        `json:"failed"`
	Errors  []bulkLicensedSeatRowError `json:"errors,omitempty"`
}

// ListLicensedSeats lists tenant licensed-seat roster resources. Admin only so
// unsalted seat_<sha256(principal)> IDs cannot act as a deanonymization oracle
// for RoleFinOpsViewer callers.
// GET /api/v1/usage/licensed-seats
func (h *UsageHandler) ListLicensedSeats(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.requireFinOpsAdmin(w, r)
	if !ok {
		return
	}
	activeFilter, err := parseOptionalActiveQuery(r)
	if err != nil {
		usageQueryError(w, r, err.Error())
		return
	}
	records, err := h.Store.List(r.Context(), tenant, usageledger.KindLicensedSeat)
	if err != nil {
		writeFinOpsResourceError(w, r, err, "licensed seat")
		return
	}
	if activeFilter != nil {
		records = filterLicensedSeatRecordsByActive(records, *activeFilter)
	}
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusOK, records)
}

func parseOptionalActiveQuery(r *http.Request) (*bool, error) {
	q := r.URL.Query()
	for k := range q {
		if k != "active" {
			return nil, fmt.Errorf("unknown query parameter %q", k)
		}
	}
	raw := q.Get("active")
	if raw == "" {
		return nil, nil
	}
	if raw != "true" && raw != "false" {
		return nil, errors.New("active must be true or false")
	}
	v, err := strconv.ParseBool(raw)
	if err != nil {
		return nil, errors.New("active must be true or false")
	}
	return &v, nil
}

func filterLicensedSeatRecordsByActive(records []resources.Record, active bool) []resources.Record {
	out := make([]resources.Record, 0, len(records))
	for _, rec := range records {
		seat, err := usageledger.DecodeLicensedSeat(rec.ID, rec.Spec)
		if err == nil && seat.Active == active {
			out = append(out, rec)
		}
	}
	return out
}

// GetLicensedSeat returns a single tenant licensed-seat resource and its ETag.
// GET /api/v1/usage/licensed-seats/{id}
func (h *UsageHandler) GetLicensedSeat(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.requireFinOpsAdmin(w, r)
	if !ok {
		return
	}
	id := idParam(r)
	if id == "" {
		Error(w, r, http.StatusNotFound, "NOT_FOUND", "licensed seat not found")
		return
	}
	rec, err := h.Store.Get(r.Context(), tenant, usageledger.KindLicensedSeat, id)
	if err != nil {
		writeFinOpsResourceError(w, r, err, "licensed seat")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("ETag", fmt.Sprintf("\"%d\"", rec.Revision))
	JSON(w, http.StatusOK, rec)
}

// PutLicensedSeats handles both single-seat upsert (PUT /usage/licensed-seats/{id}
// with If-Match CAS) and bulk roster sync (PUT /usage/licensed-seats with up to
// 20,000 seats using resources.BatchPutter when supported, falling back to Put).
func (h *UsageHandler) PutLicensedSeats(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.requireFinOpsAdmin(w, r)
	if !ok {
		return
	}
	if id := idParam(r); id != "" {
		h.putSingleLicensedSeat(w, r, tenant, id)
		return
	}
	h.putBulkLicensedSeats(w, r, tenant)
}

func (h *UsageHandler) putSingleLicensedSeat(w http.ResponseWriter, r *http.Request, tenant, id string) {
	expected, err := revision(r)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REVISION", "If-Match must be a revision")
		return
	}
	payload, err := io.ReadAll(io.LimitReader(r.Body, maxSingleLicensedSeatBodyBytes+1))
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "could not read JSON body")
		return
	}
	if len(payload) > maxSingleLicensedSeatBodyBytes {
		Error(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", fmt.Sprintf("request body exceeds %d bytes", maxSingleLicensedSeatBodyBytes))
		return
	}
	seat, err := usageledger.DecodeLicensedSeat(id, payload)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", err.Error())
		return
	}
	if seat.UpdatedAt.IsZero() {
		seat.UpdatedAt = h.now()
	}
	normalized, err := json.Marshal(seat)
	if err != nil {
		Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "could not encode licensed seat")
		return
	}
	rec, err := h.Store.Put(r.Context(), resources.Record{
		TenantID: tenant,
		Kind:     usageledger.KindLicensedSeat,
		ID:       id,
		Spec:     normalized,
	}, expected)
	if err != nil {
		writeFinOpsResourceError(w, r, err, "licensed seat")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("ETag", fmt.Sprintf("\"%d\"", rec.Revision))
	JSON(w, http.StatusOK, rec)
}

func (h *UsageHandler) putBulkLicensedSeats(w http.ResponseWriter, r *http.Request, tenant string) {
	req, err := decodeBulkLicensedSeatsRequest(w, r)
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			Error(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", fmt.Sprintf("bulk request exceeds %d bytes", maxBulkLicensedSeatsBodyBytes))
			return
		}
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", err.Error())
		return
	}
	existingRev, err := loadExistingSeatRevisions(r.Context(), h.Store, tenant)
	if err != nil {
		writeFinOpsResourceError(w, r, err, "licensed seat")
		return
	}
	items, err := stageBulkLicensedSeats(tenant, req.Seats, existingRev, h.now())
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", err.Error())
		return
	}
	resp, err := applyBulkLicensedSeats(r.Context(), h.Store, items)
	if err != nil {
		writeFinOpsResourceError(w, r, err, "licensed seat")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusOK, resp)
}

func decodeBulkLicensedSeatsRequest(w http.ResponseWriter, r *http.Request) (bulkLicensedSeatsRequest, error) {
	var req bulkLicensedSeatsRequest
	limited := http.MaxBytesReader(w, r.Body, maxBulkLicensedSeatsBodyBytes)
	dec := json.NewDecoder(limited)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return req, err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return req, errors.New("request body must contain a single JSON object")
	}
	if len(req.Seats) == 0 || len(req.Seats) > maxBulkLicensedSeats {
		return req, fmt.Errorf("seats must contain between 1 and %d entries", maxBulkLicensedSeats)
	}
	return req, nil
}

func loadExistingSeatRevisions(ctx context.Context, store resources.Store, tenant string) (map[string]uint64, error) {
	recs, err := store.List(ctx, tenant, usageledger.KindLicensedSeat)
	if err != nil {
		return nil, err
	}
	revs := make(map[string]uint64, len(recs))
	for _, rec := range recs {
		if rec.TenantID == tenant && rec.Kind == usageledger.KindLicensedSeat {
			revs[rec.ID] = rec.Revision
		}
	}
	return revs, nil
}

func stageBulkLicensedSeats(tenant string, seats []usageledger.LicensedSeat, existingRev map[string]uint64, now time.Time) ([]resources.BatchPutItem, error) {
	seen := make(map[string]struct{}, len(seats))
	items := make([]resources.BatchPutItem, 0, len(seats))
	for i, seat := range seats {
		if err := seat.Validate(); err != nil {
			return nil, fmt.Errorf("seats[%d]: %v", i, err)
		}
		seatID := usageledger.SeatResourceID(seat.PrincipalID)
		if seatID == "" {
			return nil, fmt.Errorf("seats[%d]: invalid principal_id", i)
		}
		if _, dup := seen[seatID]; dup {
			return nil, fmt.Errorf("seats[%d]: duplicate principal_id in bulk request", i)
		}
		seen[seatID] = struct{}{}
		if seat.UpdatedAt.IsZero() {
			seat.UpdatedAt = now
		}
		raw, err := json.Marshal(seat)
		if err != nil {
			return nil, fmt.Errorf("seats[%d]: encode failed", i)
		}
		items = append(items, resources.BatchPutItem{
			Record: resources.Record{
				TenantID: tenant,
				Kind:     usageledger.KindLicensedSeat,
				ID:       seatID,
				Spec:     raw,
			},
			Expected: existingRev[seatID],
		})
	}
	return items, nil
}

func applyBulkLicensedSeats(ctx context.Context, store resources.Store, items []resources.BatchPutItem) (bulkLicensedSeatsResponse, error) {
	resp := bulkLicensedSeatsResponse{Total: len(items)}
	if bp, ok := store.(resources.BatchPutter); ok {
		for start := 0; start < len(items); start += licensedSeatBatchChunkSize {
			end := start + licensedSeatBatchChunkSize
			if end > len(items) {
				end = len(items)
			}
			chunk := items[start:end]
			results, err := bp.PutBatch(ctx, chunk)
			if err != nil {
				return resp, err
			}
			if len(results) != len(chunk) {
				return resp, errors.New("batch putter returned mismatched result count")
			}
			accumulateBulkSeatResults(&resp, start, chunk, results)
		}
		return resp, nil
	}
	for i, item := range items {
		_, err := store.Put(ctx, item.Record, item.Expected)
		recordBulkSeatOutcome(&resp, i, item, err)
	}
	return resp, nil
}

func accumulateBulkSeatResults(resp *bulkLicensedSeatsResponse, offset int, chunk []resources.BatchPutItem, results []resources.BatchPutResult) {
	for i, res := range results {
		recordBulkSeatOutcome(resp, offset+i, chunk[i], res.Err)
	}
}

func recordBulkSeatOutcome(resp *bulkLicensedSeatsResponse, idx int, item resources.BatchPutItem, err error) {
	if err == nil {
		if item.Expected == 0 {
			resp.Created++
		} else {
			resp.Updated++
		}
		return
	}
	resp.Failed++
	msg := "store write failed"
	if errors.Is(err, resources.ErrConflict) {
		msg = "revision conflict"
	}
	resp.Errors = append(resp.Errors, bulkLicensedSeatRowError{
		Index:  idx,
		SeatID: item.Record.ID,
		Error:  msg,
	})
}

// DeleteLicensedSeat deletes a tenant licensed-seat resource with required
// If-Match CAS revision.
// DELETE /api/v1/usage/licensed-seats/{id}
func (h *UsageHandler) DeleteLicensedSeat(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.requireFinOpsAdmin(w, r)
	if !ok {
		return
	}
	id := idParam(r)
	if id == "" {
		Error(w, r, http.StatusNotFound, "NOT_FOUND", "licensed seat not found")
		return
	}
	expected, err := revision(r)
	if err != nil || expected == 0 {
		Error(w, r, http.StatusPreconditionRequired, "REVISION_REQUIRED", "If-Match revision required")
		return
	}
	if err := h.Store.Delete(r.Context(), tenant, usageledger.KindLicensedSeat, id, expected); err != nil {
		writeFinOpsResourceError(w, r, err, "licensed seat")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
