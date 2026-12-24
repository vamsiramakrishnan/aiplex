package api

import (
	"bytes"
	"container/list"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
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
	"golang.org/x/sync/singleflight"
)

const maxAdjustmentCacheItemsPerTenant = 65536

var errAdjustmentCacheRetry = errors.New("adjustment cache invalidated during fetch")

// AdjustmentSource supplies per-principal or per-actor budget adjustments.
type AdjustmentSource interface {
	Get(ctx context.Context, tenantID, targetKind, targetID, scopeKey string) (*budgets.Adjustment, bool, error)
	Invalidate(tenantID string)
}

type adjustmentCacheItem struct {
	at    time.Time
	found bool
	adj   *budgets.Adjustment
	elem  *list.Element
}

type adjustmentTenantCache struct {
	gen        uint64
	hasVersion bool
	version    uint64
	lru        *list.List
	keyGen     map[string]uint64
	items      map[string]*adjustmentCacheItem
}

type adjustmentFetchResult struct {
	found bool
	adj   *budgets.Adjustment
}

// AdjustmentCache is the registry-backed AdjustmentSource with O(1) SHA-256
// resource lookup, targeted per-key invalidation, bounded per-tenant LRU
// eviction, per-key cold-fetch singleflight deduplication, and fail-closed
// detection of external store version changes.
type AdjustmentCache struct {
	Store resources.Store
	TTL   time.Duration
	Now   func() time.Time

	mu      sync.Mutex
	entries map[string]*adjustmentTenantCache
	sf      singleflight.Group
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

func newAdjustmentTenantCache(gen uint64, hasVersion bool, version uint64) *adjustmentTenantCache {
	return &adjustmentTenantCache{
		gen:        gen,
		hasVersion: hasVersion,
		version:    version,
		lru:        list.New(),
		keyGen:     map[string]uint64{},
		items:      map[string]*adjustmentCacheItem{},
	}
}

func (tc *adjustmentTenantCache) ensureInit() {
	if tc.lru == nil {
		tc.lru = list.New()
	}
	if tc.keyGen == nil {
		tc.keyGen = map[string]uint64{}
	}
	if tc.items == nil {
		tc.items = map[string]*adjustmentCacheItem{}
	}
}

func (tc *adjustmentTenantCache) deleteItem(adjID string) {
	tc.ensureInit()
	tc.keyGen[adjID]++
	if old := tc.items[adjID]; old != nil {
		if old.elem != nil {
			tc.lru.Remove(old.elem)
		}
		delete(tc.items, adjID)
	}
}

func (tc *adjustmentTenantCache) upsert(adjID string, item *adjustmentCacheItem) {
	tc.ensureInit()
	if old := tc.items[adjID]; old != nil {
		old.at = item.at
		old.found = item.found
		old.adj = item.adj
		if old.elem != nil {
			tc.lru.MoveToFront(old.elem)
		} else {
			old.elem = tc.lru.PushFront(adjID)
		}
		return
	}
	item.elem = tc.lru.PushFront(adjID)
	tc.items[adjID] = item
	for len(tc.items) > maxAdjustmentCacheItemsPerTenant {
		oldest := tc.lru.Back()
		if oldest == nil {
			break
		}
		id, _ := oldest.Value.(string)
		tc.lru.Remove(oldest)
		delete(tc.items, id)
	}
}

func adjustmentSFKey(tenantID, adjID string) string {
	return tenantID + "\x00" + adjID
}

// Invalidate drops all cached adjustments for tenantID, including any in-flight read.
func (c *AdjustmentCache) Invalidate(tenantID string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.entries == nil {
		c.entries = map[string]*adjustmentTenantCache{}
	}
	prev := c.entries[tenantID]
	var gen uint64 = 1
	if prev != nil {
		gen = prev.gen + 1
	}
	c.entries[tenantID] = newAdjustmentTenantCache(gen, false, 0)
	c.mu.Unlock()
}

// InvalidateKey evicts only the single cached adjustment targeting
// (targetKind, targetID, scopeKey) for tenantID while preserving all other keys.
func (c *AdjustmentCache) InvalidateKey(tenantID, targetKind, targetID, scopeKey string) {
	if c == nil || tenantID == "" || targetID == "" || scopeKey == "" {
		return
	}
	adjID := budgets.AdjustmentResourceID(targetKind, targetID, scopeKey)
	version, hasVersion := c.kindVersion(tenantID)
	c.mu.Lock()
	if tc := c.entries[tenantID]; tc != nil {
		tc.deleteItem(adjID)
		if hasVersion {
			if tc.hasVersion {
				switch version {
				case tc.version + 1:
					tc.version = version
				case tc.version:
				default:
					c.entries[tenantID] = newAdjustmentTenantCache(tc.gen+1, true, version)
				}
			} else {
				c.entries[tenantID] = newAdjustmentTenantCache(tc.gen+1, true, version)
			}
		}
	}
	c.mu.Unlock()
	c.sf.Forget(adjustmentSFKey(tenantID, adjID))
}

// NoteLocalWrite evicts resourceID from tenantID's cache and accounts for one
// committed local VersionedStore write so unaffected cached keys stay warm.
func (c *AdjustmentCache) NoteLocalWrite(tenantID, resourceID string) {
	if resourceID == "" {
		return
	}
	c.NoteLocalWrites(tenantID, resourceID)
}

// NoteLocalWrites evicts resourceIDs from tenantID's cache and accounts for
// len(resourceIDs) committed local writes against KindVersion.
func (c *AdjustmentCache) NoteLocalWrites(tenantID string, resourceIDs ...string) {
	if c == nil || tenantID == "" || len(resourceIDs) == 0 {
		return
	}
	var written uint64
	for _, id := range resourceIDs {
		if id != "" {
			written++
		}
	}
	if written == 0 {
		return
	}
	version, hasVersion := c.kindVersion(tenantID)
	c.mu.Lock()
	tc := c.entries[tenantID]
	if tc != nil {
		for _, id := range resourceIDs {
			if id != "" {
				tc.deleteItem(id)
			}
		}
		if hasVersion {
			if tc.hasVersion {
				switch version {
				case tc.version + written:
					tc.version = version
				case tc.version:
				default:
					c.entries[tenantID] = newAdjustmentTenantCache(tc.gen+1, true, version)
				}
			} else {
				c.entries[tenantID] = newAdjustmentTenantCache(tc.gen+1, true, version)
			}
		}
	}
	c.mu.Unlock()
	for _, id := range resourceIDs {
		if id != "" {
			c.sf.Forget(adjustmentSFKey(tenantID, id))
		}
	}
}

func (c *AdjustmentCache) syncTenantLocked(tenantID string, hasVersion bool, version uint64) *adjustmentTenantCache {
	if c.entries == nil {
		c.entries = map[string]*adjustmentTenantCache{}
	}
	tc := c.entries[tenantID]
	if tc == nil {
		tc = newAdjustmentTenantCache(1, hasVersion, version)
		c.entries[tenantID] = tc
		return tc
	}
	tc.ensureInit()
	if hasVersion && (!tc.hasVersion || tc.version != version) {
		tc = newAdjustmentTenantCache(tc.gen+1, true, version)
		c.entries[tenantID] = tc
	}
	return tc
}

func (c *AdjustmentCache) kindVersion(tenantID string) (uint64, bool) {
	if vs, ok := c.Store.(resources.VersionedStore); ok {
		return vs.KindVersion(tenantID, budgets.KindAdjustment), true
	}
	return 0, false
}

func (c *AdjustmentCache) lookupCached(tenantID, adjID string, ttl time.Duration) (*budgets.Adjustment, bool, bool) {
	now := c.now()
	version, hasVersion := c.kindVersion(tenantID)
	c.mu.Lock()
	defer c.mu.Unlock()
	tc := c.syncTenantLocked(tenantID, hasVersion, version)
	item := tc.items[adjID]
	if item != nil && now.Sub(item.at) < ttl {
		if item.elem != nil {
			tc.lru.MoveToFront(item.elem)
		}
		return cloneAdjustment(item.adj), item.found, true
	}
	return nil, false, false
}

func (c *AdjustmentCache) lookupID(ctx context.Context, tenantID, targetKind, targetID, scopeKey string) (string, error) {
	if c == nil || c.Store == nil {
		return "", fmt.Errorf("adjustment store unavailable")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if tenantID == "" || targetID == "" || scopeKey == "" {
		return "", fmt.Errorf("tenant_id, target_id, and scope_key are required")
	}
	if targetKind != budgets.AdjustmentTargetBudget && targetKind != budgets.AdjustmentTargetOverrideGroup {
		return "", fmt.Errorf("invalid adjustment target_kind %q", targetKind)
	}
	return budgets.AdjustmentResourceID(targetKind, targetID, scopeKey), nil
}

// A protected admission must not reuse a cached hit, miss, or read that began
// before a portal update committed on another replica.
type directAdjustmentSource struct{ *AdjustmentCache }

func (d directAdjustmentSource) Get(ctx context.Context, tenantID, targetKind, targetID, scopeKey string) (*budgets.Adjustment, bool, error) {
	adjID, err := d.lookupID(ctx, tenantID, targetKind, targetID, scopeKey)
	if err != nil {
		return nil, false, err
	}
	return d.readAdjustment(ctx, tenantID, targetKind, targetID, scopeKey, adjID)
}

func (c *AdjustmentCache) readAdjustment(ctx context.Context, tenantID, targetKind, targetID, scopeKey, adjID string) (*budgets.Adjustment, bool, error) {
	rec, err := c.Store.Get(ctx, tenantID, budgets.KindAdjustment, adjID)
	if errors.Is(err, resources.ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	adj, err := decodeValidatedAdjustment(rec, tenantID, targetKind, targetID, scopeKey)
	return adj, err == nil, err
}

// Get returns the Adjustment targeting (targetKind, targetID, scopeKey) for tenantID.
// Missing records return (nil, false, nil). Store errors or invalid saved specs fail closed.
func (c *AdjustmentCache) Get(ctx context.Context, tenantID, targetKind, targetID, scopeKey string) (*budgets.Adjustment, bool, error) {
	adjID, err := c.lookupID(ctx, tenantID, targetKind, targetID, scopeKey)
	if err != nil {
		return nil, false, err
	}
	ttl := c.TTL
	if ttl <= 0 {
		ttl = budgetCacheTTL
	}
	sfKey := adjustmentSFKey(tenantID, adjID)

	for {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		if adj, found, ok := c.lookupCached(tenantID, adjID, ttl); ok {
			return adj, found, nil
		}
		val, err, _ := c.sf.Do(sfKey, func() (any, error) {
			return c.fetchAndStore(ctx, tenantID, targetKind, targetID, scopeKey, adjID)
		})
		if errors.Is(err, errAdjustmentCacheRetry) {
			continue
		}
		if err != nil {
			return nil, false, err
		}
		res, _ := val.(adjustmentFetchResult)
		return cloneAdjustment(res.adj), res.found, nil
	}
}

func (c *AdjustmentCache) fetchAndStore(ctx context.Context, tenantID, targetKind, targetID, scopeKey, adjID string) (adjustmentFetchResult, error) {
	version, hasVersion := c.kindVersion(tenantID)
	c.mu.Lock()
	tc := c.syncTenantLocked(tenantID, hasVersion, version)
	gen := tc.gen
	keyGen := tc.keyGen[adjID]
	c.mu.Unlock()

	storedAdj, found, err := c.readAdjustment(ctx, tenantID, targetKind, targetID, scopeKey, adjID)
	if err != nil {
		c.retireAdjustmentCacheItem(tenantID, adjID, gen)
		return adjustmentFetchResult{}, err
	}
	checkedAt := c.now()

	c.mu.Lock()
	cur := c.entries[tenantID]
	if cur == nil || cur.gen != gen || cur.keyGen[adjID] != keyGen {
		c.mu.Unlock()
		return adjustmentFetchResult{}, errAdjustmentCacheRetry
	}
	if hasVersion {
		if curVer, _ := c.kindVersion(tenantID); curVer != version {
			c.mu.Unlock()
			return adjustmentFetchResult{}, errAdjustmentCacheRetry
		}
	}
	cur.upsert(adjID, &adjustmentCacheItem{at: checkedAt, found: found, adj: cloneAdjustment(storedAdj)})
	c.mu.Unlock()
	return adjustmentFetchResult{found: found, adj: cloneAdjustment(storedAdj)}, nil
}

func decodeValidatedAdjustment(rec resources.Record, tenantID, targetKind, targetID, scopeKey string) (*budgets.Adjustment, error) {
	if rec.TenantID != tenantID || rec.Kind != budgets.KindAdjustment {
		return nil, fmt.Errorf("saved budget adjustment %q: %w: namespace mismatch", rec.ID, errBudgetInvalid)
	}
	adj, decErr := budgets.DecodeAdjustment(rec.ID, rec.Spec)
	if decErr == nil {
		decErr = adj.Validate()
	}
	if decErr == nil && (adj.TargetKind != targetKind || adj.TargetID != targetID || adj.ScopeKey != scopeKey) {
		decErr = fmt.Errorf("target/scope mismatch (%s/%s/%s)", adj.TargetKind, adj.TargetID, adj.ScopeKey)
	}
	if decErr != nil {
		return nil, fmt.Errorf("saved budget adjustment %q: %w: %v", rec.ID, errBudgetInvalid, decErr)
	}
	return &adj, nil
}

func (c *AdjustmentCache) retireAdjustmentCacheItem(tenantID, adjID string, gen uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if cur := c.entries[tenantID]; cur != nil && cur.gen == gen && cur.items != nil {
		cur.deleteItem(adjID)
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
	r.Post("/{id}/adjustments:bulk", ctl.bulkAdjustBudget)
	r.Delete("/{id}/adjustments/{adj_id}", ctl.deleteBudget)
	r.Delete("/{id}/adjustments/{adj_prefix}/{adj_digest}", ctl.deleteBudgetSplit)
	r.Post("/{id}/top-ups", ctl.topUpBudget)

	r.Get("/override-groups/{group}/adjustments", ctl.listGroup)
	r.Put("/override-groups/{group}/adjustments", ctl.putGroup)
	r.Post("/override-groups/{group}/adjustments:bulk", ctl.bulkGroup)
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
			return out, withField("partition", fmt.Errorf("budget %q must be partitioned to accept adjustments", b.ID))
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

// Validate selectors before committing any grant or its permanent replay
// marker. Group members may have different window IDs. At least one member
// must have the named window, and each member must accept the time pins.
func (t adjustmentTargetSpec) validateAdjustment(adj budgets.Adjustment) error {
	members := t.members
	if len(members) == 0 {
		members = []budgets.Budget{t.refBudget}
	}
	for _, member := range members {
		if err := adj.ValidateForBudget(member); err != nil {
			return err
		}
	}
	for i, entry := range adj.Entries {
		if entry.WindowID == "" {
			continue
		}
		if !slices.ContainsFunc(members, func(b budgets.Budget) bool {
			return budgetHasWindowID(b, entry.WindowID)
		}) {
			return withField(fmt.Sprintf("entries/%d/window_id", i), fmt.Errorf("%s %q has no window %q", t.kind, t.id, entry.WindowID))
		}
	}
	return nil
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
	tenant, ok := c.h.budgetAdjustmentTenant(w, r, targetKind, targetID)
	if !ok {
		return
	}
	target, err := c.loadTarget(r.Context(), tenant, targetKind, targetID)
	if err != nil {
		writeAdjustmentTargetError(w, r, err)
		return
	}

	q, paged, ok := resourcePageQuery(w, r)
	if !ok {
		return
	}

	if rawScope := strings.TrimSpace(r.URL.Query().Get("scope_key")); rawScope != "" {
		if paged {
			budgetFieldError(w, r, withField("scope_key", fmt.Errorf("scope_key cannot be combined with limit or cursor")))
			return
		}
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

	prefix := fmt.Sprintf("%s:%s/", targetKind, targetID)
	validateRecord := func(rec resources.Record) bool {
		adj, derr := budgets.DecodeAdjustment(rec.ID, rec.Spec)
		if derr == nil {
			derr = adj.Validate()
		}
		if derr != nil {
			Error(w, r, http.StatusConflict, "BUDGETS_INVALID", fmt.Sprintf("stored adjustment %q is invalid: %v", rec.ID, derr))
			return false
		}
		if adj.TargetKind != targetKind || adj.TargetID != targetID {
			Error(w, r, http.StatusConflict, "BUDGETS_INVALID", fmt.Sprintf("stored adjustment %q does not belong to %s %q", rec.ID, targetKind, targetID))
			return false
		}
		return true
	}

	if paged {
		q.Prefix = prefix
		if _, _, nerr := resources.NormalizeQuery(tenant, budgets.KindAdjustment, q); nerr != nil {
			Error(w, r, http.StatusBadRequest, "INVALID_PAGE", nerr.Error())
			return
		}
		page, perr := resources.ListPage(r.Context(), c.h.Store, tenant, budgets.KindAdjustment, q)
		if perr != nil {
			if errors.Is(perr, resources.ErrInvalidQuery) {
				Error(w, r, http.StatusBadRequest, "INVALID_PAGE", perr.Error())
				return
			}
			budgetStoreError(w, r, perr)
			return
		}
		if page.Records == nil {
			page.Records = []resources.Record{}
		}
		for _, rec := range page.Records {
			if !validateRecord(rec) {
				return
			}
		}
		JSON(w, http.StatusOK, page)
		return
	}

	out := make([]resources.Record, 0)
	cursor := ""
	for {
		page, perr := resources.ListPage(r.Context(), c.h.Store, tenant, budgets.KindAdjustment, resources.Query{
			Prefix: prefix,
			Limit:  resources.MaxLimit,
			Cursor: cursor,
		})
		if perr != nil {
			budgetStoreError(w, r, perr)
			return
		}
		for _, rec := range page.Records {
			if !validateRecord(rec) {
				return
			}
			out = append(out, rec)
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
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
	tenant, ok := c.h.budgetAdjustmentTenant(w, r, targetKind, targetID)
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

	if err := target.validateAdjustment(adj); err != nil {
		budgetFieldError(w, r, err)
		return
	}
	if err := c.validateEntriesAgainstTarget(tenant, target, adj.Entries); err != nil {
		budgetFieldError(w, r, err)
		return
	}

	var prior budgets.Adjustment
	current, err := c.h.Store.Get(r.Context(), tenant, budgets.KindAdjustment, adjID)
	switch {
	case errors.Is(err, resources.ErrNotFound) && expected == 0:
		// A create still has to claim any newly supplied grant IDs.
	case errors.Is(err, resources.ErrNotFound) || err == nil && current.Revision != expected:
		budgetStoreError(w, r, resources.ErrConflict)
		return
	case err != nil:
		budgetStoreError(w, r, err)
		return
	default:
		prior, err = budgets.DecodeAdjustment(current.ID, current.Spec)
		if err != nil || prior.Validate() != nil {
			Error(w, r, http.StatusConflict, "BUDGETS_INVALID", "stored adjustment specification is invalid")
			return
		}
	}
	if err := c.validateGrantTransition(r.Context(), tenant, prior, adj); err != nil {
		writeGrantTransitionError(w, r, err)
		return
	}
	stampOverrides(adj.Entries, prior.Entries, c.h.now())
	spec, err := json.Marshal(adj)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", err.Error())
		return
	}
	markers := newGrantMarkerIDs(prior, adj)
	rec, err := c.saveWithGrantMarkers(r.Context(), resources.Record{
		TenantID: tenant,
		Kind:     budgets.KindAdjustment,
		ID:       adjID,
		Spec:     spec,
	}, expected, markers...)
	if err != nil {
		budgetStoreError(w, r, err)
		return
	}
	c.cache.NoteLocalWrite(tenant, rec.ID)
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
	tenant, ok := c.h.budgetAdjustmentTenant(w, r, targetKind, targetID)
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
	c.cache.NoteLocalWrite(tenant, adjID)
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
	tenant, ok := c.h.budgetAdjustmentTenant(w, r, targetKind, targetID)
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
	var input struct {
		topUpRequest
		EntryID json.RawMessage `json:"entry_id"`
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&input); err != nil {
		budgetFieldError(w, r, err)
		return
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		Error(w, r, http.StatusBadRequest, "INVALID_SPEC", "trailing JSON data")
		return
	}

	req := input.topUpRequest
	keyed := input.EntryID != nil
	if keyed {
		if err := json.Unmarshal(input.EntryID, &req.EntryID); err != nil || strings.TrimSpace(req.EntryID) == "" {
			budgetFieldError(w, r, withField("entry_id", fmt.Errorf("supply a non-empty entry_id or omit it to generate one")))
			return
		}
		req.EntryID = strings.TrimSpace(req.EntryID)
	}
	normScope, err := normalizeBudgetScopeKey(target.refBudget, req.ScopeKey)
	if err != nil {
		budgetFieldError(w, r, withField("scope_key", err))
		return
	}

	if !keyed {
		var b [8]byte
		if _, rerr := rand.Read(b[:]); rerr != nil {
			Error(w, r, http.StatusServiceUnavailable, "INTERNAL_ERROR", "unable to allocate top-up entry id")
			return
		}
		req.EntryID = "tu-" + hex.EncodeToString(b[:])
	}

	var grantedBy string
	if identity := GetWIFIdentity(r.Context()); identity != nil {
		grantedBy = boundedPrintable(identity.PrincipalID, 256)
	}
	now := c.h.now().UTC()
	entry, err := c.buildTopUpEntry(tenant, target, "", req, grantedBy, now)
	if err != nil {
		budgetFieldError(w, r, err)
		return
	}
	adjID := budgets.AdjustmentResourceID(targetKind, targetID, normScope)
	var markers []string
	if keyed {
		markers = []string{grantMarkerID(adjID, entry.ID)}
	}
	used := false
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
			// Check after every CAS conflict, including a retry racing a grant
			// on another replica. A full record still accepts a replay.
			matched, stop := checkExistingTopUp(w, r, adj.Entries, entry, req.ExpiresAt != nil)
			if stop {
				return
			}
			if matched {
				w.Header().Set("ETag", fmt.Sprintf("\"%d\"", rec.Revision))
				w.Header().Set("X-Aiplex-Top-Up-Status", "unchanged")
				JSON(w, http.StatusOK, rec)
				return
			}
		}
		if used {
			writeGrantTransitionError(w, r, errTopUpRetired)
			return
		}
		// At capacity or after expiry a retired key must still be recognized,
		// even when a new write would fail validation before reaching the CAS.
		if keyed && (len(adj.Entries) == budgets.MaxAdjustmentEntries || !entry.ExpiresAt.After(now)) {
			used, err = c.hasGrantMarker(r.Context(), tenant, markers[0])
			if err != nil {
				budgetStoreError(w, r, err)
				return
			}
			if used {
				if attempt+1 == maxCASRetries {
					budgetStoreError(w, r, resources.ErrConflict)
					return
				}
				continue
			}
		}
		if !entry.ExpiresAt.After(now) {
			budgetFieldError(w, r, withField("expires_at", fmt.Errorf("expires_at must be in the future")))
			return
		}
		if len(adj.Entries) == budgets.MaxAdjustmentEntries {
			if err := c.retireExpiredGrant(r.Context(), tenant, &adj, now); err != nil {
				budgetStoreError(w, r, err)
				return
			}
		}
		adj.Entries = append(adj.Entries, entry)
		if err := target.validateAdjustment(adj); err != nil {
			budgetFieldError(w, r, err)
			return
		}
		spec, merr := json.Marshal(adj)
		if merr != nil {
			Error(w, r, http.StatusBadRequest, "INVALID_SPEC", merr.Error())
			return
		}
		saved, perr := c.saveWithGrantMarkers(r.Context(), resources.Record{
			TenantID: tenant,
			Kind:     budgets.KindAdjustment,
			ID:       adjID,
			Spec:     spec,
		}, expectedRev, markers...)
		if perr == nil {
			c.cache.NoteLocalWrite(tenant, saved.ID)
			w.Header().Set("ETag", fmt.Sprintf("\"%d\"", saved.Revision))
			JSON(w, http.StatusOK, saved)
			return
		}
		if errors.Is(perr, resources.ErrConflict) && attempt+1 < maxCASRetries {
			// Check the marker after a conflict. Re-read the adjustment next
			// so a racing grant is distinguished from a removed grant.
			if keyed {
				used, err = c.hasGrantMarker(r.Context(), tenant, markers[0])
				if err != nil {
					budgetStoreError(w, r, err)
					return
				}
			}
			if used || !hasIfMatch {
				continue
			}
		}
		budgetStoreError(w, r, perr)
		return
	}
}

var (
	errTopUpConflict = errors.New("a keyed top-up cannot be edited. Remove it and use a new entry_id for a new grant")
	errTopUpRetired  = errors.New("this entry_id was granted and subsequently removed. Use a new entry_id for a new grant")
)

func grantMarkerID(adjID, entryID string) string {
	digest := sha256.Sum256([]byte(adjID + "\x00" + entryID))
	return "grant:" + hex.EncodeToString(digest[:])
}

func (c *budgetAdjustmentsController) hasGrantMarker(ctx context.Context, tenant, markerID string) (bool, error) {
	_, err := c.h.Store.Get(ctx, tenant, budgets.KindAdjustment, markerID)
	if errors.Is(err, resources.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// Allow a keyed grant to be retained verbatim or removed. Replacements
// must not alter its terms, rewrite its attribution or restore it later.
// Only additions and edits need a marker read. Override-only edits do not.
func (c *budgetAdjustmentsController) validateGrantTransition(ctx context.Context, tenant string, before, after budgets.Adjustment) error {
	prior := make(map[string]budgets.AdjustmentEntry, len(before.Entries))
	for _, e := range before.Entries {
		prior[e.ID] = e
	}
	for _, e := range after.Entries {
		old, exists := prior[e.ID]
		if e.Mode != budgets.AdjustmentModeTopUp && old.Mode != budgets.AdjustmentModeTopUp {
			continue
		}
		if exists && sameEntryTerms(old, e, true) && old.GrantedBy == e.GrantedBy && old.CreatedAt.Equal(e.CreatedAt) {
			continue
		}
		used, err := c.hasGrantMarker(ctx, tenant, grantMarkerID(after.ID, e.ID))
		if err != nil {
			return err
		}
		if used {
			if exists {
				return errTopUpConflict
			}
			return errTopUpRetired
		}
	}
	return nil
}

func writeGrantTransitionError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, errTopUpConflict):
		Error(w, r, http.StatusConflict, "TOP_UP_CONFLICT", errTopUpConflict.Error())
	case errors.Is(err, errTopUpRetired):
		Error(w, r, http.StatusConflict, "TOP_UP_RETIRED", errTopUpRetired.Error())
	default:
		budgetStoreError(w, r, err)
	}
}

// Rotate only a grant whose marker will keep preventing delayed delivery.
// Removing it and adding its successor share one adjustment revision.
func (c *budgetAdjustmentsController) retireExpiredGrant(ctx context.Context, tenant string, adj *budgets.Adjustment, now time.Time) error {
	for i, e := range adj.Entries {
		if e.Mode != budgets.AdjustmentModeTopUp || e.ExpiresAt == nil || e.ExpiresAt.After(now) {
			continue
		}
		used, err := c.hasGrantMarker(ctx, tenant, grantMarkerID(adj.ID, e.ID))
		if err != nil {
			return err
		}
		if used {
			adj.Entries = slices.Delete(adj.Entries, i, i+1)
			break
		}
	}
	return nil
}

// stampOverrides sets created_at of each override in entries to the time since
// when it has its terms. A bulk run that is finished late keeps the overrides that
// are newer than itself, so the time that a client sends does not count.
func stampOverrides(entries, stored []budgets.AdjustmentEntry, now time.Time) {
	for i, e := range entries {
		if e.Mode != budgets.AdjustmentModeOverrideLimit {
			continue
		}
		entries[i].CreatedAt = now
		for _, old := range stored {
			if old.ID == e.ID && sameEntryTerms(old, e, true) {
				entries[i].CreatedAt = old.CreatedAt
			}
		}
	}
}

// Claim newly introduced grant IDs in the same transaction as the replacement.
func newGrantMarkerIDs(before, after budgets.Adjustment) []string {
	var markers []string
	for _, entry := range after.Entries {
		if entry.Mode == budgets.AdjustmentModeTopUp && !slices.ContainsFunc(before.Entries, func(e budgets.AdjustmentEntry) bool {
			return e.ID == entry.ID && e.Mode == budgets.AdjustmentModeTopUp
		}) {
			markers = append(markers, grantMarkerID(after.ID, entry.ID))
		}
	}
	return markers
}

func grantWriteOps(record resources.Record, expected uint64, markerIDs ...string) []resources.BatchOp {
	ops := []resources.BatchOp{{Record: record, Expected: expected}}
	for _, id := range markerIDs {
		marker := resources.Record{TenantID: record.TenantID, Kind: record.Kind, ID: id, Spec: json.RawMessage(`{}`)}
		ops = append(ops, resources.BatchOp{Record: marker})
	}
	return ops
}

// Keep a minimal, create-only marker for each caller-supplied grant ID.
// The store's atomic batch spans one tenant and kind. The reserved grant:
// prefix cannot match a budget: or override_group: lookup, list or delete.
// A replacement or deletion must never let a delayed webhook regrant funds.
func (c *budgetAdjustmentsController) saveWithGrantMarkers(ctx context.Context, record resources.Record, expected uint64, markerIDs ...string) (resources.Record, error) {
	if len(markerIDs) == 0 {
		return c.h.Store.Put(ctx, record, expected)
	}
	batch, ok := c.h.Store.(resources.BatchStore)
	if !ok {
		return resources.Record{}, fmt.Errorf("keyed top-ups require atomic batch support")
	}
	ops := grantWriteOps(record, expected, markerIDs...)
	saved, err := batch.ApplyBatch(ctx, record.TenantID, record.Kind, ops)
	if err != nil {
		return resources.Record{}, err
	}
	if len(saved) != len(ops) || saved[0].ID != record.ID {
		return resources.Record{}, fmt.Errorf("invalid top-up commit result")
	}
	return saved[0], nil
}

// Single grants and override-group batches use the same validation and
// normalization. Expiry in the past is checked by the caller so single-grant
// retries can acknowledge an expired grant without extending its lifetime.
func (c *budgetAdjustmentsController) buildTopUpEntry(tenant string, target adjustmentTargetSpec, fieldPrefix string, req topUpRequest, grantedBy string, now time.Time) (budgets.AdjustmentEntry, error) {
	wantUnit := target.refBudget.EffectiveUnit()
	wantCurrency := target.refBudget.EffectiveCurrency()
	unit := strings.TrimSpace(req.Unit)
	if unit == "" {
		unit = wantUnit
	} else if unit != wantUnit {
		return budgets.AdjustmentEntry{}, withField(fieldPrefix+"unit", fmt.Errorf("unit %q must match budget unit %q", unit, wantUnit))
	}
	currency := strings.TrimSpace(req.Currency)
	if wantUnit == budgets.UnitCost {
		if currency == "" {
			currency = wantCurrency
		} else if currency != wantCurrency {
			return budgets.AdjustmentEntry{}, withField(fieldPrefix+"currency", fmt.Errorf("currency %q must match budget currency %q", currency, wantCurrency))
		}
	} else if currency != "" {
		return budgets.AdjustmentEntry{}, withField(fieldPrefix+"currency", fmt.Errorf("currency applies only to cost budgets"))
	}

	scale := target.scale
	if wantUnit == budgets.UnitCost && c.h.budgetEngine(tenant) == nil {
		if _, frac, ok := strings.Cut(req.Amount, "."); ok && len(frac) > int(scale) {
			if len(frac) > 18 {
				return budgets.AdjustmentEntry{}, withField(fieldPrefix+"amount", fmt.Errorf("amount %q exceeds maximum cost precision", req.Amount))
			}
			scale = uint8(len(frac))
		}
	}
	parsedAmount, err := budgets.ParseAmount(req.Amount, scale)
	if err != nil {
		return budgets.AdjustmentEntry{}, withField(fieldPrefix+"amount", err)
	}
	if parsedAmount <= 0 {
		return budgets.AdjustmentEntry{}, withField(fieldPrefix+"amount", fmt.Errorf("top-up amount must be positive"))
	}

	var exp time.Time
	switch {
	case req.ExpiresAt != nil && req.ExpiresInSeconds != 0:
		return budgets.AdjustmentEntry{}, withField(fieldPrefix+"expires_at", fmt.Errorf("specify expires_at or expires_in_seconds, not both"))
	case req.ExpiresAt != nil:
		exp = req.ExpiresAt.UTC()
		if exp.IsZero() {
			return budgets.AdjustmentEntry{}, withField(fieldPrefix+"expires_at", fmt.Errorf("expires_at must be in the future"))
		}
	case req.ExpiresInSeconds > 0:
		const maxTopUpSeconds = 100 * 365 * 86400
		if req.ExpiresInSeconds > maxTopUpSeconds {
			return budgets.AdjustmentEntry{}, withField(fieldPrefix+"expires_in_seconds", fmt.Errorf("expires_in_seconds exceeds maximum duration"))
		}
		exp = now.Add(time.Duration(req.ExpiresInSeconds) * time.Second)
	default:
		return budgets.AdjustmentEntry{}, withField(fieldPrefix+"expires_at", fmt.Errorf("future expires_at or positive expires_in_seconds is required"))
	}

	return budgets.AdjustmentEntry{
		ID:          req.EntryID,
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
	}, nil
}

func sameEntryTerms(a, b budgets.AdjustmentEntry, checkExpiresAt bool) bool {
	if a.Mode != b.Mode ||
		a.Unit != b.Unit ||
		a.Currency != b.Currency ||
		!sameDecimalAmount(a.Amount, b.Amount) ||
		a.WindowID != b.WindowID ||
		a.Model != b.Model ||
		a.Reason != b.Reason ||
		!timePtrEqual(a.WindowStart, b.WindowStart) {
		return false
	}
	if checkExpiresAt {
		return timePtrEqual(a.ExpiresAt, b.ExpiresAt)
	}
	// A retry with a relative lifetime uses the original grant's clock.
	// Comparing wall times would reject a genuine retry. Ignoring expiry
	// would silently accept a change in the requested duration.
	return a.ExpiresAt != nil && b.ExpiresAt != nil && !a.CreatedAt.IsZero() &&
		a.ExpiresAt.Sub(a.CreatedAt) == b.ExpiresAt.Sub(b.CreatedAt)
}

func sameDecimalAmount(a, b string) bool {
	if a == b {
		return true
	}
	ca, okA := canonicalDecimalAmount(a)
	cb, okB := canonicalDecimalAmount(b)
	return okA && okB && ca == cb
}

func canonicalDecimalAmount(s string) (string, bool) {
	if s == "" {
		return "", false
	}
	intPart, fracPart, hasDot := strings.Cut(s, ".")
	if intPart == "" || (hasDot && fracPart == "") {
		return "", false
	}
	for i := 0; i < len(intPart); i++ {
		if intPart[i] < '0' || intPart[i] > '9' {
			return "", false
		}
	}
	if hasDot {
		for i := 0; i < len(fracPart); i++ {
			if fracPart[i] < '0' || fracPart[i] > '9' {
				return "", false
			}
		}
		fracPart = strings.TrimRight(fracPart, "0")
	}
	intPart = strings.TrimLeft(intPart, "0")
	if intPart == "" {
		intPart = "0"
	}
	if fracPart == "" {
		return intPart, true
	}
	return intPart + "." + fracPart, true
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

func checkExistingTopUp(w http.ResponseWriter, r *http.Request, entries []budgets.AdjustmentEntry, entry budgets.AdjustmentEntry, absoluteExpiry bool) (matched, stop bool) {
	for _, existing := range entries {
		if existing.ID != entry.ID {
			continue
		}
		if !sameEntryTerms(existing, entry, absoluteExpiry) {
			Error(w, r, http.StatusConflict, "TOP_UP_CONFLICT", fmt.Sprintf("entry_id %q already exists with conflicting top-up parameters", entry.ID))
			return false, true
		}
		return true, false
	}
	return false, false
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
