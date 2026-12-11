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
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

const (
	MaxBulkAdjustmentBodyBytes  = 16 << 20
	maxBulkAdjustmentBodyBytes  = MaxBulkAdjustmentBodyBytes
	maxBulkAdjustmentItems      = 20000
	maxStoredBulkResultBytes    = 512 << 10
	maxBulkIdempotencyKeyBytes  = 128
	maxBulkAdjustmentReasonLen  = 256
	maxBulkAdjustmentExpiryDays = 100 * 365 * 86400

	// MaxBulkControlBodyBytes caps POST /adjustments:bulk and
	// POST /usage/licensed-roster:sync payloads at 32 MiB to support 20,000+
	// seat / principal updates while bounding single-request RAM.
	MaxBulkControlBodyBytes int64 = 32 << 20

	// MaxBulkAdjustmentItems caps one override-group bulk budget adjustment request.
	MaxBulkAdjustmentItems = 25000

	// BulkAdjustmentChunkSize bounds each transactional storage chunk well under
	// Cloud Firestore's 500-write transaction ceiling.
	BulkAdjustmentChunkSize = resources.MaxBatchChunkOps
)

// Bulk adjustment mutation modes for BulkBudgetAdjustmentsRequest.
const (
	BulkAdjustmentModeReplace = "replace"
	BulkAdjustmentModeTopUp   = "top_up"
	BulkAdjustmentModeDelete  = "delete"
)

// BulkAdjustmentRequest is the request payload for POST /api/v1/budgets/{id}/adjustments:bulk.
type BulkAdjustmentRequest struct {
	IdempotencyKey   string               `json:"idempotency_key"`
	DryRun           bool                 `json:"dry_run,omitempty"`
	Mode             string               `json:"mode"`
	Unit             string               `json:"unit"`
	Currency         string               `json:"currency,omitempty"`
	WindowID         string               `json:"window_id,omitempty"`
	Model            string               `json:"model,omitempty"`
	ExpiresAt        *time.Time           `json:"expires_at,omitempty"`
	ExpiresInSeconds *int64               `json:"expires_in_seconds,omitempty"`
	Reason           string               `json:"reason,omitempty"`
	Items            []BulkAdjustmentItem `json:"items"`
}

// BulkAdjustmentItem represents one row inside a BulkAdjustmentRequest.
type BulkAdjustmentItem struct {
	PrincipalID string `json:"principal_id,omitempty"`
	ScopeKey    string `json:"scope_key,omitempty"`
	Amount      string `json:"amount"`
	EntryID     string `json:"entry_id,omitempty"`
	ExpectedRev uint64 `json:"expected_revision,omitempty"`
}

// BulkAdjustmentRowResponse extends BulkAdjustmentRowResult with the written
// record revision for HTTP callers.
type BulkAdjustmentRowResponse struct {
	budgets.BulkAdjustmentRowResult
	Revision uint64 `json:"revision,omitempty"`
}

// BulkAdjustmentResponse is returned by POST /api/v1/budgets/{id}/adjustments:bulk.
type BulkAdjustmentResponse struct {
	ID               string                      `json:"id"`
	BudgetID         string                      `json:"budget_id"`
	IdempotencyKey   string                      `json:"idempotency_key"`
	RequestSHA256    string                      `json:"request_sha256"`
	DryRun           bool                        `json:"dry_run,omitempty"`
	Replayed         bool                        `json:"replayed,omitempty"`
	ResultsTruncated bool                        `json:"results_truncated,omitempty"`
	CreatedBy        string                      `json:"created_by,omitempty"`
	CreatedAt        time.Time                   `json:"created_at"`
	Total            int                         `json:"total"`
	Applied          int                         `json:"applied"`
	Failed           int                         `json:"failed"`
	Valid            int                         `json:"valid,omitempty"`
	Invalid          int                         `json:"invalid,omitempty"`
	Results          []BulkAdjustmentRowResponse `json:"results,omitempty"`
}

type validatedBulkHeader struct {
	idempotencyKey string
	mode           string
	unit           string
	currency       string
	windowID       string
	model          string
	expiresAt      *time.Time
	reason         string
	grantedBy      string
	requestSHA256  string
	now            time.Time
}

type stagedBulkRow struct {
	rowIdx        int
	scopeKey      string
	principalID   string
	amount        string
	entryID       string
	adjID         string
	expectedRev   uint64
	hasExpRev     bool
	parsedSuccess bool
	rowError      string
	entry         budgets.AdjustmentEntry
}

func (c *budgetAdjustmentsController) bulkAdjustBudget(w http.ResponseWriter, r *http.Request) {
	if !c.h.requireBudgetAdministrator(w, r) {
		return
	}
	tenant, ok := c.h.tenant(w, r)
	if !ok {
		return
	}
	budgetID := idParam(r)

	req, err := decodeBulkAdjustmentRequest(w, r)
	if err != nil {
		writeBulkDecodeError(w, r, err)
		return
	}

	target, err := c.loadTarget(r.Context(), tenant, budgets.AdjustmentTargetBudget, budgetID)
	if err != nil {
		writeAdjustmentTargetError(w, r, err)
		return
	}

	hdr, err := c.validateBulkHeader(r, budgetID, target, req)
	if err != nil {
		budgetFieldError(w, r, err)
		return
	}

	if !req.DryRun {
		if replayed, ok, rerr := c.checkBulkIdempotency(r.Context(), tenant, budgetID, hdr); rerr != nil {
			if errors.Is(rerr, errBulkIdempotencyConflict) {
				Error(w, r, http.StatusConflict, "IDEMPOTENCY_CONFLICT", "idempotency_key was already used with a different request payload")
				return
			}
			budgetStoreError(w, r, rerr)
			return
		} else if ok {
			JSON(w, http.StatusOK, replayed)
			return
		}
	}

	existingByID, err := c.loadExistingAdjustmentsMap(r.Context(), tenant, budgetID)
	if err != nil {
		budgetStoreError(w, r, err)
		return
	}

	rows := c.stageBulkRows(tenant, budgetID, target, hdr, req.Items)
	if req.DryRun {
		resp := evaluateBulkDryRun(budgetID, hdr, rows, existingByID)
		JSON(w, http.StatusOK, resp)
		return
	}

	resp, err := c.applyBulkRows(r.Context(), tenant, budgetID, hdr, rows, existingByID)
	if err != nil {
		if errors.Is(err, errBulkIdempotencyConflict) {
			Error(w, r, http.StatusConflict, "IDEMPOTENCY_CONFLICT", "idempotency_key was already used with a different request payload")
			return
		}
		budgetStoreError(w, r, err)
		return
	}
	JSON(w, http.StatusOK, resp)
}

var errBulkIdempotencyConflict = errors.New("bulk adjustment idempotency conflict")

func decodeBulkAdjustmentRequest(w http.ResponseWriter, r *http.Request) (BulkAdjustmentRequest, error) {
	var req BulkAdjustmentRequest
	limited := http.MaxBytesReader(w, r.Body, maxBulkAdjustmentBodyBytes)
	body, err := io.ReadAll(limited)
	if err != nil {
		return req, err
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return req, err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return req, fmt.Errorf("request body must contain a single JSON object")
	}
	return req, nil
}

func writeBulkDecodeError(w http.ResponseWriter, r *http.Request, err error) {
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		Error(w, r, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", fmt.Sprintf("bulk request exceeds %d bytes", maxBulkAdjustmentBodyBytes))
		return
	}
	Error(w, r, http.StatusBadRequest, "INVALID_JSON", err.Error())
}

// BulkBudgetAdjustmentsRequest submits up to 25,000 per-principal or per-actor
// adjustment mutations in one control-plane call, executed server-side in
// bounded transactional chunks.
type BulkBudgetAdjustmentsRequest struct {
	BatchID string                     `json:"batch_id,omitempty"`
	Mode    string                     `json:"mode"`
	Items   []BulkBudgetAdjustmentItem `json:"items"`
}

