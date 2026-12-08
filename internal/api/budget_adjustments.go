package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

// AdjustmentSource supplies per-principal or per-actor budget adjustments.
type AdjustmentSource interface {
	Get(ctx context.Context, tenantID, targetKind, targetID, scopeKey string) (*budgets.Adjustment, bool, error)
	Invalidate(tenantID string)
}

type adjustmentCacheItem struct {
	at    time.Time
	found bool
	adj   *budgets.Adjustment
}

type adjustmentTenantCache struct {
	gen        uint64
	hasVersion bool
	version    uint64
	items      map[string]*adjustmentCacheItem
}

// AdjustmentCache is the registry-backed AdjustmentSource with O(1) SHA-256
// resource lookup and per-tenant cache invalidation on writes and store
// version changes. It fails closed on store errors or invalid saved specs.
type AdjustmentCache struct {
	Store resources.Store
	TTL   time.Duration
	Now   func() time.Time

	mu      sync.Mutex
	entries map[string]*adjustmentTenantCache
}

// NewAdjustmentCache constructs an AdjustmentCache backed by store.
func NewAdjustmentCache(store resources.Store) *AdjustmentCache {
	return &AdjustmentCache{
		Store:   store,
		TTL:     budgetCacheTTL,
		entries: map[string]*adjustmentTenantCache{},
	}
}

func (c *AdjustmentCache) now() time.Time {
	if c != nil && c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// Invalidate drops all cached adjustments for tenantID, including any in-flight read.
func (c *AdjustmentCache) Invalidate(tenantID string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[string]*adjustmentTenantCache{}
	}
	prev := c.entries[tenantID]
	var gen uint64 = 1
	if prev != nil {
		gen = prev.gen + 1
	}
	c.entries[tenantID] = &adjustmentTenantCache{
		gen:   gen,
		items: map[string]*adjustmentCacheItem{},
	}
}

