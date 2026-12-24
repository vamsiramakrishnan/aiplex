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
	"github.com/vamsiramakrishnan/aiplex/pkg/retry"
)

const (
	MaxBulkAdjustmentBodyBytes = 16 << 20
	maxBulkAdjustmentBodyBytes = MaxBulkAdjustmentBodyBytes
	maxBulkAdjustmentItems     = 20000
	maxStoredBulkResultBytes   = 512 << 10
	maxBulkIdempotencyKeyBytes = 128
	maxBulkAdjustmentReasonLen = 256
	// bulkApplyTimeout bounds a claimed run that outlives its request. It ends
	// a run on a stuck database, not a slow one.
	bulkApplyTimeout            = 5 * time.Minute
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
	relativeExpiry bool // expiresAt counts from now
	reason         string
	grantedBy      string
	requestSHA256  string
	now            time.Time
	began          time.Time // when the run began. That is now, unless the request resumes it
	resumes        bool      // the run was claimed before and has no result
}

type stagedBulkRow struct {
	rowIdx      int
	scopeKey    string
	principalID string
	amount      string
	entryID     string
	ownEntryID  bool   // the request gives the entry ID
	adjID       string // set if the row is valid for itself
	expectedRev uint64
	hasExpRev   bool
	entry       budgets.AdjustmentEntry
	err         error // why the row is not written
}

func (c *budgetAdjustmentsController) bulkAdjustBudget(w http.ResponseWriter, r *http.Request) {
	budgetID := idParam(r)
	tenant, ok := c.h.budgetAdjustmentTenant(w, r, budgets.AdjustmentTargetBudget, budgetID)
	if !ok {
		return
	}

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

	run, found, err := budgets.GetBulkAdjustmentRun(r.Context(), c.h.Store, tenant, budgetID, hdr.idempotencyKey)
	if err != nil {
		budgetStoreError(w, r, err)
		return
	}
	if found {
		interrupted := bulkRunWait(run, hdr.now) <= 0
		if !run.Pending || !sameBulkRequest(run, budgetID, req, hdr) || !req.DryRun && !interrupted {
			c.writeBulkReplay(w, r, run, budgetID, req, hdr)
			return
		}
		// Default entry IDs come from the fingerprint. With the stored one, the
		// rows that an earlier attempt applied are recognized.
		hdr.requestSHA256 = run.RequestSHA256
		hdr.began, hdr.resumes = run.CreatedAt, true
	}

	// A completed run remains replayable after its window closes. New
	// grants and dry runs still require an unexpired timestamp.
	if hdr.expiresAt != nil && !hdr.expiresAt.After(hdr.now) {
		budgetFieldError(w, r, withField("expires_at", fmt.Errorf("expires_at must be in the future")))
		return
	}
	existingByID, err := c.loadExistingAdjustmentsMap(r.Context(), tenant, budgets.AdjustmentTargetBudget, budgetID)
	if err != nil {
		budgetStoreError(w, r, err)
		return
	}

	rows := c.stageBulkRows(tenant, budgetID, target, hdr, req.Items)
	if hdr.resumes {
		settleEarlierRows(hdr, rows, existingByID)
	}
	if req.DryRun {
		resp, err := c.evaluateBulkDryRun(r.Context(), tenant, budgetID, hdr, rows, existingByID)
		if err != nil {
			budgetStoreError(w, r, err)
			return
		}
		JSON(w, http.StatusOK, resp)
		return
	}

	// From the claim on, the run no longer depends on the caller staying
	// connected. Its time counts from the start of the request, as in bulkRunWait.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), bulkApplyTimeout-c.h.now().Sub(hdr.now))
	defer cancel()

	// Pin the payload before the first row mutation. A completed receipt
	// alone is too late: different scopes could both commit under one key.
	claim := budgets.BulkAdjustmentRun{
		TenantID: tenant, BudgetID: budgetID, IdempotencyKey: hdr.idempotencyKey, RequestSHA256: hdr.requestSHA256,
		CreatedBy: hdr.grantedBy, CreatedAt: hdr.began, Total: len(rows), Pending: true, Revision: run.Revision,
	}
	if hdr.resumes {
		claim.ClaimedAt = hdr.now
	}
	run, claimed, err := budgets.SaveBulkAdjustmentRun(ctx, c.h.Store, tenant, claim)
	if claimed {
		var resp BulkAdjustmentResponse
		if resp, err = c.applyBulkRows(ctx, tenant, budgetID, hdr, rows, existingByID, run.Revision); err == nil {
			JSON(w, http.StatusOK, resp)
			return
		}
		c.cache.Invalidate(tenant) // an earlier chunk may have committed
	}
	if errors.Is(err, resources.ErrConflict) {
		// Another request holds the key: one on a 2.2.0 replica, which
		// fingerprints it differently, or one that took this run over.
		run, _, err = budgets.GetBulkAdjustmentRun(r.Context(), c.h.Store, tenant, budgetID, hdr.idempotencyKey)
	}
	if err != nil {
		budgetStoreError(w, r, err)
		return
	}
	c.writeBulkReplay(w, r, run, budgetID, req, hdr)
}

