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

	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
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
	recs, err := c.h.Store.List(ctx, tenant, budgets.KindAdjustment)
	if err != nil {
		return nil, err
	}
	prefix := fmt.Sprintf("%s:%s/", budgets.AdjustmentTargetBudget, budgetID)
	out := make(map[string]resources.Record)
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
		return bp.PutBatch(ctx, items)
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