// BulkBudgetAdjustmentItem describes one target scope's replacement entries,
// idempotent top-up grant, or deletion in a bulk request.
type BulkBudgetAdjustmentItem struct {
	ScopeKey         string                    `json:"scope_key"`
	PrincipalID      string                    `json:"principal_id,omitempty"`
	Entries          []budgets.AdjustmentEntry `json:"entries,omitzero"`
	EntryID          string                    `json:"entry_id,omitempty"`
	Amount           string                    `json:"amount,omitempty"`
	Unit             string                    `json:"unit,omitempty"`
	Currency         string                    `json:"currency,omitempty"`
	Model            string                    `json:"model,omitempty"`
	WindowID         string                    `json:"window_id,omitempty"`
	WindowStart      *time.Time                `json:"window_start,omitempty"`
	ExpiresAt        *time.Time                `json:"expires_at,omitempty"`
	ExpiresInSeconds int64                     `json:"expires_in_seconds,omitempty"`
	Reason           string                    `json:"reason,omitempty"`
}

// BulkBudgetAdjustmentsReceipt returns a bounded summary (< 2 KiB) of one bulk
// budget adjustment operation rather than echoing 20K+ resource records.
type BulkBudgetAdjustmentsReceipt struct {
	BatchID           string `json:"batch_id,omitempty"`
	TargetKind        string `json:"target_kind"`
	TargetID          string `json:"target_id"`
	Mode              string `json:"mode"`
	Total             int    `json:"total"`
	Applied           int    `json:"applied"`
	SkippedIdempotent int    `json:"skipped_idempotent"`
	SkippedMissing    int    `json:"skipped_missing"`
	Chunks            int    `json:"chunks"`
	ChunkSize         int    `json:"chunk_size"`
}

func (c *budgetAdjustmentsController) bulkGroup(w http.ResponseWriter, r *http.Request) {
	c.bulk(w, r, budgets.AdjustmentTargetOverrideGroup, chi.URLParam(r, "group"))
}

type preparedBulkReplace struct {
	record resources.Record
}

type preparedBulkTopUp struct {
	adjID             string
	scopeKey          string
	entry             budgets.AdjustmentEntry
	explicitExpiresAt bool
}

type preparedBulkDelete struct {
	adjID string
}

type preparedBulkPlan struct {
	replaces []preparedBulkReplace
	topUps   []preparedBulkTopUp
	deletes  []preparedBulkDelete
}

func (c *budgetAdjustmentsController) bulk(w http.ResponseWriter, r *http.Request, targetKind, targetID string) {
	if !c.h.requireBudgetAdministrator(w, r) {
		return
	}
	tenant, ok := c.h.tenant(w, r)
	if !ok {
		return
	}
	target, err := c.loadTarget(r.Context(), tenant, targetKind, targetID)
	if err != nil {
		writeAdjustmentTargetError(w, r, err)
		return
	}
	req, batchID, mode, ok := parseBulkAdjustmentsRequest(w, r)
	if !ok {
		return
	}
	now := c.h.now().UTC()
	var grantedBy string
	if identity := GetWIFIdentity(r.Context()); identity != nil {
		grantedBy = boundedPrintable(identity.PrincipalID, 256)
	}
	plan, ok := c.prepareBulkPlan(w, r, tenant, targetKind, targetID, target, req, batchID, mode, grantedBy, now)
	if !ok {
		return
	}

	defer c.cache.Invalidate(tenant)

	receipt := BulkBudgetAdjustmentsReceipt{
		BatchID:    batchID,
		TargetKind: targetKind,
		TargetID:   targetID,
		Mode:       mode,
		Total:      len(req.Items),
		ChunkSize:  BulkAdjustmentChunkSize,
	}
	switch mode {
	case BulkAdjustmentModeReplace:
		if !c.applyBulkReplace(w, r, tenant, plan.replaces, &receipt) {
			return
		}
	case BulkAdjustmentModeTopUp:
		if !c.applyBulkTopUps(w, r, tenant, targetKind, targetID, plan.topUps, &receipt) {
			return
		}
	case BulkAdjustmentModeDelete:
		if !c.applyBulkDeletes(w, r, tenant, plan.deletes, &receipt) {
			return
		}
	}
	JSON(w, http.StatusOK, receipt)
}

func parseBulkAdjustmentsRequest(w http.ResponseWriter, r *http.Request) (BulkBudgetAdjustmentsRequest, string, string, bool) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, MaxBulkControlBodyBytes+1))
	var maxBytesErr *http.MaxBytesError
	if errors.As(err, &maxBytesErr) || int64(len(raw)) > MaxBulkControlBodyBytes {
		Error(w, r, http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", fmt.Sprintf("request body exceeds %d bytes", MaxBulkControlBodyBytes))
		return BulkBudgetAdjustmentsRequest{}, "", "", false
	}
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "bounded JSON required")
		return BulkBudgetAdjustmentsRequest{}, "", "", false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "JSON object required")
		return BulkBudgetAdjustmentsRequest{}, "", "", false
	}
	if err := modelapi.ValidateJSON(trimmed); err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", err.Error())
		return BulkBudgetAdjustmentsRequest{}, "", "", false
	}
	var req BulkBudgetAdjustmentsRequest
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		budgetFieldError(w, r, err)
		return BulkBudgetAdjustmentsRequest{}, "", "", false
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "trailing JSON data")
		return BulkBudgetAdjustmentsRequest{}, "", "", false
	}
	batchID, mode, ok := validateBulkAdjustmentsHeader(w, r, req)
	return req, batchID, mode, ok
}

func validateBulkAdjustmentsHeader(w http.ResponseWriter, r *http.Request, req BulkBudgetAdjustmentsRequest) (string, string, bool) {
	batchID := strings.TrimSpace(req.BatchID)
	if req.BatchID != "" {
		bp := boundedPrintable(batchID, 128)
		if bp == "" {
			budgetFieldError(w, r, withField("batch_id", fmt.Errorf("batch_id must be bounded printable text (<= 128 chars)")))
			return "", "", false
		}
		batchID = bp
	}
	mode := strings.TrimSpace(req.Mode)
	switch mode {
	case BulkAdjustmentModeReplace, BulkAdjustmentModeTopUp, BulkAdjustmentModeDelete:
	default:
		budgetFieldError(w, r, withField("mode", fmt.Errorf("mode must be replace, top_up, or delete")))
		return "", "", false
	}
	if len(req.Items) == 0 {
		budgetFieldError(w, r, withField("items", fmt.Errorf("at least 1 item is required")))
		return "", "", false
	}
	if len(req.Items) > MaxBulkAdjustmentItems {
		budgetFieldError(w, r, withField("items", fmt.Errorf("at most %d items permitted per bulk request", MaxBulkAdjustmentItems)))
		return "", "", false
	}
	return batchID, mode, true
}

func (c *budgetAdjustmentsController) prepareBulkPlan(w http.ResponseWriter, r *http.Request, tenant, targetKind, targetID string, target adjustmentTargetSpec, req BulkBudgetAdjustmentsRequest, batchID, mode, grantedBy string, now time.Time) (preparedBulkPlan, bool) {
	var plan preparedBulkPlan
	switch mode {
	case BulkAdjustmentModeReplace:
		plan.replaces = make([]preparedBulkReplace, 0, len(req.Items))
	case BulkAdjustmentModeTopUp:
		plan.topUps = make([]preparedBulkTopUp, 0, len(req.Items))
	case BulkAdjustmentModeDelete:
		plan.deletes = make([]preparedBulkDelete, 0, len(req.Items))
	}

	seenScopes := make(map[string]struct{}, len(req.Items))
	for i, item := range req.Items {
		itemPrefix := fmt.Sprintf("items/%d", i)
		normScope, serr := normalizeBudgetScopeKey(target.refBudget, item.ScopeKey)
		if serr != nil {
			budgetFieldError(w, r, withField(itemPrefix+"/scope_key", serr))
			return preparedBulkPlan{}, false
		}
		if _, dup := seenScopes[normScope]; dup {
			budgetFieldError(w, r, withField(itemPrefix+"/scope_key", fmt.Errorf("duplicate normalized scope_key %q in bulk request", normScope)))
			return preparedBulkPlan{}, false
		}
		seenScopes[normScope] = struct{}{}
		adjID := budgets.AdjustmentResourceID(targetKind, targetID, normScope)

		switch mode {
		case BulkAdjustmentModeReplace:
			rep, ok := c.prepareBulkReplaceItem(w, r, tenant, targetKind, targetID, target, itemPrefix, adjID, normScope, item, grantedBy, now)
			if !ok {
				return preparedBulkPlan{}, false
			}
			plan.replaces = append(plan.replaces, rep)
		case BulkAdjustmentModeTopUp:
			tu, ok := c.prepareBulkTopUpItem(w, r, tenant, batchID, targetKind, targetID, target, itemPrefix, adjID, normScope, item, grantedBy, now)
			if !ok {
				return preparedBulkPlan{}, false
			}
			plan.topUps = append(plan.topUps, tu)
		case BulkAdjustmentModeDelete:
			del, ok := prepareBulkDeleteItem(w, r, itemPrefix, adjID, item)
			if !ok {
				return preparedBulkPlan{}, false
			}
			plan.deletes = append(plan.deletes, del)
		}
	}
	return plan, true
}