// Get returns the Adjustment targeting (targetKind, targetID, scopeKey) for tenantID.
// Missing records return (nil, false, nil). Store errors or invalid saved specs fail closed.
func (c *AdjustmentCache) Get(ctx context.Context, tenantID, targetKind, targetID, scopeKey string) (*budgets.Adjustment, bool, error) {
	if c == nil || c.Store == nil {
		return nil, false, fmt.Errorf("adjustment store unavailable")
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if tenantID == "" || targetID == "" || scopeKey == "" {
		return nil, false, fmt.Errorf("tenant_id, target_id, and scope_key are required")
	}
	if targetKind != budgets.AdjustmentTargetBudget && targetKind != budgets.AdjustmentTargetOverrideGroup {
		return nil, false, fmt.Errorf("invalid adjustment target_kind %q", targetKind)
	}
	ttl := c.TTL
	if ttl <= 0 {
		ttl = budgetCacheTTL
	}
	adjID := budgets.AdjustmentResourceID(targetKind, targetID, scopeKey)

	for {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		now := c.now()
		var version uint64
		var hasVersion bool
		if vs, ok := c.Store.(resources.VersionedStore); ok {
			version = vs.KindVersion(tenantID, budgets.KindAdjustment)
			hasVersion = true
		}

		c.mu.Lock()
		if c.entries == nil {
			c.entries = map[string]*adjustmentTenantCache{}
		}
		tc := c.entries[tenantID]
		if tc == nil {
			tc = &adjustmentTenantCache{
				gen:        1,
				hasVersion: hasVersion,
				version:    version,
				items:      map[string]*adjustmentCacheItem{},
			}
			c.entries[tenantID] = tc
		} else if hasVersion && (!tc.hasVersion || tc.version != version) {
			tc = &adjustmentTenantCache{
				gen:        tc.gen + 1,
				hasVersion: true,
				version:    version,
				items:      map[string]*adjustmentCacheItem{},
			}
			c.entries[tenantID] = tc
		}
		gen := tc.gen
		item := tc.items[adjID]
		if item != nil && now.Sub(item.at) < ttl {
			found := item.found
			adj := cloneAdjustment(item.adj)
			c.mu.Unlock()
			return adj, found, nil
		}
		c.mu.Unlock()

		rec, err := c.Store.Get(ctx, tenantID, budgets.KindAdjustment, adjID)
		checkedAt := c.now()

		if errors.Is(err, resources.ErrNotFound) {
			c.mu.Lock()
			cur := c.entries[tenantID]
			if cur != nil && cur.gen != gen {
				c.mu.Unlock()
				continue
			}
			if hasVersion {
				if vs, ok := c.Store.(resources.VersionedStore); ok && vs.KindVersion(tenantID, budgets.KindAdjustment) != version {
					c.mu.Unlock()
					continue
				}
			}
			if cur == nil {
				cur = &adjustmentTenantCache{gen: gen, hasVersion: hasVersion, version: version, items: map[string]*adjustmentCacheItem{}}
				c.entries[tenantID] = cur
			}
			cur.items[adjID] = &adjustmentCacheItem{at: checkedAt, found: false}
			c.mu.Unlock()
			return nil, false, nil
		}

		if err != nil {
			c.retireAdjustmentCacheItem(tenantID, adjID, gen)
			return nil, false, err
		}

		if rec.TenantID != tenantID || rec.Kind != budgets.KindAdjustment {
			c.retireAdjustmentCacheItem(tenantID, adjID, gen)
			return nil, false, fmt.Errorf("saved budget adjustment %q: %w: namespace mismatch", rec.ID, errBudgetInvalid)
		}
		adj, decErr := budgets.DecodeAdjustment(rec.ID, rec.Spec)
		if decErr == nil {
			decErr = adj.Validate()
		}
		if decErr == nil && (adj.TargetKind != targetKind || adj.TargetID != targetID || adj.ScopeKey != scopeKey) {
			decErr = fmt.Errorf("target/scope mismatch (%s/%s/%s)", adj.TargetKind, adj.TargetID, adj.ScopeKey)
		}
		if decErr != nil {
			c.retireAdjustmentCacheItem(tenantID, adjID, gen)
			return nil, false, fmt.Errorf("saved budget adjustment %q: %w: %v", rec.ID, errBudgetInvalid, decErr)
		}

		c.mu.Lock()
		cur := c.entries[tenantID]
		if cur != nil && cur.gen != gen {
			c.mu.Unlock()
			continue
		}
		if hasVersion {
			if vs, ok := c.Store.(resources.VersionedStore); ok && vs.KindVersion(tenantID, budgets.KindAdjustment) != version {
				c.mu.Unlock()
				continue
			}
		}
		if cur == nil {
			cur = &adjustmentTenantCache{gen: gen, hasVersion: hasVersion, version: version, items: map[string]*adjustmentCacheItem{}}
			c.entries[tenantID] = cur
		}
		cur.items[adjID] = &adjustmentCacheItem{at: checkedAt, found: true, adj: cloneAdjustment(&adj)}
		c.mu.Unlock()
		return cloneAdjustment(&adj), true, nil
	}
}

func (c *AdjustmentCache) retireAdjustmentCacheItem(tenantID, adjID string, gen uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if cur := c.entries[tenantID]; cur != nil && cur.gen == gen && cur.items != nil {
		delete(cur.items, adjID)
	}
}

func cloneAdjustment(in *budgets.Adjustment) *budgets.Adjustment {
	if in == nil {
		return nil
	}
	cp := *in
	if in.Entries != nil {
		cp.Entries = make([]budgets.AdjustmentEntry, len(in.Entries))
		for i, e := range in.Entries {
			if e.WindowStart != nil {
				ws := *e.WindowStart
				e.WindowStart = &ws
			}
			if e.ExpiresAt != nil {
				ex := *e.ExpiresAt
				e.ExpiresAt = &ex
			}
			cp.Entries[i] = e
		}
	}
	return &cp
}

// MountBudgetAdjustments mounts per-principal / per-actor adjustment and top-up
// routes inside /api/v1/budgets for both individual budgets and override groups.
func (h *ConnectedHandler) MountBudgetAdjustments(r chi.Router, caches ...*AdjustmentCache) {
	var cache *AdjustmentCache
	if len(caches) > 0 && caches[0] != nil {
		cache = caches[0]
	} else {
		cache = NewAdjustmentCache(h.Store)
	}
	ctl := &budgetAdjustmentsController{h: h, cache: cache}

	r.Get("/{id}/adjustments", ctl.listBudget)
	r.Put("/{id}/adjustments", ctl.putBudget)
	r.Delete("/{id}/adjustments/{adj_id}", ctl.deleteBudget)
	r.Delete("/{id}/adjustments/{adj_prefix}/{adj_digest}", ctl.deleteBudgetSplit)
	r.Post("/{id}/top-ups", ctl.topUpBudget)

	r.Get("/override-groups/{group}/adjustments", ctl.listGroup)
	r.Put("/override-groups/{group}/adjustments", ctl.putGroup)
	r.Delete("/override-groups/{group}/adjustments/{adj_id}", ctl.deleteGroup)
	r.Delete("/override-groups/{group}/adjustments/{adj_prefix}/{adj_digest}", ctl.deleteGroupSplit)
	r.Post("/override-groups/{group}/top-ups", ctl.topUpGroup)
}

type budgetAdjustmentsController struct {
	h     *ConnectedHandler
	cache *AdjustmentCache
}

type adjustmentTargetSpec struct {
	kind      string
	id        string
	refBudget budgets.Budget
	members   []budgets.Budget
	scale     uint8
}

func (c *budgetAdjustmentsController) loadTarget(ctx context.Context, tenant, targetKind, targetID string) (adjustmentTargetSpec, error) {
	out := adjustmentTargetSpec{kind: targetKind, id: targetID}
	var meters map[string]quotaplex.Meter
	if eng := c.h.budgetEngine(tenant); eng != nil {
		meters = eng.PolicyMeters()
	}

	switch targetKind {
	case budgets.AdjustmentTargetBudget:
		rec, err := c.h.Store.Get(ctx, tenant, BudgetKind, targetID)
		if err != nil {
			return out, err
		}
		b, err := budgets.Decode(rec.ID, rec.Spec)
		if err == nil {
			err = b.Validate()
		}
		if err != nil {
			return out, fmt.Errorf("saved budget %q: %w: %v", rec.ID, errBudgetInvalid, err)
		}
		if !b.IsPartitioned() {
			return out, withField("partition", fmt.Errorf("budget %q is not partitioned; adjustments require per_principal or per_actor", b.ID))
		}
		scale, err := adjustmentTargetScale(b, meters)
		if err != nil {
			return out, withField("limit/currency", err)
		}
		out.refBudget = b
		out.members = []budgets.Budget{b}
		out.scale = scale
		return out, nil

	case budgets.AdjustmentTargetOverrideGroup:
		if strings.TrimSpace(targetID) == "" {
			return out, withField("override_group", fmt.Errorf("override_group is required"))
		}
		all, err := LoadBudgets(ctx, c.h.Store, tenant)
		if err != nil {
			return out, err
		}
		var members []budgets.Budget
		for _, b := range all {
			if b.OverrideGroup == targetID {
				members = append(members, b)
			}
		}
		if len(members) == 0 {
			return out, resources.ErrNotFound
		}
		ref := members[0]
		for _, b := range members {
			if !b.IsPartitioned() {
				return out, withField("partition", fmt.Errorf("override_group %q includes non-partitioned budget %q", targetID, b.ID))
			}
			if b.EffectivePartition() != ref.EffectivePartition() {
				return out, withField("partition", fmt.Errorf("override_group %q mixes incompatible partitions (%s vs %s)", targetID, ref.EffectivePartition(), b.EffectivePartition()))
			}
			if b.EffectiveUnit() != ref.EffectiveUnit() || b.EffectiveCurrency() != ref.EffectiveCurrency() {
				return out, withField("limit", fmt.Errorf("override_group %q mixes units or currencies (%s/%s vs %s/%s)", targetID, ref.EffectiveUnit(), ref.EffectiveCurrency(), b.EffectiveUnit(), b.EffectiveCurrency()))
			}
		}
		var maxScale uint8
		for _, b := range members {
			s, err := adjustmentTargetScale(b, meters)
			if err != nil {
				return out, withField("limit/currency", err)
			}
			if s > maxScale {
				maxScale = s
			}
		}
		out.refBudget = ref
		out.members = members
		out.scale = maxScale
		return out, nil
	default:
		return out, fmt.Errorf("invalid adjustment target kind %q", targetKind)
	}
}

func adjustmentTargetScale(b budgets.Budget, meters map[string]quotaplex.Meter) (uint8, error) {
	if b.EffectiveUnit() != budgets.UnitCost {
		return 0, nil
	}
	if len(meters) > 0 {
		scale, found, err := moneyScale(meters, b.EffectiveCurrency())
		if err != nil {
			return 0, err
		}
		if found {
			return scale, nil
		}
	}
	return budgetDrawScale(b, nil)
}

func writeAdjustmentTargetError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, resources.ErrNotFound) || errors.Is(err, resources.ErrConflict) {
		budgetStoreError(w, r, err)
		return
	}
	if errors.Is(err, errBudgetInvalid) {
		Error(w, r, http.StatusConflict, "BUDGETS_INVALID", err.Error())
		return
	}
	if _, ok := specErrorField(err); ok {
		budgetFieldError(w, r, err)
		return
	}
	var fe *budgets.FieldError
	if errors.As(err, &fe) {
		budgetFieldError(w, r, err)
		return
	}
	budgetStoreError(w, r, err)
}

