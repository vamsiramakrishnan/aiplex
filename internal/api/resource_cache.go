package api

import (
	"context"
	"strconv"
	"strings"
	"sync"

	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

type kindFingerprintMemoKey struct{}

type kindFingerprintMemo struct {
	mu     sync.Mutex
	store  resources.Store
	tenant string
	done   bool
	values map[string]string
	err    error
}

// withRequestKindFingerprints attaches a lazy per-request cache of
// KindFingerprinter results so validateAccessPoint, accessPointMaxModelBodyBytes,
// accessPolicySnapshot, hookPolicies and ModelPrices share one query per HTTP
// request while a change committed on any replica applies to the next request.
func withRequestKindFingerprints(ctx context.Context, store resources.Store, tenant string) context.Context {
	if ctx == nil || store == nil || tenant == "" {
		return ctx
	}
	if _, ok := store.(resources.KindFingerprinter); !ok {
		return ctx
	}
	if m, ok := ctx.Value(kindFingerprintMemoKey{}).(*kindFingerprintMemo); ok && m != nil && m.store == store && m.tenant == tenant {
		return ctx
	}
	return context.WithValue(ctx, kindFingerprintMemoKey{}, &kindFingerprintMemo{store: store, tenant: tenant})
}

func (h *ConnectedHandler) kindStateToken(ctx context.Context, tenant string, kinds ...string) (string, bool) {
	if h == nil || h.Store == nil || tenant == "" || len(kinds) == 0 {
		return "", false
	}
	if vs, ok := h.Store.(resources.VersionedStore); ok {
		var b strings.Builder
		b.WriteString("v:")
		for _, k := range kinds {
			b.WriteString(k)
			b.WriteByte('=')
			b.WriteString(strconv.FormatUint(vs.KindVersion(tenant, k), 10))
			b.WriteByte(';')
		}
		return b.String(), true
	}
	fpStore, ok := h.Store.(resources.KindFingerprinter)
	if !ok {
		return "", false
	}
	var fps map[string]string
	var err error
	if m, ok := ctx.Value(kindFingerprintMemoKey{}).(*kindFingerprintMemo); ok && m != nil && m.store == h.Store && m.tenant == tenant {
		m.mu.Lock()
		if !m.done {
			m.values, m.err = fpStore.KindFingerprints(ctx, tenant)
			m.done = true
		}
		fps, err = m.values, m.err
		m.mu.Unlock()
	} else {
		fps, err = fpStore.KindFingerprints(ctx, tenant)
	}
	if err != nil {
		return "", false
	}
	var b strings.Builder
	b.WriteString("f:")
	for _, k := range kinds {
		fingerprint, tracked := fps[k]
		if !tracked {
			return "", false // read the records themselves
		}
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(fingerprint)
		b.WriteByte(';')
	}
	return b.String(), true
}

// kindCache keeps the decoded records of one kind per tenant. An entry is used
// only while the state token it was read under is still current. The token is
// read before the records, so an entry is never older than its token.
type kindCache[T any] struct {
	mu      sync.RWMutex
	entries map[string]kindCacheEntry[T]
}

type kindCacheEntry[T any] struct {
	token   string
	records []T
}

// maxKindCacheTenants bounds how many tenants one kindCache holds. Tenants come
// from verified identities, so this is a cap on memory, not a correctness rule.
const maxKindCacheTenants = 512

// cachedKind returns the tenant's records of one kind. Callers share the
// slice and must not change it.
func cachedKind[T any](ctx context.Context, h *ConnectedHandler, c *kindCache[T], tenant, kind string, read func(context.Context, string) ([]T, error)) ([]T, error) {
	token, ok := h.kindStateToken(ctx, tenant, kind)
	if !ok {
		return read(ctx, tenant)
	}
	c.mu.RLock()
	entry, hit := c.entries[tenant]
	c.mu.RUnlock()
	if hit && entry.token == token {
		return entry.records, nil
	}
	records, err := read(ctx, tenant)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]kindCacheEntry[T])
	}
	if _, exists := c.entries[tenant]; !exists && len(c.entries) >= maxKindCacheTenants {
		clear(c.entries) // bounded: drop every entry rather than grow without limit
	}
	c.entries[tenant] = kindCacheEntry[T]{token: token, records: records}
	return records, nil
}