func (c *budgetAdjustmentsController) prepareBulkReplaceItem(w http.ResponseWriter, r *http.Request, tenant, targetKind, targetID string, target adjustmentTargetSpec, itemPrefix, adjID, normScope string, item BulkBudgetAdjustmentItem, grantedBy string, now time.Time) (preparedBulkReplace, bool) {
	if item.Entries == nil {
		budgetFieldError(w, r, withField(itemPrefix+"/entries", fmt.Errorf("entries array is required for mode=replace")))
		return preparedBulkReplace{}, false
	}
	if hasBulkTopUpFields(item) {
		budgetFieldError(w, r, withField(itemPrefix, fmt.Errorf("top-up fields apply only to mode=top_up")))
		return preparedBulkReplace{}, false
	}
	adj := budgets.Adjustment{
		ID:          adjID,
		TargetKind:  targetKind,
		TargetID:    targetID,
		ScopeKey:    normScope,
		PrincipalID: item.PrincipalID,
		Entries:     make([]budgets.AdjustmentEntry, len(item.Entries)),
	}
	copy(adj.Entries, item.Entries)
	for j := range adj.Entries {
		if adj.Entries[j].GrantedBy == "" && grantedBy != "" {
			adj.Entries[j].GrantedBy = grantedBy
		}
		if adj.Entries[j].CreatedAt.IsZero() {
			adj.Entries[j].CreatedAt = now
		}
	}
	if err := validateBulkAdjustmentAgainstTarget(adj, target.members, target.refBudget); err != nil {
		budgetFieldError(w, r, withField(itemPrefix, err))
		return preparedBulkReplace{}, false
	}
	if err := c.validateEntriesAgainstTarget(tenant, target, adj.Entries); err != nil {
		budgetFieldError(w, r, withField(itemPrefix, err))
		return preparedBulkReplace{}, false
	}
	spec, merr := json.Marshal(adj)
	if merr != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", merr.Error())
		return preparedBulkReplace{}, false
	}
	return preparedBulkReplace{
		record: resources.Record{
			TenantID: tenant,
			Kind:     budgets.KindAdjustment,
			ID:       adjID,
			Spec:     spec,
		},
	}, true
}

func (c *budgetAdjustmentsController) prepareBulkTopUpItem(w http.ResponseWriter, r *http.Request, tenant, batchID, targetKind, targetID string, target adjustmentTargetSpec, itemPrefix, adjID, normScope string, item BulkBudgetAdjustmentItem, grantedBy string, now time.Time) (preparedBulkTopUp, bool) {
	if item.Entries != nil {
		budgetFieldError(w, r, withField(itemPrefix+"/entries", fmt.Errorf("entries apply only to mode=replace")))
		return preparedBulkTopUp{}, false
	}
	if item.PrincipalID != "" && boundedPrintable(item.PrincipalID, 1024) == "" {
		budgetFieldError(w, r, withField(itemPrefix+"/principal_id", fmt.Errorf("principal_id must be bounded printable text")))
		return preparedBulkTopUp{}, false
	}
	entry, explicitExp, ferr := buildBulkTopUpEntry(c, tenant, batchID, normScope, target, itemPrefix, item, grantedBy, now)
	if ferr != nil {
		budgetFieldError(w, r, ferr)
		return preparedBulkTopUp{}, false
	}
	probe := budgets.Adjustment{
		ID:          adjID,
		TargetKind:  targetKind,
		TargetID:    targetID,
		ScopeKey:    normScope,
		PrincipalID: strings.TrimSpace(item.PrincipalID),
		Entries:     []budgets.AdjustmentEntry{entry},
	}
	if err := validateBulkAdjustmentAgainstTarget(probe, target.members, target.refBudget); err != nil {
		budgetFieldError(w, r, withField(itemPrefix, err))
		return preparedBulkTopUp{}, false
	}
	return preparedBulkTopUp{
		adjID:             adjID,
		scopeKey:          normScope,
		entry:             entry,
		explicitExpiresAt: explicitExp,
	}, true
}

func prepareBulkDeleteItem(w http.ResponseWriter, r *http.Request, itemPrefix, adjID string, item BulkBudgetAdjustmentItem) (preparedBulkDelete, bool) {
	if item.Entries != nil {
		budgetFieldError(w, r, withField(itemPrefix+"/entries", fmt.Errorf("entries apply only to mode=replace")))
		return preparedBulkDelete{}, false
	}
	if hasBulkTopUpFields(item) {
		budgetFieldError(w, r, withField(itemPrefix, fmt.Errorf("top-up fields apply only to mode=top_up")))
		return preparedBulkDelete{}, false
	}
	if item.PrincipalID != "" {
		budgetFieldError(w, r, withField(itemPrefix+"/principal_id", fmt.Errorf("principal_id applies only to replace or top_up")))
		return preparedBulkDelete{}, false
	}
	return preparedBulkDelete{adjID: adjID}, true
}

func (c *budgetAdjustmentsController) applyBulkReplace(w http.ResponseWriter, r *http.Request, tenant string, replaces []preparedBulkReplace, receipt *BulkBudgetAdjustmentsReceipt) bool {
	ops := make([]resources.BatchOp, len(replaces))
	for i, p := range replaces {
		ops[i] = resources.BatchOp{Record: p.record, Unconditional: true}
	}
	chunks, cerr := splitBatchOps(tenant, budgets.KindAdjustment, ops)
	if cerr != nil {
		budgetFieldError(w, r, cerr)
		return false
	}
	for _, chunk := range chunks {
		if _, perr := resources.ApplyChunkedBatch(r.Context(), c.h.Store, tenant, budgets.KindAdjustment, chunk); perr != nil {
			budgetStoreError(w, r, perr)
			return false
		}
		receipt.Applied += len(chunk)
		receipt.Chunks++
	}
	return true
}

func (c *budgetAdjustmentsController) applyBulkTopUps(w http.ResponseWriter, r *http.Request, tenant, targetKind, targetID string, topUps []preparedBulkTopUp, receipt *BulkBudgetAdjustmentsReceipt) bool {
	const maxCASRetries = 8
	for start := 0; start < len(topUps); start += BulkAdjustmentChunkSize {
		end := start + BulkAdjustmentChunkSize
		if end > len(topUps) {
			end = len(topUps)
		}
		pending := topUps[start:end]
		var committed bool
		for attempt := 0; attempt < maxCASRetries; attempt++ {
			var stop bool
			pending, committed, stop = c.attemptBulkTopUpChunk(w, r, tenant, targetKind, targetID, pending, receipt)
			if stop {
				return false
			}
			if committed {
				break
			}
		}
		if !committed {
			budgetStoreError(w, r, resources.ErrConflict)
			return false
		}
	}
	return true
}