func (c *budgetAdjustmentsController) listBudget(w http.ResponseWriter, r *http.Request) {
	c.list(w, r, budgets.AdjustmentTargetBudget, idParam(r))
}

func (c *budgetAdjustmentsController) listGroup(w http.ResponseWriter, r *http.Request) {
	c.list(w, r, budgets.AdjustmentTargetOverrideGroup, chi.URLParam(r, "group"))
}

func (c *budgetAdjustmentsController) list(w http.ResponseWriter, r *http.Request, targetKind, targetID string) {
	if !c.h.isOperator(r) {
		Error(w, r, http.StatusForbidden, "FORBIDDEN", "listing budget adjustments requires the admin or deployer role")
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

	if rawScope := strings.TrimSpace(r.URL.Query().Get("scope_key")); rawScope != "" {
		normScope, serr := normalizeBudgetScopeKey(target.refBudget, rawScope)
		if serr != nil {
			Error(w, r, http.StatusBadRequest, "INVALID_SCOPE_KEY", serr.Error())
			return
		}
		adjID := budgets.AdjustmentResourceID(targetKind, targetID, normScope)
		rec, gerr := c.h.Store.Get(r.Context(), tenant, budgets.KindAdjustment, adjID)
		if errors.Is(gerr, resources.ErrNotFound) {
			JSON(w, http.StatusOK, []resources.Record{})
			return
		}
		if gerr != nil {
			budgetStoreError(w, r, gerr)
			return
		}
		adj, derr := budgets.DecodeAdjustment(rec.ID, rec.Spec)
		if derr == nil {
			derr = adj.Validate()
		}
		if derr != nil || adj.TargetKind != targetKind || adj.TargetID != targetID {
			Error(w, r, http.StatusConflict, "BUDGETS_INVALID", "stored adjustment specification is invalid")
			return
		}
		JSON(w, http.StatusOK, []resources.Record{rec})
		return
	}

	records, err := c.h.Store.List(r.Context(), tenant, budgets.KindAdjustment)
	if err != nil {
		budgetStoreError(w, r, err)
		return
	}
	prefix := fmt.Sprintf("%s:%s/", targetKind, targetID)
	out := make([]resources.Record, 0)
	for _, rec := range records {
		if !strings.HasPrefix(rec.ID, prefix) {
			continue
		}
		adj, derr := budgets.DecodeAdjustment(rec.ID, rec.Spec)
		if derr == nil {
			derr = adj.Validate()
		}
		if derr != nil {
			Error(w, r, http.StatusConflict, "BUDGETS_INVALID", fmt.Sprintf("stored adjustment %q is invalid: %v", rec.ID, derr))
			return
		}
		if adj.TargetKind == targetKind && adj.TargetID == targetID {
			out = append(out, rec)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	JSON(w, http.StatusOK, out)
}

func (c *budgetAdjustmentsController) putBudget(w http.ResponseWriter, r *http.Request) {
	c.put(w, r, budgets.AdjustmentTargetBudget, idParam(r))
}

func (c *budgetAdjustmentsController) putGroup(w http.ResponseWriter, r *http.Request) {
	c.put(w, r, budgets.AdjustmentTargetOverrideGroup, chi.URLParam(r, "group"))
}

func (c *budgetAdjustmentsController) put(w http.ResponseWriter, r *http.Request, targetKind, targetID string) {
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
	expected, err := revision(r)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REVISION", "If-Match must be a revision")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, budgetMaxBody+1))
	if err != nil || len(raw) > budgetMaxBody {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "bounded JSON required")
		return
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "JSON object required")
		return
	}
	if err := modelapi.ValidateJSON(trimmed); err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", err.Error())
		return
	}
	var adj budgets.Adjustment
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&adj); err != nil {
		budgetFieldError(w, r, err)
		return
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "trailing JSON data")
		return
	}

	if adj.TargetKind != "" && adj.TargetKind != targetKind {
		budgetFieldError(w, r, withField("target_kind", fmt.Errorf("target_kind %q must equal %q", adj.TargetKind, targetKind)))
		return
	}
	if adj.TargetID != "" && adj.TargetID != targetID {
		budgetFieldError(w, r, withField("target_id", fmt.Errorf("target_id %q must equal %q", adj.TargetID, targetID)))
		return
	}
	adj.TargetKind = targetKind
	adj.TargetID = targetID

	queryScope := strings.TrimSpace(r.URL.Query().Get("scope_key"))
	if adj.ScopeKey == "" {
		adj.ScopeKey = queryScope
	} else if queryScope != "" {
		normQuery, qerr := normalizeBudgetScopeKey(target.refBudget, queryScope)
		normBody, berr := normalizeBudgetScopeKey(target.refBudget, adj.ScopeKey)
		if qerr != nil || berr != nil || normQuery != normBody {
			budgetFieldError(w, r, withField("scope_key", fmt.Errorf("scope_key query parameter conflicts with request body")))
			return
		}
	}
	normScope, err := normalizeBudgetScopeKey(target.refBudget, adj.ScopeKey)
	if err != nil {
		budgetFieldError(w, r, withField("scope_key", err))
		return
	}
	adj.ScopeKey = normScope

	adjID := budgets.AdjustmentResourceID(targetKind, targetID, normScope)
	if adj.ID != "" && adj.ID != adjID {
		budgetFieldError(w, r, withField("id", fmt.Errorf("id %q must equal canonical resource id %q", adj.ID, adjID)))
		return
	}
	adj.ID = adjID

	spec, err := json.Marshal(adj)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", err.Error())
		return
	}
	decoded, err := budgets.DecodeAdjustment(adjID, spec)
	if err == nil {
		err = decoded.Validate()
	}
	if err != nil {
		budgetFieldError(w, r, err)
		return
	}
	if err := c.validateEntriesAgainstTarget(tenant, target, decoded.Entries); err != nil {
		budgetFieldError(w, r, err)
		return
	}

	rec, err := c.h.Store.Put(r.Context(), resources.Record{
		TenantID: tenant,
		Kind:     budgets.KindAdjustment,
		ID:       adjID,
		Spec:     spec,
	}, expected)
	if err != nil {
		budgetStoreError(w, r, err)
		return
	}
	c.cache.Invalidate(tenant)
	w.Header().Set("ETag", fmt.Sprintf("\"%d\"", rec.Revision))
	JSON(w, http.StatusOK, rec)
}

