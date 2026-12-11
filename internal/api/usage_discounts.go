package api

import (
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/pricecatalog"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

const maxContractDiscountBodyBytes = 64 << 10

// ListDiscounts lists the tenant's contract-discount resources.
// GET /api/v1/usage/discounts
func (h *UsageHandler) ListDiscounts(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.requireFinOpsReader(w, r, models.RoleAdmin, models.RoleDeployer, models.RoleFinOpsViewer)
	if !ok {
		return
	}
	records, err := h.Store.List(r.Context(), tenant, pricecatalog.KindContractDiscount)
	if err != nil {
		writeFinOpsResourceError(w, r, err, "contract discount")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusOK, records)
}

// GetDiscount returns one tenant contract-discount resource with its ETag.
// GET /api/v1/usage/discounts/{id}
func (h *UsageHandler) GetDiscount(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.requireFinOpsReader(w, r, models.RoleAdmin, models.RoleDeployer, models.RoleFinOpsViewer)
	if !ok {
		return
	}
	id := idParam(r)
	if id == "" {
		Error(w, r, http.StatusNotFound, "NOT_FOUND", "contract discount not found")
		return
	}
	rec, err := h.Store.Get(r.Context(), tenant, pricecatalog.KindContractDiscount, id)
	if err != nil {
		writeFinOpsResourceError(w, r, err, "contract discount")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("ETag", fmt.Sprintf("\"%d\"", rec.Revision))
	JSON(w, http.StatusOK, rec)
}

// PutDiscount creates or updates a tenant contract-discount resource using
// strong If-Match CAS preconditions and invalidates the QuotaHost cache.
// PUT /api/v1/usage/discounts/{id}
func (h *UsageHandler) PutDiscount(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.requireFinOpsAdmin(w, r)
	if !ok {
		return
	}
	id := idParam(r)
	if id == "" {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "contract discount id is required")
		return
	}
	expected, err := revision(r)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REVISION", "If-Match must be a revision")
		return
	}
	payload, err := io.ReadAll(io.LimitReader(r.Body, maxContractDiscountBodyBytes+1))
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "could not read JSON body")
		return
	}
	if len(payload) > maxContractDiscountBodyBytes {
		Error(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", fmt.Sprintf("request body exceeds %d bytes", maxContractDiscountBodyBytes))
		return
	}
	if _, err := pricecatalog.DecodeContractDiscount(id, payload); err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", err.Error())
		return
	}
	rec, err := h.Store.Put(r.Context(), resources.Record{
		TenantID: tenant,
		Kind:     pricecatalog.KindContractDiscount,
		ID:       id,
		Spec:     payload,
	}, expected)
	if err != nil {
		writeFinOpsResourceError(w, r, err, "contract discount")
		return
	}
	if h.Quota != nil {
		h.Quota.InvalidateContractDiscounts(tenant)
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("ETag", fmt.Sprintf("\"%d\"", rec.Revision))
	JSON(w, http.StatusOK, rec)
}

// DeleteDiscount deletes a tenant contract-discount resource with required
// If-Match CAS revision and invalidates the QuotaHost cache.
// DELETE /api/v1/usage/discounts/{id}
func (h *UsageHandler) DeleteDiscount(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.requireFinOpsAdmin(w, r)
	if !ok {
		return
	}
	id := idParam(r)
	if id == "" {
		Error(w, r, http.StatusNotFound, "NOT_FOUND", "contract discount not found")
		return
	}
	expected, err := revision(r)
	if err != nil || expected == 0 {
		Error(w, r, http.StatusPreconditionRequired, "REVISION_REQUIRED", "If-Match revision required")
		return
	}
	if err := h.Store.Delete(r.Context(), tenant, pricecatalog.KindContractDiscount, id, expected); err != nil {
		writeFinOpsResourceError(w, r, err, "contract discount")
		return
	}
	if h.Quota != nil {
		h.Quota.InvalidateContractDiscounts(tenant)
	}
	w.WriteHeader(http.StatusNoContent)
}

func writeFinOpsResourceError(w http.ResponseWriter, r *http.Request, err error, label string) {
	switch {
	case errors.Is(err, resources.ErrNotFound):
		Error(w, r, http.StatusNotFound, "NOT_FOUND", label+" not found")
	case errors.Is(err, resources.ErrConflict):
		Error(w, r, http.StatusConflict, "REVISION_CONFLICT", "resource revision changed")
	default:
		Error(w, r, http.StatusServiceUnavailable, "RESOURCE_STORE_UNAVAILABLE", label+" store unavailable")
	}
}