func (c *budgetAdjustmentsController) attemptBulkTopUpChunk(w http.ResponseWriter, r *http.Request, tenant, targetKind, targetID string, pending []preparedBulkTopUp, receipt *BulkBudgetAdjustmentsReceipt) ([]preparedBulkTopUp, bool, bool) {
	chunkOps, pendingWriteItems, chunkSkipped, stop := c.buildBulkTopUpOps(w, r, tenant, targetKind, targetID, pending)
	if stop {
		return nil, false, true
	}
	if len(chunkOps) == 0 {
		receipt.SkippedIdempotent += chunkSkipped
		return nil, true, false
	}
	subChunks, serr := splitBatchOps(tenant, budgets.KindAdjustment, chunkOps)
	if serr != nil {
		budgetFieldError(w, r, serr)
		return nil, false, true
	}
	receipt.SkippedIdempotent += chunkSkipped
	offset := 0
	for _, sub := range subChunks {
		if _, perr := resources.ApplyChunkedBatch(r.Context(), c.h.Store, tenant, budgets.KindAdjustment, sub); perr != nil {
			if errors.Is(perr, resources.ErrConflict) {
				return pendingWriteItems[offset:], false, false
			}
			budgetStoreError(w, r, perr)
			return nil, false, true
		}
		receipt.Applied += len(sub)
		receipt.Chunks++
		offset += len(sub)
	}
	return nil, true, false
}

func (c *budgetAdjustmentsController) buildBulkTopUpOps(w http.ResponseWriter, r *http.Request, tenant, targetKind, targetID string, pending []preparedBulkTopUp) ([]resources.BatchOp, []preparedBulkTopUp, int, bool) {
	var chunkOps []resources.BatchOp
	pendingWriteItems := pending[:0:0]
	var chunkSkipped int

	for _, item := range pending {
		op, skipped, stop := c.buildOneBulkTopUpOp(w, r, tenant, targetKind, targetID, item)
		if stop {
			return nil, nil, 0, true
		}
		if skipped {
			chunkSkipped++
			continue
		}
		chunkOps = append(chunkOps, op)
		pendingWriteItems = append(pendingWriteItems, item)
	}
	return chunkOps, pendingWriteItems, chunkSkipped, false
}

func (c *budgetAdjustmentsController) buildOneBulkTopUpOp(w http.ResponseWriter, r *http.Request, tenant, targetKind, targetID string, item preparedBulkTopUp) (resources.BatchOp, bool, bool) {
	var expectedRev uint64
	var adj budgets.Adjustment
	rec, gerr := c.h.Store.Get(r.Context(), tenant, budgets.KindAdjustment, item.adjID)
	switch {
	case errors.Is(gerr, resources.ErrNotFound):
		adj = budgets.Adjustment{
			ID:         item.adjID,
			TargetKind: targetKind,
			TargetID:   targetID,
			ScopeKey:   item.scopeKey,
		}
	case gerr != nil:
		budgetStoreError(w, r, gerr)
		return resources.BatchOp{}, false, true
	default:
		expectedRev = rec.Revision
		decoded, derr := budgets.DecodeAdjustment(rec.ID, rec.Spec)
		if derr == nil {
			derr = decoded.Validate()
		}
		if derr != nil || decoded.TargetKind != targetKind || decoded.TargetID != targetID {
			Error(w, r, http.StatusConflict, "BUDGETS_INVALID", fmt.Sprintf("saved adjustment %q is invalid", rec.ID))
			return resources.BatchOp{}, false, true
		}
		matched, stop := checkExistingBulkTopUpEntry(w, r, decoded.Entries, item)
		if stop {
			return resources.BatchOp{}, false, true
		}
		if matched {
			return resources.BatchOp{}, true, false
		}
		if len(decoded.Entries) >= budgets.MaxAdjustmentEntries {
			budgetFieldError(w, r, withField("entries", fmt.Errorf("scope_key %q already has the maximum %d adjustment entries", item.scopeKey, budgets.MaxAdjustmentEntries)))
			return resources.BatchOp{}, false, true
		}
		adj = decoded
	}

	adj.Entries = append(adj.Entries, item.entry)
	if verr := adj.Validate(); verr != nil {
		budgetFieldError(w, r, verr)
		return resources.BatchOp{}, false, true
	}
	spec, merr := json.Marshal(adj)
	if merr != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", merr.Error())
		return resources.BatchOp{}, false, true
	}
	return resources.BatchOp{
		Record: resources.Record{
			TenantID: tenant,
			Kind:     budgets.KindAdjustment,
			ID:       item.adjID,
			Spec:     spec,
		},
		Expected: expectedRev,
	}, false, false
}

func checkExistingBulkTopUpEntry(w http.ResponseWriter, r *http.Request, entries []budgets.AdjustmentEntry, item preparedBulkTopUp) (bool, bool) {
	for _, existing := range entries {
		if existing.ID != item.entry.ID {
			continue
		}
		if !bulkTopUpMatches(existing, item.entry, item.explicitExpiresAt) {
			Error(w, r, http.StatusConflict, "TOP_UP_CONFLICT", fmt.Sprintf("entry_id %q already exists on %s with conflicting top-up parameters", item.entry.ID, item.scopeKey))
			return false, true
		}
		return true, false
	}
	return false, false
}

func (c *budgetAdjustmentsController) applyBulkDeletes(w http.ResponseWriter, r *http.Request, tenant string, deletes []preparedBulkDelete, receipt *BulkBudgetAdjustmentsReceipt) bool {
	const maxCASRetries = 8
	for start := 0; start < len(deletes); start += BulkAdjustmentChunkSize {
		end := start + BulkAdjustmentChunkSize
		if end > len(deletes) {
			end = len(deletes)
		}
		chunkItems := deletes[start:end]
		var committed bool
		for attempt := 0; attempt < maxCASRetries; attempt++ {
			done, stop := c.attemptBulkDeleteChunk(w, r, tenant, chunkItems, receipt)
			if stop {
				return false
			}
			if done {
				committed = true
				break
			}
		}
		if !committed {
			budgetStoreError(w, r, resources.ErrConflict)
			return false
		}
	}
	return true
}

func (c *budgetAdjustmentsController) attemptBulkDeleteChunk(w http.ResponseWriter, r *http.Request, tenant string, chunkItems []preparedBulkDelete, receipt *BulkBudgetAdjustmentsReceipt) (bool, bool) {
	var chunkOps []resources.BatchOp
	var chunkMissing int
	for _, item := range chunkItems {
		rec, gerr := c.h.Store.Get(r.Context(), tenant, budgets.KindAdjustment, item.adjID)
		switch {
		case errors.Is(gerr, resources.ErrNotFound):
			chunkMissing++
		case gerr != nil:
			budgetStoreError(w, r, gerr)
			return false, true
		default:
			chunkOps = append(chunkOps, resources.BatchOp{
				Record: resources.Record{
					TenantID: tenant,
					Kind:     budgets.KindAdjustment,
					ID:       rec.ID,
				},
				Expected: rec.Revision,
				Delete:   true,
			})
		}
	}
	if len(chunkOps) == 0 {
		receipt.SkippedMissing += chunkMissing
		return true, false
	}
	if _, perr := resources.ApplyChunkedBatch(r.Context(), c.h.Store, tenant, budgets.KindAdjustment, chunkOps); perr != nil {
		if errors.Is(perr, resources.ErrConflict) {
			return false, false
		}
		budgetStoreError(w, r, perr)
		return false, true
	}
	receipt.Applied += len(chunkOps)
	receipt.SkippedMissing += chunkMissing
	receipt.Chunks++
	return true, false
}

func hasBulkTopUpFields(item BulkBudgetAdjustmentItem) bool {
	return item.EntryID != "" ||
		item.Amount != "" ||
		item.Unit != "" ||
		item.Currency != "" ||
		item.Model != "" ||
		item.WindowID != "" ||
		item.WindowStart != nil ||
		item.ExpiresAt != nil ||
		item.ExpiresInSeconds != 0 ||
		item.Reason != ""
}

func validateBulkAdjustmentAgainstTarget(adj budgets.Adjustment, members []budgets.Budget, ref budgets.Budget) error {
	if len(members) == 0 {
		return adj.ValidateForBudget(ref)
	}
	for _, member := range members {
		if err := adj.ValidateForBudget(member); err != nil {
			return err
		}
	}
	return nil
}