func (c *budgetAdjustmentsController) validateEntriesAgainstTarget(tenant string, target adjustmentTargetSpec, entries []budgets.AdjustmentEntry) error {
	wantUnit := target.refBudget.EffectiveUnit()
	wantCurrency := target.refBudget.EffectiveCurrency()
	hasEngine := c.h.budgetEngine(tenant) != nil
	for i, e := range entries {
		prefix := fmt.Sprintf("entries/%d", i)
		if e.Unit != wantUnit {
			return withField(prefix+"/unit", fmt.Errorf("entry unit %q must match budget unit %q", e.Unit, wantUnit))
		}
		if e.Currency != wantCurrency {
			return withField(prefix+"/currency", fmt.Errorf("entry currency %q must match budget currency %q", e.Currency, wantCurrency))
		}
		entryScale := target.scale
		if wantUnit == budgets.UnitCost && !hasEngine {
			if _, frac, ok := strings.Cut(e.Amount, "."); ok && uint8(len(frac)) > entryScale {
				if len(frac) > 18 {
					return withField(prefix+"/amount", fmt.Errorf("amount %q exceeds maximum cost precision", e.Amount))
				}
				entryScale = uint8(len(frac))
			}
		}
		if _, err := budgets.ParseAmount(e.Amount, entryScale); err != nil {
			return withField(prefix+"/amount", err)
		}
	}
	return nil
}