func (c *budgetAdjustmentsController) writeBulkReplay(w http.ResponseWriter, r *http.Request, run budgets.BulkAdjustmentRun, budgetID string, req BulkAdjustmentRequest, hdr validatedBulkHeader) {
	switch {
	case !sameBulkRequest(run, budgetID, req, hdr):
		Error(w, r, http.StatusConflict, "IDEMPOTENCY_CONFLICT", "idempotency_key was already used with a different request payload")
	case run.Pending:
		w.Header().Set("Retry-After", retry.FormatRetryAfter(max(time.Second, bulkRunWait(run, c.h.now()))))
		Error(w, r, http.StatusConflict, "BULK_ADJUSTMENT_PENDING", "no result yet: the run is still being applied, or it was interrupted. Repeat the same request later. From the time in Retry-After on, it finishes an interrupted run")
	default:
		JSON(w, http.StatusOK, bulkResponseFromStoredRun(run, req.DryRun))
	}
}

// sameBulkRequest reports whether run was claimed by the request in hand.
func sameBulkRequest(run budgets.BulkAdjustmentRun, budgetID string, req BulkAdjustmentRequest, hdr validatedBulkHeader) bool {
	if run.RequestSHA256 == hdr.requestSHA256 {
		return true
	}
	// 2.2.0 fingerprinted the rows as they were sent.
	sent, err := bulkRequestHash(budgetID, req, hdr.currency, sentBulkItem)
	return err == nil && run.RequestSHA256 == sent
}

// sentBulkItem is the row as sent, without outer spaces.
func sentBulkItem(it BulkAdjustmentItem) BulkAdjustmentItem {
	return BulkAdjustmentItem{
		PrincipalID: strings.TrimSpace(it.PrincipalID),
		ScopeKey:    strings.TrimSpace(it.ScopeKey),
		Amount:      strings.TrimSpace(it.Amount),
		EntryID:     strings.TrimSpace(it.EntryID),
		ExpectedRev: it.ExpectedRev,
	}
}