func buildBulkTopUpEntry(c *budgetAdjustmentsController, tenant, batchID, normScope string, target adjustmentTargetSpec, itemPrefix string, item BulkBudgetAdjustmentItem, grantedBy string, now time.Time) (budgets.AdjustmentEntry, bool, error) {
	wantUnit := target.refBudget.EffectiveUnit()
	wantCurrency := target.refBudget.EffectiveCurrency()
	unit := strings.TrimSpace(item.Unit)
	if unit == "" {
		unit = wantUnit
	} else if unit != wantUnit {
		return budgets.AdjustmentEntry{}, false, withField(itemPrefix+"/unit", fmt.Errorf("unit %q must match budget unit %q", unit, wantUnit))
	}
	currency := strings.TrimSpace(item.Currency)
	if wantUnit == budgets.UnitCost {
		if currency == "" {
			currency = wantCurrency
		} else if currency != wantCurrency {
			return budgets.AdjustmentEntry{}, false, withField(itemPrefix+"/currency", fmt.Errorf("currency %q must match budget currency %q", currency, wantCurrency))
		}
	} else if currency != "" {
		return budgets.AdjustmentEntry{}, false, withField(itemPrefix+"/currency", fmt.Errorf("currency applies only to cost budgets"))
	}

	scale := target.scale
	if wantUnit == budgets.UnitCost && c.h.budgetEngine(tenant) == nil {
		if _, frac, ok := strings.Cut(item.Amount, "."); ok && uint8(len(frac)) > scale {
			if len(frac) > 18 {
				return budgets.AdjustmentEntry{}, false, withField(itemPrefix+"/amount", fmt.Errorf("amount %q exceeds maximum cost precision", item.Amount))
			}
			scale = uint8(len(frac))
		}
	}
	parsedAmount, err := budgets.ParseAmount(item.Amount, scale)
	if err != nil {
		return budgets.AdjustmentEntry{}, false, withField(itemPrefix+"/amount", err)
	}
	if parsedAmount <= 0 {
		return budgets.AdjustmentEntry{}, false, withField(itemPrefix+"/amount", fmt.Errorf("top-up amount must be positive"))
	}

	var exp time.Time
	var explicitExp bool
	switch {
	case item.ExpiresAt != nil && item.ExpiresInSeconds != 0:
		return budgets.AdjustmentEntry{}, false, withField(itemPrefix+"/expires_at", fmt.Errorf("specify expires_at or expires_in_seconds, not both"))
	case item.ExpiresAt != nil:
		exp = item.ExpiresAt.UTC()
		explicitExp = true
		if exp.IsZero() || !exp.After(now) {
			return budgets.AdjustmentEntry{}, false, withField(itemPrefix+"/expires_at", fmt.Errorf("expires_at must be in the future"))
		}
	case item.ExpiresInSeconds > 0:
		const maxTopUpSeconds = 100 * 365 * 86400
		if item.ExpiresInSeconds > maxTopUpSeconds {
			return budgets.AdjustmentEntry{}, false, withField(itemPrefix+"/expires_in_seconds", fmt.Errorf("expires_in_seconds exceeds maximum duration"))
		}
		exp = now.Add(time.Duration(item.ExpiresInSeconds) * time.Second)
	default:
		return budgets.AdjustmentEntry{}, false, withField(itemPrefix+"/expires_at", fmt.Errorf("future expires_at or positive expires_in_seconds is required"))
	}

	entryID := strings.TrimSpace(item.EntryID)
	if entryID == "" {
		if batchID == "" {
			return budgets.AdjustmentEntry{}, false, withField(itemPrefix+"/entry_id", fmt.Errorf("entry_id or top-level batch_id is required for mode=top_up"))
		}
		// budgets.Adjustment.Validate requires entry IDs to match [A-Za-z0-9][A-Za-z0-9._-]{0,63}
		// (colons are rejected), so derive a hyphenated deterministic identifier.
		sum := sha256.Sum256([]byte(batchID + "\x00" + normScope))
		entryID = "bulk-" + hex.EncodeToString(sum[:])[:24]
	}

	return budgets.AdjustmentEntry{
		ID:          entryID,
		Mode:        budgets.AdjustmentModeTopUp,
		Unit:        unit,
		Currency:    currency,
		Amount:      item.Amount,
		WindowID:    item.WindowID,
		Model:       item.Model,
		WindowStart: item.WindowStart,
		ExpiresAt:   &exp,
		Reason:      item.Reason,
		GrantedBy:   grantedBy,
		CreatedAt:   now,
	}, explicitExp, nil
}

func bulkTopUpMatches(a, b budgets.AdjustmentEntry, checkExpiresAt bool) bool {
	if a.Mode != b.Mode ||
		a.Unit != b.Unit ||
		a.Currency != b.Currency ||
		a.Amount != b.Amount ||
		a.WindowID != b.WindowID ||
		a.Model != b.Model ||
		a.Reason != b.Reason ||
		!timePtrEqual(a.WindowStart, b.WindowStart) {
		return false
	}
	if checkExpiresAt && !timePtrEqual(a.ExpiresAt, b.ExpiresAt) {
		return false
	}
	return true
}

func timePtrEqual(a, b *time.Time) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.UTC().Equal(b.UTC())
}