type apValidationKey struct {
	tenant string
	id     string
}

type cachedAPValidation struct {
	revision   uint64
	token      string
	quota      *QuotaHost
	maxBodyDef int64
	ap         AccessPoint
	maxBody    int64
	hasMaxBody bool
}

var apValidationKinds = []string{
	AccessPointKind,
	"model-surface",
	"tool-connection",
	"agent-connection",
	clientplex.Kind,
}

func (h *ConnectedHandler) validateAccessPointCached(ctx context.Context, tenant, id string, record resources.Record) (AccessPoint, error) {
	token, ok := h.kindStateToken(ctx, tenant, apValidationKinds...)
	if !ok {
		return h.validateAccessPoint(ctx, tenant, id, record.Spec)
	}
	key := apValidationKey{tenant: tenant, id: id}
	h.apValidationMu.RLock()
	entry, hit := h.apValidationCache[key]
	h.apValidationMu.RUnlock()
	if hit && entry.revision == record.Revision && entry.token == token && entry.quota == h.Quota {
		// Skill instances are stored in the separate instances table rather
		// than module_resources, so re-verify only when the AP names skills.
		if len(entry.ap.Skills) > 0 {
			if err := h.validateAccessPointSkills(ctx, tenant, entry.ap.Skills); err != nil {
				return AccessPoint{}, err
			}
		}
		return entry.ap, nil
	}
	ap, err := h.validateAccessPoint(ctx, tenant, id, record.Spec)
	if err != nil {
		h.apValidationMu.Lock()
		delete(h.apValidationCache, key)
		h.apValidationMu.Unlock()
		return ap, err
	}
	h.apValidationMu.Lock()
	if h.apValidationCache == nil {
		h.apValidationCache = make(map[apValidationKey]cachedAPValidation)
	}
	if len(h.apValidationCache) >= 512 {
		clear(h.apValidationCache)
	}
	h.apValidationCache[key] = cachedAPValidation{
		revision:   record.Revision,
		token:      token,
		quota:      h.Quota,
		maxBodyDef: h.maxModelBodyBytes(),
		ap:         ap,
	}
	h.apValidationMu.Unlock()
	return ap, nil
}

func (h *ConnectedHandler) accessPointMaxModelBodyBytesCached(ctx context.Context, tenant string, ap AccessPoint) int64 {
	fallback := h.maxModelBodyBytes()
	if len(ap.Models) == 0 {
		return fallback
	}
	token, ok := h.kindStateToken(ctx, tenant, apValidationKinds...)
	if !ok {
		return h.computeAccessPointMaxModelBodyBytes(ctx, tenant, ap, fallback)
	}
	key := apValidationKey{tenant: tenant, id: ap.ID}
	h.apValidationMu.RLock()
	entry, hit := h.apValidationCache[key]
	h.apValidationMu.RUnlock()
	if hit && entry.hasMaxBody && entry.token == token && entry.maxBodyDef == fallback {
		return entry.maxBody
	}
	maxBytes := h.computeAccessPointMaxModelBodyBytes(ctx, tenant, ap, fallback)
	h.apValidationMu.Lock()
	if cur, exists := h.apValidationCache[key]; exists && cur.token == token {
		cur.maxBodyDef = fallback
		cur.maxBody = maxBytes
		cur.hasMaxBody = true
		h.apValidationCache[key] = cur
	}
	h.apValidationMu.Unlock()
	return maxBytes
}

func (h *ConnectedHandler) computeAccessPointMaxModelBodyBytes(ctx context.Context, tenant string, ap AccessPoint, fallback int64) int64 {
	var maxBytes int64
	for _, entry := range ap.Models {
		if lim := h.entryMaxModelBodyBytes(ctx, tenant, entry); lim > maxBytes {
			maxBytes = lim
		}
	}
	if maxBytes <= 0 {
		return fallback
	}
	return maxBytes
}