func (c *budgetAdjustmentsController) deleteBudget(w http.ResponseWriter, r *http.Request) {
	c.del(w, r, budgets.AdjustmentTargetBudget, idParam(r), chi.URLParam(r, "adj_id"))
}

func (c *budgetAdjustmentsController) deleteBudgetSplit(w http.ResponseWriter, r *http.Request) {
	c.del(w, r, budgets.AdjustmentTargetBudget, idParam(r), chi.URLParam(r, "adj_prefix")+"/"+chi.URLParam(r, "adj_digest"))
}

func (c *budgetAdjustmentsController) deleteGroup(w http.ResponseWriter, r *http.Request) {
	c.del(w, r, budgets.AdjustmentTargetOverrideGroup, chi.URLParam(r, "group"), chi.URLParam(r, "adj_id"))
}

func (c *budgetAdjustmentsController) deleteGroupSplit(w http.ResponseWriter, r *http.Request) {
	c.del(w, r, budgets.AdjustmentTargetOverrideGroup, chi.URLParam(r, "group"), chi.URLParam(r, "adj_prefix")+"/"+chi.URLParam(r, "adj_digest"))
}

func (c *budgetAdjustmentsController) del(w http.ResponseWriter, r *http.Request, targetKind, targetID, rawAdjID string) {
	if !c.h.requireBudgetAdministrator(w, r) {
		return
	}
	tenant, ok := c.h.tenant(w, r)
	if !ok {
		return
	}
	expected, err := revision(r)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REVISION", "If-Match must be a revision")
		return
	}
	if expected == 0 {
		Error(w, r, http.StatusPreconditionRequired, "REVISION_REQUIRED", "If-Match revision required")
		return
	}

	adjID, err := resolveTargetAdjustmentID(targetKind, targetID, rawAdjID)
	if err != nil {
		budgetFieldError(w, r, withField("adj_id", err))
		return
	}

	if err := c.h.Store.Delete(r.Context(), tenant, budgets.KindAdjustment, adjID, expected); err != nil {
		budgetStoreError(w, r, err)
		return
	}
	c.cache.Invalidate(tenant)
	w.WriteHeader(http.StatusNoContent)
}