// splitBatchOps partitions ops into sub-slices bounded by both
// BulkAdjustmentChunkSize (250 ops) and resources.MaxBatchChunkBytes so every
// slice executes in a single ApplyChunkedBatch transaction.
func splitBatchOps(tenant, kind string, ops []resources.BatchOp) ([][]resources.BatchOp, error) {
	if err := resources.ValidateBatchOps(tenant, kind, ops); err != nil {
		return nil, err
	}
	var out [][]resources.BatchOp
	var cur []resources.BatchOp
	var curBytes int
	for _, op := range ops {
		sz := len(op.Record.TenantID) + len(op.Record.Kind) + len(op.Record.ID) + len(op.Record.Spec) + 128
		if sz > resources.MaxBatchChunkBytes {
			return nil, fmt.Errorf("record %q exceeds chunk byte limit", op.Record.ID)
		}
		if len(cur) > 0 && (len(cur) >= BulkAdjustmentChunkSize || curBytes+sz > resources.MaxBatchChunkBytes) {
			out = append(out, cur)
			cur = nil
			curBytes = 0
		}
		cur = append(cur, op)
		curBytes += sz
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out, nil
}

func (c *budgetAdjustmentsController) validateBulkHeader(r *http.Request, budgetID string, target adjustmentTargetSpec, req BulkAdjustmentRequest) (validatedBulkHeader, error) {
	var hdr validatedBulkHeader
	key := strings.TrimSpace(req.IdempotencyKey)
	if key == "" || len(key) > maxBulkIdempotencyKeyBytes || boundedPrintable(key, maxBulkIdempotencyKeyBytes) != key || strings.ContainsAny(key, " \t\r\n") {
		return hdr, withField("idempotency_key", fmt.Errorf("idempotency_key must be 1..%d printable non-whitespace bytes", maxBulkIdempotencyKeyBytes))
	}
	if req.Mode != budgets.AdjustmentModeTopUp && req.Mode != budgets.AdjustmentModeOverrideLimit {
		return hdr, withField("mode", fmt.Errorf("mode must be %q or %q", budgets.AdjustmentModeTopUp, budgets.AdjustmentModeOverrideLimit))
	}
	if len(req.Items) == 0 || len(req.Items) > maxBulkAdjustmentItems {
		return hdr, withField("items", fmt.Errorf("items must contain 1..%d entries", maxBulkAdjustmentItems))
	}
	wantUnit := target.refBudget.EffectiveUnit()
	if req.Unit != wantUnit {
		return hdr, withField("unit", fmt.Errorf("unit %q must match budget unit %q", req.Unit, wantUnit))
	}
	wantCurrency := target.refBudget.EffectiveCurrency()
	currency := strings.TrimSpace(req.Currency)
	if wantUnit == budgets.UnitCost {
		if currency == "" {
			currency = wantCurrency
		} else if currency != wantCurrency {
			return hdr, withField("currency", fmt.Errorf("currency %q must match budget currency %q", currency, wantCurrency))
		}
	} else if currency != "" {
		return hdr, withField("currency", fmt.Errorf("currency applies only to cost budgets"))
	}
	windowID := strings.TrimSpace(req.WindowID)
	if windowID != "" && !budgetHasWindowID(target.refBudget, windowID) {
		return hdr, withField("window_id", fmt.Errorf("budget %q has no window %q", budgetID, windowID))
	}

	now := c.h.now().UTC()
	exp, err := validateBulkExpiry(req, now)
	if err != nil {
		return hdr, err
	}
	reason := strings.TrimSpace(req.Reason)
	if reason != "" && boundedPrintable(reason, maxBulkAdjustmentReasonLen) != reason {
		return hdr, withField("reason", fmt.Errorf("reason must be printable text up to %d bytes", maxBulkAdjustmentReasonLen))
	}
	model := strings.TrimSpace(req.Model)
	if model != "" && boundedPrintable(model, 256) != model {
		return hdr, withField("model", fmt.Errorf("model must be bounded printable text"))
	}
	var grantedBy string
	if identity := GetWIFIdentity(r.Context()); identity != nil {
		gb := boundedPrintable(identity.PrincipalID, 256)
		if !strings.ContainsAny(gb, " \t\r\n") {
			grantedBy = gb
		}
	}
	sha, err := canonicalBulkRequestHash(budgetID, req, currency)
	if err != nil {
		return hdr, err
	}
	hdr = validatedBulkHeader{
		idempotencyKey: key,
		mode:           req.Mode,
		unit:           req.Unit,
		currency:       currency,
		windowID:       windowID,
		model:          model,
		expiresAt:      exp,
		reason:         reason,
		grantedBy:      grantedBy,
		requestSHA256:  sha,
		now:            now,
	}
	return hdr, nil
}

func budgetHasWindowID(b budgets.Budget, windowID string) bool {
	for _, w := range b.EffectiveWindows() {
		if w.ID == windowID {
			return true
		}
	}
	return false
}

func validateBulkExpiry(req BulkAdjustmentRequest, now time.Time) (*time.Time, error) {
	if req.ExpiresAt != nil && req.ExpiresInSeconds != nil && *req.ExpiresInSeconds != 0 {
		return nil, withField("expires_at", fmt.Errorf("specify expires_at or expires_in_seconds, not both"))
	}
	if req.ExpiresAt != nil {
		exp := req.ExpiresAt.UTC()
		if exp.IsZero() || !exp.After(now) {
			return nil, withField("expires_at", fmt.Errorf("expires_at must be in the future"))
		}
		return &exp, nil
	}
	if req.ExpiresInSeconds != nil {
		if *req.ExpiresInSeconds <= 0 || *req.ExpiresInSeconds > maxBulkAdjustmentExpiryDays {
			return nil, withField("expires_in_seconds", fmt.Errorf("expires_in_seconds must be between 1 and %d", maxBulkAdjustmentExpiryDays))
		}
		exp := now.Add(time.Duration(*req.ExpiresInSeconds) * time.Second)
		return &exp, nil
	}
	return nil, nil
}

func canonicalBulkRequestHash(budgetID string, req BulkAdjustmentRequest, currency string) (string, error) {
	var normExp *time.Time
	if req.ExpiresAt != nil {
		t := req.ExpiresAt.UTC()
		normExp = &t
	}
	normExpIn := req.ExpiresInSeconds
	if normExp != nil && normExpIn != nil && *normExpIn == 0 {
		normExpIn = nil
	}
	normItems := make([]BulkAdjustmentItem, len(req.Items))
	for i, it := range req.Items {
		normItems[i] = BulkAdjustmentItem{
			PrincipalID: strings.TrimSpace(it.PrincipalID),
			ScopeKey:    strings.TrimSpace(it.ScopeKey),
			Amount:      strings.TrimSpace(it.Amount),
			EntryID:     strings.TrimSpace(it.EntryID),
			ExpectedRev: it.ExpectedRev,
		}
	}
	canonical := struct {
		BudgetID         string               `json:"budget_id"`
		IdempotencyKey   string               `json:"idempotency_key"`
		Mode             string               `json:"mode"`
		Unit             string               `json:"unit"`
		Currency         string               `json:"currency,omitempty"`
		WindowID         string               `json:"window_id,omitempty"`
		Model            string               `json:"model,omitempty"`
		ExpiresAt        *time.Time           `json:"expires_at,omitempty"`
		ExpiresInSeconds *int64               `json:"expires_in_seconds,omitempty"`
		Reason           string               `json:"reason,omitempty"`
		Items            []BulkAdjustmentItem `json:"items"`
	}{
		BudgetID:         budgetID,
		IdempotencyKey:   strings.TrimSpace(req.IdempotencyKey),
		Mode:             strings.TrimSpace(req.Mode),
		Unit:             strings.TrimSpace(req.Unit),
		Currency:         currency,
		WindowID:         strings.TrimSpace(req.WindowID),
		Model:            strings.TrimSpace(req.Model),
		ExpiresAt:        normExp,
		ExpiresInSeconds: normExpIn,
		Reason:           strings.TrimSpace(req.Reason),
		Items:            normItems,
	}
	raw, err := json.Marshal(canonical)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func (c *budgetAdjustmentsController) checkBulkIdempotency(ctx context.Context, tenant, budgetID string, hdr validatedBulkHeader) (BulkAdjustmentResponse, bool, error) {
	run, found, err := budgets.GetBulkAdjustmentRun(ctx, c.h.Store, tenant, budgetID, hdr.idempotencyKey)
	if err != nil || !found {
		return BulkAdjustmentResponse{}, false, err
	}
	if run.RequestSHA256 != hdr.requestSHA256 {
		return BulkAdjustmentResponse{}, false, errBulkIdempotencyConflict
	}
	return bulkResponseFromStoredRun(run, true), true, nil
}

func (c *budgetAdjustmentsController) loadExistingAdjustmentsMap(ctx context.Context, tenant, budgetID string) (map[string]resources.Record, error) {
	prefix := fmt.Sprintf("%s:%s/", budgets.AdjustmentTargetBudget, budgetID)
	out := make(map[string]resources.Record)
	if paged, ok := c.h.Store.(resources.PagedStore); ok {
		cursor := ""
		for {
			page, err := paged.ListPage(ctx, tenant, budgets.KindAdjustment, resources.Query{
				Prefix: prefix,
				Limit:  resources.MaxLimit,
				Cursor: cursor,
			})
			if err != nil {
				return nil, err
			}
			for _, rec := range page.Records {
				out[rec.ID] = rec
			}
			if page.NextCursor == "" {
				break
			}
			cursor = page.NextCursor
		}
		return out, nil
	}
	recs, err := c.h.Store.List(ctx, tenant, budgets.KindAdjustment)
	if err != nil {
		return nil, err
	}
	for _, rec := range recs {
		if strings.HasPrefix(rec.ID, prefix) {
			out[rec.ID] = rec
		}
	}
	return out, nil
}

func (c *budgetAdjustmentsController) stageBulkRows(tenant, budgetID string, target adjustmentTargetSpec, hdr validatedBulkHeader, items []BulkAdjustmentItem) []stagedBulkRow {
	hasEngine := c.h.budgetEngine(tenant) != nil
	rows := make([]stagedBulkRow, len(items))
	shortHash := hdr.requestSHA256
	if len(shortHash) > 12 {
		shortHash = shortHash[:12]
	}
	for i, item := range items {
		rows[i] = stageOneBulkRow(i, budgetID, target, hdr, hasEngine, shortHash, item)
	}
	return rows
}

func resolveBulkRowScope(b budgets.Budget, principalID, scopeKey string) (string, error) {
	switch {
	case scopeKey == "" && principalID == "":
		return "", fmt.Errorf("principal_id or scope_key is required")
	case scopeKey == "":
		if b.EffectivePartition() != budgets.PartitionPerPrincipal {
			return "", fmt.Errorf("principal_id applies only to per_principal budgets; use scope_key")
		}
		return normalizeBudgetScopeKey(b, principalID)
	case principalID == "":
		return normalizeBudgetScopeKey(b, scopeKey)
	default:
		normScope, err := normalizeBudgetScopeKey(b, scopeKey)
		if err != nil {
			return "", err
		}
		if b.EffectivePartition() != budgets.PartitionPerPrincipal {
			return "", fmt.Errorf("principal_id applies only to per_principal budgets; omit principal_id")
		}
		normPrincipal, err := normalizeBudgetScopeKey(b, principalID)
		if err != nil {
			return "", err
		}
		if normScope != normPrincipal {
			return "", fmt.Errorf("scope_key %q conflicts with principal_id %q", scopeKey, principalID)
		}
		return normScope, nil
	}
}

func stageOneBulkRow(i int, budgetID string, target adjustmentTargetSpec, hdr validatedBulkHeader, hasEngine bool, shortHash string, item BulkAdjustmentItem) stagedBulkRow {
	principalID := strings.TrimSpace(item.PrincipalID)
	rawScope := strings.TrimSpace(item.ScopeKey)
	entryID := strings.TrimSpace(item.EntryID)
	if entryID == "" {
		entryID = fmt.Sprintf("bulk-%s-%d", shortHash, i)
	}
	row := stagedBulkRow{
		rowIdx:      i,
		scopeKey:    rawScope,
		principalID: principalID,
		amount:      strings.TrimSpace(item.Amount),
		entryID:     entryID,
		expectedRev: item.ExpectedRev,
		hasExpRev:   item.ExpectedRev > 0,
	}
	scopeKey, serr := resolveBulkRowScope(target.refBudget, principalID, rawScope)
	if serr != nil {
		row.rowError = serr.Error()
		return row
	}
	row.scopeKey = scopeKey

	scale := target.scale
	if hdr.unit == budgets.UnitCost && !hasEngine {
		if _, frac, ok := strings.Cut(row.amount, "."); ok && uint8(len(frac)) > scale {
			if len(frac) > 18 {
				row.rowError = fmt.Sprintf("amount %q exceeds maximum cost precision", row.amount)
				return row
			}
			scale = uint8(len(frac))
		}
	}
	parsed, err := budgets.ParseAmount(row.amount, scale)
	if err != nil {
		row.rowError = err.Error()
		return row
	}
	if hdr.mode == budgets.AdjustmentModeTopUp && parsed <= 0 {
		row.rowError = "top-up amount must be positive"
		return row
	}
	if hdr.mode == budgets.AdjustmentModeOverrideLimit && parsed < 0 {
		row.rowError = "override limit cannot be negative"
		return row
	}

	var expCopy *time.Time
	if hdr.expiresAt != nil {
		t := *hdr.expiresAt
		expCopy = &t
	}
	entry := budgets.AdjustmentEntry{
		ID:        entryID,
		Mode:      hdr.mode,
		Unit:      hdr.unit,
		Currency:  hdr.currency,
		Amount:    row.amount,
		WindowID:  hdr.windowID,
		Model:     hdr.model,
		ExpiresAt: expCopy,
		Reason:    hdr.reason,
		GrantedBy: hdr.grantedBy,
		CreatedAt: hdr.now,
	}
	adjID := budgets.AdjustmentResourceID(budgets.AdjustmentTargetBudget, budgetID, scopeKey)
	candidate := budgets.Adjustment{
		ID:          adjID,
		TargetKind:  budgets.AdjustmentTargetBudget,
		TargetID:    budgetID,
		ScopeKey:    scopeKey,
		PrincipalID: principalID,
		Entries:     []budgets.AdjustmentEntry{entry},
	}
	if err := candidate.Validate(); err != nil {
		row.rowError = err.Error()
		return row
	}
	row.adjID = adjID
	row.entry = entry
	row.parsedSuccess = true
	return row
}

func buildUpdatedAdjustment(budgetID string, row stagedBulkRow, existing *resources.Record) (budgets.Adjustment, uint64, error) {
	var adj budgets.Adjustment
	var rev uint64
	if existing == nil {
		if row.hasExpRev {
			return adj, 0, resources.ErrConflict
		}
		adj = budgets.Adjustment{
			ID:          row.adjID,
			TargetKind:  budgets.AdjustmentTargetBudget,
			TargetID:    budgetID,
			ScopeKey:    row.scopeKey,
			PrincipalID: row.principalID,
			Entries:     []budgets.AdjustmentEntry{row.entry},
		}
		return adj, 0, adj.Validate()
	}
	if row.hasExpRev && existing.Revision != row.expectedRev {
		return adj, 0, resources.ErrConflict
	}
	rev = existing.Revision
	decoded, err := budgets.DecodeAdjustment(existing.ID, existing.Spec)
	if err != nil {
		return adj, 0, fmt.Errorf("existing adjustment invalid: %w", err)
	}
	replaced := false
	for idx, cur := range decoded.Entries {
		if cur.ID == row.entry.ID || (row.entry.Mode == budgets.AdjustmentModeOverrideLimit && sameOverrideScope(cur, row.entry)) {
			decoded.Entries[idx] = row.entry
			replaced = true
			break
		}
	}
	if !replaced {
		if len(decoded.Entries) >= budgets.MaxAdjustmentEntries {
			return adj, 0, fmt.Errorf("at most %d adjustment entries per scope", budgets.MaxAdjustmentEntries)
		}
		decoded.Entries = append(decoded.Entries, row.entry)
	}
	if err := decoded.Validate(); err != nil {
		return adj, 0, err
	}
	return decoded, rev, nil
}

func sameOverrideScope(a, b budgets.AdjustmentEntry) bool {
	return a.Mode == budgets.AdjustmentModeOverrideLimit &&
		b.Mode == budgets.AdjustmentModeOverrideLimit &&
		a.Unit == b.Unit &&
		a.Currency == b.Currency &&
		a.WindowID == b.WindowID &&
		a.Model == b.Model
}

func evaluateBulkDryRun(budgetID string, hdr validatedBulkHeader, rows []stagedBulkRow, existing map[string]resources.Record) BulkAdjustmentResponse {
	simExisting := make(map[string]resources.Record, len(rows))
	for k, v := range existing {
		simExisting[k] = v
	}
	resp := BulkAdjustmentResponse{
		ID:             budgets.BulkAdjustmentRunResourceID(budgetID, hdr.idempotencyKey),
		BudgetID:       budgetID,
		IdempotencyKey: hdr.idempotencyKey,
		RequestSHA256:  hdr.requestSHA256,
		DryRun:         true,
		CreatedBy:      hdr.grantedBy,
		CreatedAt:      hdr.now,
		Total:          len(rows),
		Results:        make([]BulkAdjustmentRowResponse, len(rows)),
	}
	for i, row := range rows {
		rr := BulkAdjustmentRowResultFromStaged(row)
		if !row.parsedSuccess {
			rr.Status = "invalid"
			resp.Invalid++
			resp.Failed++
			resp.Results[i] = BulkAdjustmentRowResponse{BulkAdjustmentRowResult: rr}
			continue
		}
		var curPtr *resources.Record
		if rec, ok := simExisting[row.adjID]; ok {
			curCopy := rec
			curPtr = &curCopy
		}
		adj, rev, err := buildUpdatedAdjustment(budgetID, row, curPtr)
		if err != nil {
			rr.Status = "invalid"
			rr.Error = err.Error()
			resp.Invalid++
			resp.Failed++
			resp.Results[i] = BulkAdjustmentRowResponse{BulkAdjustmentRowResult: rr}
			continue
		}
		spec, merr := json.Marshal(adj)
		if merr != nil {
			rr.Status = "invalid"
			rr.Error = merr.Error()
			resp.Invalid++
			resp.Failed++
			resp.Results[i] = BulkAdjustmentRowResponse{BulkAdjustmentRowResult: rr}
			continue
		}
		simExisting[row.adjID] = resources.Record{ID: row.adjID, Spec: spec, Revision: rev + 1}
		rr.Status = "valid"
		resp.Valid++
		resp.Results[i] = BulkAdjustmentRowResponse{BulkAdjustmentRowResult: rr}
	}
	return resp
}

// BulkAdjustmentRowResultFromStaged converts a staged row into a BulkAdjustmentRowResult.
func BulkAdjustmentRowResultFromStaged(row stagedBulkRow) budgets.BulkAdjustmentRowResult {
	return budgets.BulkAdjustmentRowResult{
		Row:          row.rowIdx,
		ScopeKey:     row.scopeKey,
		PrincipalID:  row.principalID,
		Mode:         row.entry.Mode,
		Amount:       row.amount,
		AdjustmentID: row.adjID,
		EntryID:      row.entryID,
		Error:        row.rowError,
	}
}

func (c *budgetAdjustmentsController) applyBulkRows(ctx context.Context, tenant, budgetID string, hdr validatedBulkHeader, rows []stagedBulkRow, existing map[string]resources.Record) (BulkAdjustmentResponse, error) {
	results := make([]BulkAdjustmentRowResponse, len(rows))
	var applied, failed int

	pending := make([]int, 0, len(rows))
	for i, row := range rows {
		if !row.parsedSuccess {
			rr := BulkAdjustmentRowResultFromStaged(row)
			rr.Status = "failed"
			results[i] = BulkAdjustmentRowResponse{BulkAdjustmentRowResult: rr}
			failed++
			continue
		}
		pending = append(pending, i)
	}

	for len(pending) > 0 {
		var round []int
		var nextRound []int
		seen := make(map[string]struct{}, len(pending))
		for _, idx := range pending {
			adjID := rows[idx].adjID
			if _, dup := seen[adjID]; dup {
				nextRound = append(nextRound, idx)
				continue
			}
			seen[adjID] = struct{}{}
			round = append(round, idx)
		}
		batchIndices, batchItems := buildBatchRound(tenant, budgetID, rows, existing, round, results, &failed)
		if len(batchItems) > 0 {
			putRes, err := c.execBatchPut(ctx, batchItems)
			if err != nil {
				return BulkAdjustmentResponse{}, err
			}
			roundCommitted := make([]string, 0, len(batchIndices))
			for j, idx := range batchIndices {
				rr := BulkAdjustmentRowResultFromStaged(rows[idx])
				if putRes[j].Err != nil {
					rr.Status = "failed"
					rr.Error = putRes[j].Err.Error()
					results[idx] = BulkAdjustmentRowResponse{BulkAdjustmentRowResult: rr}
					failed++
					continue
				}
				saved := putRes[j].Record
				existing[saved.ID] = saved
				roundCommitted = append(roundCommitted, saved.ID)
				rr.Status = "applied"
				results[idx] = BulkAdjustmentRowResponse{BulkAdjustmentRowResult: rr, Revision: saved.Revision}
				applied++
			}
			c.cache.NoteLocalWrites(tenant, roundCommitted...)
		}
		pending = nextRound
	}

	runID := budgets.BulkAdjustmentRunResourceID(budgetID, hdr.idempotencyKey)
	storedRun, _ := buildStoredBulkRun(runID, tenant, budgetID, hdr, len(rows), applied, failed, results)
	savedRun, created, err := budgets.SaveBulkAdjustmentRun(ctx, c.h.Store, tenant, storedRun)
	if err != nil {
		if errors.Is(err, resources.ErrConflict) {
			return BulkAdjustmentResponse{}, errBulkIdempotencyConflict
		}
		return BulkAdjustmentResponse{}, err
	}
	if !created {
		return bulkResponseFromStoredRun(savedRun, true), nil
	}
	return BulkAdjustmentResponse{
		ID:               savedRun.ID,
		BudgetID:         budgetID,
		IdempotencyKey:   hdr.idempotencyKey,
		RequestSHA256:    hdr.requestSHA256,
		Replayed:         false,
		ResultsTruncated: false,
		CreatedBy:        hdr.grantedBy,
		CreatedAt:        hdr.now,
		Total:            len(rows),
		Applied:          applied,
		Failed:           failed,
		Results:          results,
	}, nil
}

func bulkResponseFromStoredRun(run budgets.BulkAdjustmentRun, replayed bool) BulkAdjustmentResponse {
	out := BulkAdjustmentResponse{
		ID:               run.ID,
		BudgetID:         run.BudgetID,
		IdempotencyKey:   run.IdempotencyKey,
		RequestSHA256:    run.RequestSHA256,
		DryRun:           run.DryRun,
		Replayed:         replayed,
		ResultsTruncated: run.Total > len(run.Results),
		CreatedBy:        run.CreatedBy,
		CreatedAt:        run.CreatedAt,
		Total:            run.Total,
		Applied:          run.Applied,
		Failed:           run.Failed,
		Results:          make([]BulkAdjustmentRowResponse, 0, len(run.Results)),
	}
	for _, rr := range run.Results {
		out.Results = append(out.Results, BulkAdjustmentRowResponse{BulkAdjustmentRowResult: rr})
	}
	return out
}

func buildBatchRound(tenant, budgetID string, rows []stagedBulkRow, existing map[string]resources.Record, round []int, results []BulkAdjustmentRowResponse, failed *int) ([]int, []resources.BatchPutItem) {
	batchIndices := make([]int, 0, len(round))
	batchItems := make([]resources.BatchPutItem, 0, len(round))
	for _, idx := range round {
		row := rows[idx]
		var curPtr *resources.Record
		if rec, ok := existing[row.adjID]; ok {
			curCopy := rec
			curPtr = &curCopy
		}
		adj, rev, err := buildUpdatedAdjustment(budgetID, row, curPtr)
		if err != nil {
			rr := BulkAdjustmentRowResultFromStaged(row)
			rr.Status = "failed"
			rr.Error = err.Error()
			results[idx] = BulkAdjustmentRowResponse{BulkAdjustmentRowResult: rr}
			*failed++
			continue
		}
		spec, merr := json.Marshal(adj)
		if merr != nil {
			rr := BulkAdjustmentRowResultFromStaged(row)
			rr.Status = "failed"
			rr.Error = merr.Error()
			results[idx] = BulkAdjustmentRowResponse{BulkAdjustmentRowResult: rr}
			*failed++
			continue
		}
		batchIndices = append(batchIndices, idx)
		batchItems = append(batchItems, resources.BatchPutItem{
			Record: resources.Record{
				TenantID: tenant,
				Kind:     budgets.KindAdjustment,
				ID:       row.adjID,
				Spec:     spec,
			},
			Expected: rev,
		})
	}
	return batchIndices, batchItems
}

func (c *budgetAdjustmentsController) execBatchPut(ctx context.Context, items []resources.BatchPutItem) ([]resources.BatchPutResult, error) {
	if bp, ok := c.h.Store.(resources.BatchPutter); ok {
		out := make([]resources.BatchPutResult, 0, len(items))
		for start := 0; start < len(items); {
			end := start
			bytesUsed := 0
			for end < len(items) && end-start < BulkAdjustmentChunkSize {
				it := items[end]
				sz := len(it.Record.TenantID) + len(it.Record.Kind) + len(it.Record.ID) + len(it.Record.Spec) + 128
				if end > start && bytesUsed+sz > resources.MaxBatchChunkBytes {
					break
				}
				bytesUsed += sz
				end++
			}
			chunkRes, err := bp.PutBatch(ctx, items[start:end])
			if err != nil {
				return nil, err
			}
			out = append(out, chunkRes...)
			start = end
		}
		return out, nil
	}
	out := make([]resources.BatchPutResult, len(items))
	for i, item := range items {
		saved, err := c.h.Store.Put(ctx, item.Record, item.Expected)
		out[i] = resources.BatchPutResult{Record: saved, Err: err}
	}
	return out, nil
}

func buildStoredBulkRun(runID, tenant, budgetID string, hdr validatedBulkHeader, total, applied, failed int, results []BulkAdjustmentRowResponse) (budgets.BulkAdjustmentRun, bool) {
	run := budgets.BulkAdjustmentRun{
		ID:             runID,
		TenantID:       tenant,
		IdempotencyKey: hdr.idempotencyKey,
		BudgetID:       budgetID,
		RequestSHA256:  hdr.requestSHA256,
		CreatedBy:      hdr.grantedBy,
		CreatedAt:      hdr.now,
		Total:          total,
		Applied:        applied,
		Failed:         failed,
	}
	if len(results) <= budgets.MaxBulkAdjustmentRows {
		rows := make([]budgets.BulkAdjustmentRowResult, 0, len(results))
		for _, r := range results {
			rr := r.BulkAdjustmentRowResult
			if rr.ScopeKey != "" && (boundedPrintable(rr.ScopeKey, 1024) != rr.ScopeKey || strings.ContainsAny(rr.ScopeKey, " \t\r\n")) {
				rr.ScopeKey = ""
			}
			if rr.Error != "" {
				rr.Error = sanitizeAlertField(rr.Error, 512, true, "row error")
			}
			rows = append(rows, rr)
		}
		run.Results = rows
		raw, err := json.Marshal(run)
		if err == nil && len(raw) <= maxStoredBulkResultBytes {
			return run, false
		}
		run.Results = nil
		return run, true
	}
	return run, total > 0
}
