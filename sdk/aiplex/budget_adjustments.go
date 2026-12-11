package aiplex

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

// Budget adjustment wire types alias pkg/budgets.
type (
	BudgetAdjustment            = budgets.Adjustment
	BudgetAdjustmentEntry       = budgets.AdjustmentEntry
	AppliedBudgetWindowMutation = budgets.AppliedWindowAdjustment
)

// Adjustment target kinds and entry modes.
const (
	BudgetAdjustmentTargetBudget        = budgets.AdjustmentTargetBudget
	BudgetAdjustmentTargetOverrideGroup = budgets.AdjustmentTargetOverrideGroup
	BudgetAdjustmentModeTopUp           = budgets.AdjustmentModeTopUp
	BudgetAdjustmentModeOverrideLimit   = budgets.AdjustmentModeOverrideLimit
)

// BudgetAdjustmentRecord is a stored budget or override-group adjustment with
// its CAS revision.
type BudgetAdjustmentRecord struct {
	ID         string           `json:"id"`
	TenantID   string           `json:"tenant_id,omitempty"`
	Kind       string           `json:"kind,omitempty"`
	Revision   uint64           `json:"revision"`
	Adjustment BudgetAdjustment `json:"adjustment"`
	Spec       json.RawMessage  `json:"spec"`
}

// BudgetTopUpRequest is the payload sent to POST .../top-ups.
type BudgetTopUpRequest struct {
	ScopeKey         string     `json:"scope_key"`
	EntryID          string     `json:"entry_id,omitempty"`
	Amount           string     `json:"amount"`
	Unit             string     `json:"unit,omitempty"`
	Currency         string     `json:"currency,omitempty"`
	Model            string     `json:"model,omitempty"`
	WindowID         string     `json:"window_id,omitempty"`
	WindowStart      *time.Time `json:"window_start,omitempty"`
	ExpiresAt        *time.Time `json:"expires_at,omitempty"`
	ExpiresInSeconds int64      `json:"expires_in_seconds,omitempty"`
	Reason           string     `json:"reason,omitempty"`
}

// VoidBudgetAdjustmentResult describes the outcome of VoidBudgetAdjustmentEntry
// or VoidOverrideGroupAdjustmentEntry. When the removed entry was the last one,
// Deleted is true and Record is nil.
type VoidBudgetAdjustmentResult struct {
	Deleted bool                    `json:"deleted"`
	Record  *BudgetAdjustmentRecord `json:"record,omitempty"`
}

func decodeBudgetAdjustmentRecord(rec resources.Record) (BudgetAdjustmentRecord, error) {
	var adj BudgetAdjustment
	if err := json.Unmarshal(rec.Spec, &adj); err != nil {
		return BudgetAdjustmentRecord{}, fmt.Errorf("aiplex: decode budget adjustment %q: %w", rec.ID, err)
	}
	return BudgetAdjustmentRecord{
		ID:         rec.ID,
		TenantID:   rec.TenantID,
		Kind:       rec.Kind,
		Revision:   rec.Revision,
		Adjustment: adj,
		Spec:       rec.Spec,
	}, nil
}

func budgetAdjustmentBasePath(targetKind, targetID string) (string, error) {
	if err := validateResourceID(targetID); err != nil {
		return "", err
	}
	if targetKind == BudgetAdjustmentTargetOverrideGroup {
		return "/api/v1/budgets/override-groups/" + url.PathEscape(targetID), nil
	}
	return "/api/v1/budgets/" + url.PathEscape(targetID), nil
}

func budgetAdjustmentDeletePath(basePath, adjID string) (string, error) {
	adjID = strings.TrimSpace(adjID)
	if adjID == "" || strings.Contains(adjID, "..") || strings.ContainsAny(adjID, "\r\n\x00\\?") {
		return "", inputErr("invalid adjustment id")
	}
	if prefix, digest, ok := strings.Cut(adjID, "/"); ok {
		if prefix == "" || digest == "" || strings.Contains(digest, "/") {
			return "", inputErr("invalid adjustment id")
		}
		path := basePath + "/adjustments/" + url.PathEscape(prefix) + "/" + url.PathEscape(digest)
		return path, validateAPIPath(path)
	}
	path := basePath + "/adjustments/" + url.PathEscape(adjID)
	return path, validateAPIPath(path)
}