func resolveTargetAdjustmentID(targetKind, targetID, raw string) (string, error) {
	candidate := strings.TrimSpace(raw)
	if strings.Contains(candidate, "%") {
		if unescaped, err := url.PathUnescape(candidate); err == nil {
			candidate = unescaped
		}
	}
	prefix := fmt.Sprintf("%s:%s/", targetKind, targetID)
	if !strings.HasPrefix(candidate, prefix) {
		return "", fmt.Errorf("adjustment id %q does not belong to %s %q", raw, targetKind, targetID)
	}
	digest := strings.TrimPrefix(candidate, prefix)
	if len(digest) != 64 {
		return "", fmt.Errorf("adjustment id %q must end with a 64-char SHA-256 hex digest", raw)
	}
	decoded, err := hex.DecodeString(digest)
	if err != nil || len(decoded) != 32 || hex.EncodeToString(decoded) != digest {
		return "", fmt.Errorf("adjustment id %q must use lowercase SHA-256 hex", raw)
	}
	return candidate, nil
}

type topUpRequest struct {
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

func (c *budgetAdjustmentsController) topUpBudget(w http.ResponseWriter, r *http.Request) {
	c.topUp(w, r, budgets.AdjustmentTargetBudget, idParam(r))
}

func (c *budgetAdjustmentsController) topUpGroup(w http.ResponseWriter, r *http.Request) {
	c.topUp(w, r, budgets.AdjustmentTargetOverrideGroup, chi.URLParam(r, "group"))
}

func (c *budgetAdjustmentsController) topUp(w http.ResponseWriter, r *http.Request, targetKind, targetID string) {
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

	hasIfMatch := len(r.Header.Values("If-Match")) > 0
	var explicitRev uint64
	if hasIfMatch {
		explicitRev, err = revision(r)
		if err != nil {
			Error(w, r, http.StatusBadRequest, "INVALID_REVISION", "If-Match must be a revision")
			return
		}
	}

	raw, err := io.ReadAll(io.LimitReader(r.Body, budgetMaxBody+1))
	if err != nil || len(raw) > budgetMaxBody {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "bounded JSON required")
		return
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "JSON object required")
		return
	}
	if err := modelapi.ValidateJSON(trimmed); err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", err.Error())
		return
	}
	var req topUpRequest
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		budgetFieldError(w, r, err)
		return
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "trailing JSON data")
		return
	}

	normScope, err := normalizeBudgetScopeKey(target.refBudget, req.ScopeKey)
	if err != nil {
		budgetFieldError(w, r, withField("scope_key", err))
		return
	}

	wantUnit := target.refBudget.EffectiveUnit()
	wantCurrency := target.refBudget.EffectiveCurrency()
	unit := strings.TrimSpace(req.Unit)
	if unit == "" {
		unit = wantUnit
	} else if unit != wantUnit {
		budgetFieldError(w, r, withField("unit", fmt.Errorf("unit %q must match budget unit %q", unit, wantUnit)))
		return
	}
	currency := strings.TrimSpace(req.Currency)
	if wantUnit == budgets.UnitCost {
		if currency == "" {
			currency = wantCurrency
		} else if currency != wantCurrency {
			budgetFieldError(w, r, withField("currency", fmt.Errorf("currency %q must match budget currency %q", currency, wantCurrency)))
			return
		}
	} else if currency != "" {
		budgetFieldError(w, r, withField("currency", fmt.Errorf("currency applies only to cost budgets")))
		return
	}

	scale := target.scale
	if wantUnit == budgets.UnitCost && c.h.budgetEngine(tenant) == nil {
		if _, frac, ok := strings.Cut(req.Amount, "."); ok && uint8(len(frac)) > scale {
			if len(frac) > 18 {
				budgetFieldError(w, r, withField("amount", fmt.Errorf("amount %q exceeds maximum cost precision", req.Amount)))
				return
			}
			scale = uint8(len(frac))
		}
	}
	parsedAmount, err := budgets.ParseAmount(req.Amount, scale)
	if err != nil {
		budgetFieldError(w, r, withField("amount", err))
		return
	}
	if parsedAmount <= 0 {
		budgetFieldError(w, r, withField("amount", fmt.Errorf("top-up amount must be positive")))
		return
	}

	now := c.h.now().UTC()
	var exp time.Time
	switch {
	case req.ExpiresAt != nil && req.ExpiresInSeconds != 0:
		budgetFieldError(w, r, withField("expires_at", fmt.Errorf("specify expires_at or expires_in_seconds, not both")))
		return
	case req.ExpiresAt != nil:
		exp = req.ExpiresAt.UTC()
		if exp.IsZero() || !exp.After(now) {
			budgetFieldError(w, r, withField("expires_at", fmt.Errorf("expires_at must be in the future")))
			return
		}
	case req.ExpiresInSeconds > 0:
		const maxTopUpSeconds = 100 * 365 * 86400
		if req.ExpiresInSeconds > maxTopUpSeconds {
			budgetFieldError(w, r, withField("expires_in_seconds", fmt.Errorf("expires_in_seconds exceeds maximum duration")))
			return
		}
		exp = now.Add(time.Duration(req.ExpiresInSeconds) * time.Second)
	default:
		budgetFieldError(w, r, withField("expires_at", fmt.Errorf("future expires_at or positive expires_in_seconds is required")))
		return
	}

	entryID := strings.TrimSpace(req.EntryID)
	if entryID == "" {
		var b [8]byte
		if _, rerr := rand.Read(b[:]); rerr != nil {
			Error(w, r, http.StatusServiceUnavailable, "INTERNAL_ERROR", "unable to allocate top-up entry id")
			return
		}
		entryID = "tu-" + hex.EncodeToString(b[:])
	}

	var grantedBy string
	if identity := GetWIFIdentity(r.Context()); identity != nil {
		grantedBy = boundedPrintable(identity.PrincipalID, 256)
	}

	entry := budgets.AdjustmentEntry{
		ID:          entryID,
		Mode:        budgets.AdjustmentModeTopUp,
		Unit:        unit,
		Currency:    currency,
		Amount:      req.Amount,
		WindowID:    req.WindowID,
		Model:       req.Model,
		WindowStart: req.WindowStart,
		ExpiresAt:   &exp,
		Reason:      req.Reason,
		GrantedBy:   grantedBy,
		CreatedAt:   now,
	}

	adjID := budgets.AdjustmentResourceID(targetKind, targetID, normScope)
	const maxCASRetries = 8
	for attempt := 0; attempt < maxCASRetries; attempt++ {
		var expectedRev uint64
		var adj budgets.Adjustment
		rec, gerr := c.h.Store.Get(r.Context(), tenant, budgets.KindAdjustment, adjID)
		switch {
		case errors.Is(gerr, resources.ErrNotFound):
			if hasIfMatch && explicitRev != 0 {
				budgetStoreError(w, r, resources.ErrConflict)
				return
			}
			expectedRev = 0
			adj = budgets.Adjustment{
				ID:         adjID,
				TargetKind: targetKind,
				TargetID:   targetID,
				ScopeKey:   normScope,
			}
		case gerr != nil:
			budgetStoreError(w, r, gerr)
			return
		default:
			if hasIfMatch && explicitRev != rec.Revision {
				budgetStoreError(w, r, resources.ErrConflict)
				return
			}
			expectedRev = rec.Revision
			adj, err = budgets.DecodeAdjustment(rec.ID, rec.Spec)
			if err == nil {
				err = adj.Validate()
			}
			if err != nil {
				Error(w, r, http.StatusConflict, "BUDGETS_INVALID", fmt.Sprintf("saved adjustment %q is invalid: %v", rec.ID, err))
				return
			}
			if len(adj.Entries) >= budgets.MaxAdjustmentEntries {
				budgetFieldError(w, r, withField("entries", fmt.Errorf("at most %d adjustment entries per principal", budgets.MaxAdjustmentEntries)))
				return
			}
		}

		adj.Entries = append(adj.Entries, entry)
		if err := adj.Validate(); err != nil {
			budgetFieldError(w, r, err)
			return
		}
		spec, merr := json.Marshal(adj)
		if merr != nil {
			Error(w, r, http.StatusBadRequest, "INVALID_SPEC", merr.Error())
			return
		}
		saved, perr := c.h.Store.Put(r.Context(), resources.Record{
			TenantID: tenant,
			Kind:     budgets.KindAdjustment,
			ID:       adjID,
			Spec:     spec,
		}, expectedRev)
		if perr == nil {
			c.cache.Invalidate(tenant)
			w.Header().Set("ETag", fmt.Sprintf("\"%d\"", saved.Revision))
			JSON(w, http.StatusOK, saved)
			return
		}
		if errors.Is(perr, resources.ErrConflict) && !hasIfMatch && attempt+1 < maxCASRetries {
			continue
		}
		budgetStoreError(w, r, perr)
		return
	}
}

func boundedPrintable(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > maxLen || !utf8.ValidString(s) {
		return ""
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return ""
		}
	}
	return s
}

var _ AdjustmentSource = (*AdjustmentCache)(nil)
var _ models.APIError