// canonicalBulkItem is the row with its scope and amount in one spelling each,
// so "1.0" and "1.00" are the same request here as on the single top-up route.
// The spellings are those most requests already use, so that a 2.2.0 replica
// fingerprints them alike. A row the budget refuses stays as it was sent.
func canonicalBulkItem(b budgets.Budget, it BulkAdjustmentItem) BulkAdjustmentItem {
	it = sentBulkItem(it)
	if scope, err := resolveBulkRowScope(b, it.PrincipalID, it.ScopeKey); err == nil {
		it.PrincipalID, it.ScopeKey = "", scope
		if b.EffectivePartition() == budgets.PartitionPerPrincipal {
			it.PrincipalID, it.ScopeKey = strings.TrimPrefix(scope, "principal:"), ""
		}
	}
	if amount, ok := canonicalDecimalAmount(it.Amount); ok {
		it.Amount = amount
	}
	return it
}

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
	adjustment budgets.Adjustment
	record     resources.Record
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
	if err := target.validateAdjustment(adj); err != nil {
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
		adjustment: adj,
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
	entryID := strings.TrimSpace(item.EntryID)
	if entryID == "" {
		if batchID == "" {
			budgetFieldError(w, r, withField(itemPrefix+"/entry_id", fmt.Errorf("entry_id or top-level batch_id is required for mode=top_up")))
			return preparedBulkTopUp{}, false
		}
		sum := sha256.Sum256([]byte(batchID + "\x00" + normScope))
		entryID = "bulk-" + hex.EncodeToString(sum[:])[:24]
	}
	entry, err := c.buildTopUpEntry(tenant, target, itemPrefix+"/", topUpRequest{
		EntryID: entryID, Amount: item.Amount, Unit: item.Unit, Currency: item.Currency,
		Model: item.Model, WindowID: item.WindowID, WindowStart: item.WindowStart,
		ExpiresAt: item.ExpiresAt, ExpiresInSeconds: item.ExpiresInSeconds, Reason: item.Reason,
	}, grantedBy, now)
	if err != nil {
		budgetFieldError(w, r, err)
		return preparedBulkTopUp{}, false
	}
	if !entry.ExpiresAt.After(now) {
		budgetFieldError(w, r, withField(itemPrefix+"/expires_at", fmt.Errorf("expires_at must be in the future")))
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
	if err := target.validateAdjustment(probe); err != nil {
		budgetFieldError(w, r, withField(itemPrefix, err))
		return preparedBulkTopUp{}, false
	}
	return preparedBulkTopUp{
		adjID:             adjID,
		scopeKey:          normScope,
		entry:             entry,
		explicitExpiresAt: item.ExpiresAt != nil,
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
	existing, err := c.loadExistingAdjustmentsMap(r.Context(), tenant, receipt.TargetKind, receipt.TargetID)
	if err != nil {
		budgetStoreError(w, r, err)
		return false
	}
	writes := make([][]resources.BatchOp, len(replaces))
	for i, row := range replaces {
		ops, err := c.replaceGrantOps(r.Context(), tenant, row, existing[row.record.ID])
		if err != nil {
			writeGrantTransitionError(w, r, err)
			return false
		}
		if _, ok := c.h.Store.(resources.BatchStore); !ok && len(ops) > 1 {
			budgetStoreError(w, r, fmt.Errorf("keyed top-ups require atomic batch support"))
			return false
		}
		writes[i] = ops
	}
	chunks, err := packGrantRows(writes)
	if err != nil {
		budgetFieldError(w, r, err)
		return false
	}
	for _, chunk := range chunks {
		if _, err = resources.ApplyChunkedBatch(r.Context(), c.h.Store, tenant, budgets.KindAdjustment, chunk.ops); err != nil {
			budgetStoreError(w, r, err)
			return false
		}
		receipt.Applied += chunk.rows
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
	batch, ok := c.h.Store.(resources.BatchStore)
	if !ok {
		budgetStoreError(w, r, fmt.Errorf("keyed top-ups require atomic batch support"))
		return nil, false, true
	}
	writes := make([][]resources.BatchOp, len(chunkOps))
	for i, op := range chunkOps {
		writes[i] = grantWriteOps(op.Record, op.Expected, grantMarkerID(op.Record.ID, pendingWriteItems[i].entry.ID))
	}
	subChunks, serr := packGrantRows(writes)
	if serr != nil {
		budgetFieldError(w, r, serr)
		return nil, false, true
	}
	receipt.SkippedIdempotent += chunkSkipped
	offset := 0
	for _, sub := range subChunks {
		if _, perr := batch.ApplyBatch(r.Context(), tenant, budgets.KindAdjustment, sub.ops); perr != nil {
			if errors.Is(perr, resources.ErrConflict) {
				return pendingWriteItems[offset:], false, false
			}
			budgetStoreError(w, r, perr)
			return nil, false, true
		}
		receipt.Applied += sub.rows
		receipt.Chunks++
		offset += sub.rows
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
		matched, stop := checkExistingTopUp(w, r, decoded.Entries, item.entry, item.explicitExpiresAt)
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

	if used, err := c.hasGrantMarker(r.Context(), tenant, grantMarkerID(item.adjID, item.entry.ID)); err != nil || used {
		if err == nil {
			err = errTopUpRetired
		}
		writeGrantTransitionError(w, r, err)
		return resources.BatchOp{}, false, true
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
	if len(req.Items) == 0 {
		return hdr, withField("items", fmt.Errorf("items must contain 1..%d entries", maxBulkAdjustmentItems))
	}
	if n := len(req.Items); n > maxBulkAdjustmentItems {
		return hdr, withField("items", fmt.Errorf("items must contain 1..%d entries, got %d. Send more rows in further requests, each with its own idempotency_key", maxBulkAdjustmentItems, n))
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
	sha, err := bulkRequestHash(budgetID, req, currency, func(it BulkAdjustmentItem) BulkAdjustmentItem {
		return canonicalBulkItem(target.refBudget, it)
	})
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
		relativeExpiry: exp != nil && req.ExpiresAt == nil,
		reason:         reason,
		grantedBy:      grantedBy,
		requestSHA256:  sha,
		now:            now,
		began:          now,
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

// bulkRequestHash fingerprints a request. The field order below is stored
// state: runs stored by 2.2.0 hold this layout with rows from sentBulkItem.
func bulkRequestHash(budgetID string, req BulkAdjustmentRequest, currency string, item func(BulkAdjustmentItem) BulkAdjustmentItem) (string, error) {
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
		normItems[i] = item(it)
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

func (c *budgetAdjustmentsController) loadExistingAdjustmentsMap(ctx context.Context, tenant, targetKind, targetID string) (map[string]resources.Record, error) {
	prefix := fmt.Sprintf("%s:%s/", targetKind, targetID)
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
	keys := make([]budgets.BulkRow, len(items))
	for i, item := range items {
		rows[i] = stageOneBulkRow(i, budgetID, target, hdr, hasEngine, shortHash, item)
		keys[i] = budgets.BulkRow{Scope: rows[i].scopeKey, EntryID: strings.TrimSpace(item.EntryID)}
	}
	for i, earlier := range budgets.RepeatedBulkRows(hdr.mode, keys) {
		if rows[i].err == nil {
			rows[i].err = fmt.Errorf("row %d is for the same scope", earlier)
		}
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
	ownEntryID := entryID != ""
	if !ownEntryID {
		entryID = fmt.Sprintf("bulk-%s-%d", shortHash, i)
	}
	row := stagedBulkRow{
		rowIdx:      i,
		scopeKey:    rawScope,
		principalID: principalID,
		amount:      strings.TrimSpace(item.Amount),
		entryID:     entryID,
		ownEntryID:  ownEntryID,
		expectedRev: item.ExpectedRev,
		hasExpRev:   item.ExpectedRev > 0,
	}
	scopeKey, serr := resolveBulkRowScope(target.refBudget, principalID, rawScope)
	if serr != nil {
		row.err = serr
		return row
	}
	row.scopeKey = scopeKey

	scale := target.scale
	if hdr.unit == budgets.UnitCost && !hasEngine {
		if _, frac, ok := strings.Cut(row.amount, "."); ok && uint8(len(frac)) > scale {
			if len(frac) > 18 {
				row.err = fmt.Errorf("amount %q exceeds maximum cost precision", row.amount)
				return row
			}
			scale = uint8(len(frac))
		}
	}
	parsed, err := budgets.ParseAmount(row.amount, scale)
	if err != nil {
		row.err = err
		return row
	}
	if hdr.mode == budgets.AdjustmentModeTopUp && parsed <= 0 {
		row.err = errors.New("top-up amount must be positive")
		return row
	}
	if hdr.mode == budgets.AdjustmentModeOverrideLimit && parsed < 0 {
		row.err = errors.New("override limit cannot be negative")
		return row
	}

	var expCopy *time.Time
	if hdr.expiresAt != nil {
		t := *hdr.expiresAt
		expCopy = &t
	}
	// The lifetime of a top-up counts from its grant. An override is as old as
	// the decision for it, so that a later one is recognized.
	created := hdr.now
	if hdr.mode == budgets.AdjustmentModeOverrideLimit {
		created = hdr.began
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
		CreatedAt: created,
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
		row.err = err
		return row
	}
	row.adjID = adjID
	row.entry = entry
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
	// Only a matching override selector is replaceable. A top-up is a
	// distinct grant. Replays of completed runs are handled by the run key.
	match := -1
	for idx, cur := range decoded.Entries {
		if sameOverrideScope(cur, row.entry) {
			if match >= 0 {
				return adj, 0, fmt.Errorf("multiple overrides already target this selector")
			}
			match = idx
		} else if cur.ID == row.entry.ID {
			return adj, 0, errEntryIDTaken(cur.ID)
		}
	}
	if match >= 0 {
		decoded.Entries[match] = row.entry
	} else {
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

func errEntryIDTaken(id string) error {
	return fmt.Errorf("entry_id %q already belongs to a top-up or another selector", id)
}

func sameOverrideScope(a, b budgets.AdjustmentEntry) bool {
	return a.Mode == budgets.AdjustmentModeOverrideLimit &&
		b.Mode == budgets.AdjustmentModeOverrideLimit &&
		a.Unit == b.Unit &&
		a.Currency == b.Currency &&
		a.WindowID == b.WindowID &&
		timePtrEqual(a.WindowStart, b.WindowStart) &&
		a.Model == b.Model
}

// evaluateBulkDryRun reports what a run would do now. It writes the rows to
// existing only, so that a second top-up for a scope sees the first.
func (c *budgetAdjustmentsController) evaluateBulkDryRun(ctx context.Context, tenant, budgetID string, hdr validatedBulkHeader, rows []stagedBulkRow, existing map[string]resources.Record) (BulkAdjustmentResponse, error) {
	results := make([]BulkAdjustmentRowResponse, len(rows))
	for i, row := range rows {
		verdict := row.err
		if verdict == nil {
			write, refused := bulkRowWrite(tenant, budgetID, row, existing)
			var err error
			if verdict, err = c.checkGrantMarker(ctx, tenant, row, refused); err != nil {
				return BulkAdjustmentResponse{}, err
			}
			if verdict == nil {
				write.Record.Revision = write.Expected + 1
				existing[row.adjID] = write.Record
			}
		}
		results[i] = bulkRowResult(row, verdict, "valid", "invalid")
	}
	return bulkResponse(budgetID, hdr, true, results), nil
}

// bulkRowResult is the answer about one row. A dry run has other words than a
// run for a row that can be applied and for one that cannot.
func bulkRowResult(row stagedBulkRow, err error, done, refused string) BulkAdjustmentRowResponse {
	rr := budgets.BulkAdjustmentRowResult{
		Row:          row.rowIdx,
		ScopeKey:     row.scopeKey,
		PrincipalID:  row.principalID,
		Mode:         row.entry.Mode,
		Amount:       row.amount,
		AdjustmentID: row.adjID,
		EntryID:      row.entryID,
		Status:       done,
	}
	switch {
	case errors.Is(err, errBulkRowApplied):
		rr.Status = "applied"
	case err != nil:
		rr.Status, rr.Error = refused, err.Error()
	}
	return BulkAdjustmentRowResponse{BulkAdjustmentRowResult: rr}
}

func bulkResponse(budgetID string, hdr validatedBulkHeader, dryRun bool, results []BulkAdjustmentRowResponse) BulkAdjustmentResponse {
	resp := BulkAdjustmentResponse{
		ID:             budgets.BulkAdjustmentRunResourceID(budgetID, hdr.idempotencyKey),
		BudgetID:       budgetID,
		IdempotencyKey: hdr.idempotencyKey,
		RequestSHA256:  hdr.requestSHA256,
		DryRun:         dryRun,
		CreatedBy:      hdr.grantedBy,
		CreatedAt:      hdr.began,
		Total:          len(results),
		Results:        results,
	}
	for _, r := range results {
		switch r.Status {
		case "applied":
			resp.Applied++
		case "valid":
			resp.Valid++
		case "invalid":
			resp.Invalid++
			resp.Failed++
		default:
			resp.Failed++
		}
	}
	return resp
}

func (c *budgetAdjustmentsController) applyBulkRows(ctx context.Context, tenant, budgetID string, hdr validatedBulkHeader, rows []stagedBulkRow, existing map[string]resources.Record, claimRevision uint64) (BulkAdjustmentResponse, error) {
	results := make([]BulkAdjustmentRowResponse, len(rows))
	pending := make([]stagedBulkRow, 0, len(rows))
	for i, row := range rows {
		if row.err != nil {
			results[i] = bulkRowResult(row, row.err, "applied", "failed")
			continue
		}
		pending = append(pending, row)
	}

	for len(pending) > 0 {
		round, later := oneRowPerScope(pending)
		written, err := c.writeBulkRows(ctx, tenant, budgetID, hdr.mode, round, existing)
		if err != nil {
			return BulkAdjustmentResponse{}, err
		}
		committed := make([]string, 0, len(round))
		for i, row := range round {
			saved, refused := written[i].Record, written[i].Err
			if refused == nil {
				existing[saved.ID] = saved
				committed = append(committed, saved.ID)
			} else if errors.Is(refused, resources.ErrConflict) {
				if refused, err = c.afterBulkConflict(ctx, tenant, hdr, row, existing); err != nil {
					return BulkAdjustmentResponse{}, err
				}
			}
			result := bulkRowResult(row, refused, "applied", "failed")
			result.Revision = saved.Revision
			results[row.rowIdx] = result
		}
		c.cache.NoteLocalWrites(tenant, committed...)
		pending = later
	}

	resp := bulkResponse(budgetID, hdr, false, results)
	run := storedBulkRun(tenant, resp)
	if err := run.Validate(); err != nil {
		return BulkAdjustmentResponse{}, err
	}
	raw, err := json.Marshal(run)
	if err != nil {
		return BulkAdjustmentResponse{}, err
	}
	// Finish a known outcome even if the time for the rows is over. If the store
	// does not confirm it, the key stays claimed and a repeated request finishes
	// the run.
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if _, err = c.h.Store.Put(finish, resources.Record{TenantID: tenant, Kind: budgets.KindBulkAdjustmentRun, ID: run.ID, Spec: raw}, claimRevision); err != nil {
		return BulkAdjustmentResponse{}, err
	}
	return resp, nil
}

func bulkResponseFromStoredRun(run budgets.BulkAdjustmentRun, dryRun bool) BulkAdjustmentResponse {
	out := BulkAdjustmentResponse{
		ID:               run.ID,
		BudgetID:         run.BudgetID,
		IdempotencyKey:   run.IdempotencyKey,
		RequestSHA256:    run.RequestSHA256,
		DryRun:           dryRun,
		Replayed:         true,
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

// oneRowPerScope takes the rows that can be written together. Rows for one scope
// change the same record, so the others wait for a later round.
func oneRowPerScope(rows []stagedBulkRow) (round, later []stagedBulkRow) {
	seen := make(map[string]struct{}, len(rows))
	for _, row := range rows {
		if _, again := seen[row.adjID]; again {
			later = append(later, row)
			continue
		}
		seen[row.adjID] = struct{}{}
		round = append(round, row)
	}
	return round, later
}

// writeBulkRows writes rows of different scopes. Each row can be refused on its
// own. An error means that the outcome of some rows is unknown.
func (c *budgetAdjustmentsController) writeBulkRows(ctx context.Context, tenant, budgetID, mode string, rows []stagedBulkRow, existing map[string]resources.Record) ([]resources.BatchPutResult, error) {
	out := make([]resources.BatchPutResult, len(rows))
	indices := make([]int, 0, len(rows))
	writes := make([]resources.BatchPutItem, 0, len(rows))
	for i, row := range rows {
		write, err := bulkRowWrite(tenant, budgetID, row, existing)
		if err != nil {
			out[i].Err = err
			continue
		}
		indices = append(indices, i)
		writes = append(writes, write)
	}
	if len(writes) == 0 {
		return out, nil
	}
	var written []resources.BatchPutResult
	var err error
	if mode == budgets.AdjustmentModeTopUp {
		written, err = c.execGrantBatch(ctx, tenant, writes, indices, rows)
	} else {
		written, err = c.execBatchPut(ctx, writes)
	}
	if err != nil {
		return nil, err
	}
	for j, i := range indices {
		out[i] = written[j]
	}
	return out, nil
}

// bulkRowWrite is the write that adds a row to what is stored for its scope.
func bulkRowWrite(tenant, budgetID string, row stagedBulkRow, existing map[string]resources.Record) (resources.BatchPutItem, error) {
	var cur *resources.Record
	if rec := existing[row.adjID]; rec.ID != "" {
		cur = &rec
	}
	adj, rev, err := buildUpdatedAdjustment(budgetID, row, cur)
	if err != nil {
		return resources.BatchPutItem{}, err
	}
	spec, err := json.Marshal(adj)
	if err != nil {
		return resources.BatchPutItem{}, err
	}
	return resources.BatchPutItem{
		Record:   resources.Record{TenantID: tenant, Kind: budgets.KindAdjustment, ID: row.adjID, Spec: spec},
		Expected: rev,
	}, nil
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

// storedBulkRun is the part of a result that a repeated request gets again.
func storedBulkRun(tenant string, resp BulkAdjustmentResponse) budgets.BulkAdjustmentRun {
	run := budgets.BulkAdjustmentRun{
		ID:             resp.ID,
		TenantID:       tenant,
		IdempotencyKey: resp.IdempotencyKey,
		BudgetID:       resp.BudgetID,
		RequestSHA256:  resp.RequestSHA256,
		CreatedBy:      resp.CreatedBy,
		CreatedAt:      resp.CreatedAt,
		Total:          resp.Total,
		Applied:        resp.Applied,
		Failed:         resp.Failed,
	}
	if len(resp.Results) > budgets.MaxBulkAdjustmentRows {
		return run
	}
	rows := make([]budgets.BulkAdjustmentRowResult, 0, len(resp.Results))
	for _, r := range resp.Results {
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
	if raw, err := json.Marshal(run); err != nil || len(raw) > maxStoredBulkResultBytes {
		run.Results = nil
	}
	return run
}