func (c *Client) listAdjustments(ctx context.Context, targetKind, targetID, scopeKey string) ([]BudgetAdjustmentRecord, error) {
	base, err := budgetAdjustmentBasePath(targetKind, targetID)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	if strings.TrimSpace(scopeKey) != "" {
		q.Set("scope_key", strings.TrimSpace(scopeKey))
	}
	var raw []resources.Record
	if err := c.do(ctx, http.MethodGet, withQuery(base+"/adjustments", q), nil, &raw); err != nil {
		return nil, err
	}
	out := make([]BudgetAdjustmentRecord, 0, len(raw))
	for _, rec := range raw {
		item, err := decodeBudgetAdjustmentRecord(rec)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

func (c *Client) getAdjustment(ctx context.Context, targetKind, targetID, scopeKey string) (*BudgetAdjustmentRecord, error) {
	if strings.TrimSpace(scopeKey) == "" {
		return nil, inputErr("scope_key is required")
	}
	list, err := c.listAdjustments(ctx, targetKind, targetID, scopeKey)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, &Error{StatusCode: http.StatusNotFound, Code: "NOT_FOUND", Message: "budget adjustment not found"}
	}
	return &list[0], nil
}

func (c *Client) putAdjustment(ctx context.Context, targetKind, targetID string, adj BudgetAdjustment, expectedRevision uint64) (*BudgetAdjustmentRecord, error) {
	base, err := budgetAdjustmentBasePath(targetKind, targetID)
	if err != nil {
		return nil, err
	}
	var rec resources.Record
	headers := map[string]string{"If-Match": strconv.FormatUint(expectedRevision, 10)}
	if err := c.doWithHeaders(ctx, http.MethodPut, base+"/adjustments", adj, &rec, headers); err != nil {
		return nil, err
	}
	out, err := decodeBudgetAdjustmentRecord(rec)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) deleteAdjustment(ctx context.Context, targetKind, targetID, adjID string, expectedRevision uint64) error {
	base, err := budgetAdjustmentBasePath(targetKind, targetID)
	if err != nil {
		return err
	}
	if expectedRevision == 0 {
		return inputErr("positive expected revision required")
	}
	path, err := budgetAdjustmentDeletePath(base, adjID)
	if err != nil {
		return err
	}
	return c.doWithHeaders(ctx, http.MethodDelete, path, nil, nil, map[string]string{
		"If-Match": strconv.FormatUint(expectedRevision, 10),
	})
}

func (c *Client) topUpAdjustment(ctx context.Context, targetKind, targetID string, req BudgetTopUpRequest, expectedRevision []uint64) (*BudgetAdjustmentRecord, error) {
	if len(expectedRevision) > 1 {
		return nil, inputErr("at most one expectedRevision argument is allowed")
	}
	base, err := budgetAdjustmentBasePath(targetKind, targetID)
	if err != nil {
		return nil, err
	}
	var headers map[string]string
	if len(expectedRevision) == 1 {
		headers = map[string]string{"If-Match": strconv.FormatUint(expectedRevision[0], 10)}
	}
	var rec resources.Record
	if err := c.doWithHeaders(ctx, http.MethodPost, base+"/top-ups", req, &rec, headers); err != nil {
		return nil, err
	}
	out, err := decodeBudgetAdjustmentRecord(rec)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) voidAdjustmentEntry(ctx context.Context, targetKind, targetID, scopeKey, entryID string, expectedRevision []uint64) (*VoidBudgetAdjustmentResult, error) {
	if len(expectedRevision) > 1 {
		return nil, inputErr("at most one expectedRevision argument is allowed")
	}
	if strings.TrimSpace(entryID) == "" {
		return nil, inputErr("entry_id is required")
	}
	cur, err := c.getAdjustment(ctx, targetKind, targetID, scopeKey)
	if err != nil {
		return nil, err
	}
	rev := cur.Revision
	if len(expectedRevision) == 1 && expectedRevision[0] > 0 {
		rev = expectedRevision[0]
	}
	kept := make([]BudgetAdjustmentEntry, 0, len(cur.Adjustment.Entries))
	removed := false
	for _, entry := range cur.Adjustment.Entries {
		if entry.ID == entryID {
			removed = true
			continue
		}
		kept = append(kept, entry)
	}
	if !removed {
		return nil, &Error{StatusCode: http.StatusNotFound, Code: "NOT_FOUND", Message: fmt.Sprintf("adjustment entry %q not found", entryID)}
	}
	if len(kept) == 0 {
		if err := c.deleteAdjustment(ctx, targetKind, targetID, cur.ID, rev); err != nil {
			return nil, err
		}
		return &VoidBudgetAdjustmentResult{Deleted: true}, nil
	}
	adj := cur.Adjustment
	adj.Entries = kept
	updated, err := c.putAdjustment(ctx, targetKind, targetID, adj, rev)
	if err != nil {
		return nil, err
	}
	return &VoidBudgetAdjustmentResult{Deleted: false, Record: updated}, nil
}

// ListBudgetAdjustments lists stored adjustments for one budget, optionally narrowed by scopeKey.
func (c *Client) ListBudgetAdjustments(ctx context.Context, budgetID, scopeKey string) ([]BudgetAdjustmentRecord, error) {
	return c.listAdjustments(ctx, BudgetAdjustmentTargetBudget, budgetID, scopeKey)
}

// GetBudgetAdjustment returns the stored adjustment for one budget and scopeKey.
func (c *Client) GetBudgetAdjustment(ctx context.Context, budgetID, scopeKey string) (*BudgetAdjustmentRecord, error) {
	return c.getAdjustment(ctx, BudgetAdjustmentTargetBudget, budgetID, scopeKey)
}

// PutBudgetAdjustment creates (expectedRevision 0) or replaces a budget adjustment.
func (c *Client) PutBudgetAdjustment(ctx context.Context, budgetID string, adj BudgetAdjustment, expectedRevision uint64) (*BudgetAdjustmentRecord, error) {
	return c.putAdjustment(ctx, BudgetAdjustmentTargetBudget, budgetID, adj, expectedRevision)
}

// DeleteBudgetAdjustment removes a budget adjustment at expectedRevision (> 0).
func (c *Client) DeleteBudgetAdjustment(ctx context.Context, budgetID, adjID string, expectedRevision uint64) error {
	return c.deleteAdjustment(ctx, BudgetAdjustmentTargetBudget, budgetID, adjID, expectedRevision)
}

// CreateBudgetTopUp grants a temporary or recurring top-up on a budget. Pass an
// optional expectedRevision when CAS protection is desired.
func (c *Client) CreateBudgetTopUp(ctx context.Context, budgetID string, req BudgetTopUpRequest, expectedRevision ...uint64) (*BudgetAdjustmentRecord, error) {
	return c.topUpAdjustment(ctx, BudgetAdjustmentTargetBudget, budgetID, req, expectedRevision)
}

// VoidBudgetAdjustmentEntry removes one entry by ID from a budget's adjustment
// for scopeKey, deleting the record if no entries remain.
func (c *Client) VoidBudgetAdjustmentEntry(ctx context.Context, budgetID, scopeKey, entryID string, expectedRevision ...uint64) (*VoidBudgetAdjustmentResult, error) {
	return c.voidAdjustmentEntry(ctx, BudgetAdjustmentTargetBudget, budgetID, scopeKey, entryID, expectedRevision)
}

// ListOverrideGroupAdjustments lists stored adjustments for one override group, optionally narrowed by scopeKey.
func (c *Client) ListOverrideGroupAdjustments(ctx context.Context, group, scopeKey string) ([]BudgetAdjustmentRecord, error) {
	return c.listAdjustments(ctx, BudgetAdjustmentTargetOverrideGroup, group, scopeKey)
}

// GetOverrideGroupAdjustment returns the stored adjustment for one override group and scopeKey.
func (c *Client) GetOverrideGroupAdjustment(ctx context.Context, group, scopeKey string) (*BudgetAdjustmentRecord, error) {
	return c.getAdjustment(ctx, BudgetAdjustmentTargetOverrideGroup, group, scopeKey)
}

// PutOverrideGroupAdjustment creates (expectedRevision 0) or replaces an override-group adjustment.
func (c *Client) PutOverrideGroupAdjustment(ctx context.Context, group string, adj BudgetAdjustment, expectedRevision uint64) (*BudgetAdjustmentRecord, error) {
	return c.putAdjustment(ctx, BudgetAdjustmentTargetOverrideGroup, group, adj, expectedRevision)
}

// DeleteOverrideGroupAdjustment removes an override-group adjustment at expectedRevision (> 0).
func (c *Client) DeleteOverrideGroupAdjustment(ctx context.Context, group, adjID string, expectedRevision uint64) error {
	return c.deleteAdjustment(ctx, BudgetAdjustmentTargetOverrideGroup, group, adjID, expectedRevision)
}

// CreateOverrideGroupTopUp grants a top-up on an override group.
func (c *Client) CreateOverrideGroupTopUp(ctx context.Context, group string, req BudgetTopUpRequest, expectedRevision ...uint64) (*BudgetAdjustmentRecord, error) {
	return c.topUpAdjustment(ctx, BudgetAdjustmentTargetOverrideGroup, group, req, expectedRevision)
}

// VoidOverrideGroupAdjustmentEntry removes one entry by ID from an override group's adjustment.
func (c *Client) VoidOverrideGroupAdjustmentEntry(ctx context.Context, group, scopeKey, entryID string, expectedRevision ...uint64) (*VoidBudgetAdjustmentResult, error) {
	return c.voidAdjustmentEntry(ctx, BudgetAdjustmentTargetOverrideGroup, group, scopeKey, entryID, expectedRevision)
}

// BudgetAdjustmentListQuery selects one prefix-indexed page of adjustments.
type BudgetAdjustmentListQuery struct {
	ScopeKey string
	Limit    int
	Cursor   string
}

// BudgetAdjustmentPage holds one paginated page of decoded adjustment records.
type BudgetAdjustmentPage struct {
	Records    []BudgetAdjustmentRecord `json:"records"`
	NextCursor string                   `json:"next_cursor,omitempty"`
	Scanned    int                      `json:"scanned,omitempty"`
}

// BulkBudgetAdjustmentsRequest submits up to 25,000 per-principal or per-actor
// adjustment mutations executed server-side in bounded chunks.
type BulkBudgetAdjustmentsRequest struct {
	BatchID string                     `json:"batch_id,omitempty"`
	Mode    string                     `json:"mode"`
	Items   []BulkBudgetAdjustmentItem `json:"items"`
}

// BulkBudgetAdjustmentItem represents one scope's mutation in a bulk request.
type BulkBudgetAdjustmentItem struct {
	ScopeKey         string                  `json:"scope_key"`
	PrincipalID      string                  `json:"principal_id,omitempty"`
	Entries          []BudgetAdjustmentEntry `json:"entries,omitzero"`
	EntryID          string                  `json:"entry_id,omitempty"`
	Amount           string                  `json:"amount,omitempty"`
	Unit             string                  `json:"unit,omitempty"`
	Currency         string                  `json:"currency,omitempty"`
	Model            string                  `json:"model,omitempty"`
	WindowID         string                  `json:"window_id,omitempty"`
	WindowStart      *time.Time              `json:"window_start,omitempty"`
	ExpiresAt        *time.Time              `json:"expires_at,omitempty"`
	ExpiresInSeconds int64                   `json:"expires_in_seconds,omitempty"`
	Reason           string                  `json:"reason,omitempty"`
}

// BulkBudgetAdjustmentsReceipt summarizes a completed bulk mutation.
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

func (c *Client) listAdjustmentsPage(ctx context.Context, targetKind, targetID string, query BudgetAdjustmentListQuery) (*BudgetAdjustmentPage, error) {
	if strings.TrimSpace(query.ScopeKey) != "" {
		recs, err := c.listAdjustments(ctx, targetKind, targetID, query.ScopeKey)
		if err != nil {
			return nil, err
		}
		return &BudgetAdjustmentPage{Records: recs}, nil
	}
	base, err := budgetAdjustmentBasePath(targetKind, targetID)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	limit := query.Limit
	if limit <= 0 {
		limit = 100
	}
	q.Set("limit", strconv.Itoa(limit))
	if query.Cursor != "" {
		q.Set("cursor", query.Cursor)
	}
	var rawPage resources.Page
	if err := c.do(ctx, http.MethodGet, withQuery(base+"/adjustments", q), nil, &rawPage); err != nil {
		return nil, err
	}
	records := make([]BudgetAdjustmentRecord, 0, len(rawPage.Records))
	for _, rec := range rawPage.Records {
		item, err := decodeBudgetAdjustmentRecord(rec)
		if err != nil {
			return nil, err
		}
		records = append(records, item)
	}
	return &BudgetAdjustmentPage{
		Records:    records,
		NextCursor: rawPage.NextCursor,
		Scanned:    rawPage.Scanned,
	}, nil
}

func (c *Client) bulkAdjustments(ctx context.Context, targetKind, targetID string, req BulkBudgetAdjustmentsRequest) (*BulkBudgetAdjustmentsReceipt, error) {
	base, err := budgetAdjustmentBasePath(targetKind, targetID)
	if err != nil {
		return nil, err
	}
	var out BulkBudgetAdjustmentsReceipt
	if err := c.do(ctx, http.MethodPost, base+"/adjustments:bulk", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListBudgetAdjustmentsPage lists one paginated page of adjustments for a budget.
func (c *Client) ListBudgetAdjustmentsPage(ctx context.Context, budgetID string, query BudgetAdjustmentListQuery) (*BudgetAdjustmentPage, error) {
	return c.listAdjustmentsPage(ctx, BudgetAdjustmentTargetBudget, budgetID, query)
}

// ListOverrideGroupAdjustmentsPage lists one paginated page of adjustments for an override group.
func (c *Client) ListOverrideGroupAdjustmentsPage(ctx context.Context, group string, query BudgetAdjustmentListQuery) (*BudgetAdjustmentPage, error) {
	return c.listAdjustmentsPage(ctx, BudgetAdjustmentTargetOverrideGroup, group, query)
}

// BulkOverrideGroupAdjustments applies up to 25,000 adjustments on an override group in bounded chunks (admin only).
func (c *Client) BulkOverrideGroupAdjustments(ctx context.Context, group string, req BulkBudgetAdjustmentsRequest) (*BulkBudgetAdjustmentsReceipt, error) {
	return c.bulkAdjustments(ctx, BudgetAdjustmentTargetOverrideGroup, group, req)
}
