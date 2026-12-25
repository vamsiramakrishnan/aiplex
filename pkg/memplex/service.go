package memplex

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
)

// Option configures a MemPlex Service.
type Option func(*Service)

// WithClock overrides the clock used for timestamps, TTLs, and sharing grant expiration.
func WithClock(now func() time.Time) Option {
	return func(s *Service) {
		if now != nil {
			s.now = now
		}
	}
}

// WithHook configures a pre-write content screening and redaction hook.
func WithHook(fn HookFunc) Option {
	return func(s *Service) {
		s.hook = fn
	}
}

// WithTierRank overrides the trust-tier rank comparator used during sharing authorization.
func WithTierRank(fn func(string) (int, bool)) Option {
	return func(s *Service) {
		if fn != nil {
			s.tierRank = fn
		}
	}
}

// Service manages tenant-scoped memory namespaces and entries over resources.Store.
type Service struct {
	store    resources.Store
	now      func() time.Time
	hook     HookFunc
	tierRank func(string) (int, bool)

	mu      sync.Mutex
	nsLocks map[string]*sync.Mutex
}

// NewService constructs a MemPlex service backed by store.
func NewService(store resources.Store, opts ...Option) *Service {
	s := &Service{
		store:    store,
		now:      time.Now,
		tierRank: sharing.DefaultTierRank,
		nsLocks:  make(map[string]*sync.Mutex),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

func (s *Service) lockNamespace(tenantID, namespaceID string) func() {
	key := tenantID + "\x00" + namespaceID
	s.mu.Lock()
	if s.nsLocks == nil {
		s.nsLocks = make(map[string]*sync.Mutex)
	}
	m := s.nsLocks[key]
	if m == nil {
		m = &sync.Mutex{}
		s.nsLocks[key] = m
	}
	s.mu.Unlock()
	m.Lock()
	return m.Unlock
}

func (s *Service) currentTime() time.Time {
	if s != nil && s.now != nil {
		return s.now().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) requireCaller(caller sharing.Caller) error {
	if s == nil || s.store == nil || strings.TrimSpace(caller.TenantID) == "" || len(caller.TenantID) > sharing.MaxIDLength {
		return fmt.Errorf("%w: %w", ErrUnauthorized, sharing.ErrUnauthorized)
	}
	if !caller.IsAdmin && caller.PrincipalID == "" && caller.AgentID == "" && caller.ClientID == "" && (!caller.GroupsKnown || len(caller.Groups) == 0) {
		return fmt.Errorf("%w: %w: authenticated identity required", ErrUnauthorized, sharing.ErrUnauthorized)
	}
	return nil
}

func stampGrants(grants []sharing.Grant, grantedBy string, now time.Time) []sharing.Grant {
	if len(grants) == 0 {
		return nil
	}
	out := make([]sharing.Grant, len(grants))
	for i, g := range grants {
		cp := g.Clone()
		if cp.ID == "" {
			cp.ID = sharing.NewGrantID()
		}
		if cp.GrantedBy == "" {
			cp.GrantedBy = grantedBy
		}
		if cp.GrantedAt.IsZero() {
			cp.GrantedAt = now.UTC()
		}
		out[i] = cp
	}
	return out
}

func decodeNamespaceRecord(rec resources.Record, expectedTenant string) (*NamespaceSpec, error) {
	if rec.TenantID != expectedTenant || rec.Kind != KindNamespace {
		return nil, fmt.Errorf("%w: namespace record mismatch", ErrInvalid)
	}
	var ns NamespaceSpec
	if err := json.Unmarshal(rec.Spec, &ns); err != nil {
		return nil, fmt.Errorf("%w: malformed namespace spec: %v", ErrInvalid, err)
	}
	if ns.ID != rec.ID || (ns.TenantID != "" && ns.TenantID != expectedTenant) {
		return nil, fmt.Errorf("%w: namespace identity mismatch", ErrInvalid)
	}
	if ns.TenantID == "" {
		ns.TenantID = expectedTenant
	}
	ns.Revision = rec.Revision
	return &ns, nil
}

// storedEntry is an entry as the store keeps it. The ID of a deleted namespace can be
// used again, so an entry names the one it was written to by its creation time.
type storedEntry struct {
	Entry
	NamespaceCreatedAt time.Time `json:"namespace_created_at"`
}

// decodeEntryRecord decodes an entry of ns. One that belongs to another namespace with
// the same ID is ErrNotFound.
func decodeEntryRecord(rec resources.Record, ns *NamespaceSpec) (*Entry, error) {
	if rec.TenantID != ns.TenantID || rec.Kind != KindEntry {
		return nil, fmt.Errorf("%w: entry record mismatch", ErrInvalid)
	}
	var e storedEntry
	if err := json.Unmarshal(rec.Spec, &e); err != nil {
		return nil, fmt.Errorf("%w: malformed entry spec: %v", ErrInvalid, err)
	}
	if e.Namespace != ns.ID || (e.TenantID != "" && e.TenantID != ns.TenantID) {
		return nil, fmt.Errorf("%w: entry namespace mismatch", ErrInvalid)
	}
	if rec.ID != EntryRecordID(ns.ID, e.Key) {
		return nil, fmt.Errorf("%w: entry record key mismatch", ErrInvalid)
	}
	belongs := e.NamespaceCreatedAt.Equal(ns.CreatedAt)
	if e.NamespaceCreatedAt.IsZero() {
		// Written by 2.2.0. Nothing came before a namespace at revision 1. Under any
		// other, an entry last written before the namespace was created is a leftover. Its
		// creation time proves nothing: 2.2.0 kept that of an entry which it replaced.
		belongs = ns.Revision == 1 || !e.UpdatedAt.Before(ns.CreatedAt)
	}
	if !belongs {
		return nil, ErrNotFound
	}
	if e.TenantID == "" {
		e.TenantID = ns.TenantID
	}
	e.Revision = rec.Revision
	return &e.Entry, nil
}

// loadAndAuthorizeNamespace loads namespace id and authorizes verb.
// To prevent existence oracles on private/unshared namespaces, any caller that
// cannot even VerbRead the namespace receives ErrNotFound. Callers that can
// VerbRead the namespace but lack verb receive ErrForbidden.
func (s *Service) loadAndAuthorizeNamespace(ctx context.Context, caller sharing.Caller, id string, verb sharing.Verb, now time.Time) (resources.Record, *NamespaceSpec, error) {
	if err := s.requireCaller(caller); err != nil {
		return resources.Record{}, nil, err
	}
	if !ValidNamespaceID(id) {
		return resources.Record{}, nil, ErrNotFound
	}
	rec, err := s.store.Get(ctx, caller.TenantID, KindNamespace, id)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return resources.Record{}, nil, ErrNotFound
		}
		return resources.Record{}, nil, err
	}
	ns, err := decodeNamespaceRecord(rec, caller.TenantID)
	if err != nil {
		return resources.Record{}, nil, err
	}
	readDec := sharing.Authorize(caller, caller.TenantID, ns.Owner, ns.Visibility, ns.Grants, sharing.VerbRead, "", "", "unverified", s.tierRank, now)
	if !readDec.Allowed {
		return resources.Record{}, nil, ErrNotFound
	}
	if verb != sharing.VerbRead {
		dec := sharing.Authorize(caller, caller.TenantID, ns.Owner, ns.Visibility, ns.Grants, verb, "", "", "unverified", s.tierRank, now)
		if !dec.Allowed {
			return resources.Record{}, nil, fmt.Errorf("%w: %w: %s", ErrForbidden, sharing.ErrForbidden, dec.Reason)
		}
	}
	return rec, ns, nil
}

func validateNamespaceLimits(maxEntries, maxValueBytes, defaultTTL, maxTTL int) (int, int, int, int, error) {
	if maxEntries == 0 {
		maxEntries = DefaultMaxEntries
	}
	if maxEntries < 1 || maxEntries > MaxEntriesLimit {
		return 0, 0, 0, 0, fmt.Errorf("%w: max_entries must be between 1 and %d", ErrInvalid, MaxEntriesLimit)
	}
	if maxValueBytes == 0 {
		maxValueBytes = DefaultMaxValueBytes
	}
	if maxValueBytes < 1 || maxValueBytes > MaxValueBytesLimit {
		return 0, 0, 0, 0, fmt.Errorf("%w: max_value_bytes must be between 1 and %d", ErrInvalid, MaxValueBytesLimit)
	}
	if maxTTL == 0 {
		maxTTL = DefaultMaxTTLSeconds
	}
	if maxTTL < 1 || maxTTL > MaxTTLSecondsLimit {
		return 0, 0, 0, 0, fmt.Errorf("%w: max_ttl_seconds must be between 1 and %d", ErrInvalid, MaxTTLSecondsLimit)
	}
	if defaultTTL < 0 || defaultTTL > maxTTL {
		return 0, 0, 0, 0, fmt.Errorf("%w: default_ttl_seconds must be between 0 and max_ttl_seconds (%d)", ErrInvalid, maxTTL)
	}
	return maxEntries, maxValueBytes, defaultTTL, maxTTL, nil
}

// CreateNamespace creates a new tenant-scoped memory namespace with CAS.
func (s *Service) CreateNamespace(ctx context.Context, caller sharing.Caller, spec NamespaceSpec) (*NamespaceSpec, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := s.requireCaller(caller); err != nil {
		return nil, err
	}
	if !ValidNamespaceID(spec.ID) {
		return nil, fmt.Errorf("%w: invalid namespace id %q", ErrInvalid, spec.ID)
	}
	if spec.TenantID != "" && spec.TenantID != caller.TenantID {
		return nil, fmt.Errorf("%w: tenant_id mismatch", ErrForbidden)
	}
	if err := validateBoundedText(spec.DisplayName, MaxDisplayNameBytes, "display_name", false); err != nil {
		return nil, err
	}
	if err := validateBoundedText(spec.Description, MaxDescriptionBytes, "description", true); err != nil {
		return nil, err
	}
	tags, err := validateTags(spec.Tags)
	if err != nil {
		return nil, err
	}
	maxEntries, maxValueBytes, defaultTTL, maxTTL, err := validateNamespaceLimits(
		spec.MaxEntries, spec.MaxValueBytes, spec.DefaultTTLSeconds, spec.MaxTTLSeconds,
	)
	if err != nil {
		return nil, err
	}
	owner, err := sharing.ValidateOwnerForCaller(caller, spec.Owner)
	if err != nil {
		return nil, err
	}
	now := s.currentTime()
	grants := sharing.QualifyGrantsForCaller(caller, stampGrants(spec.Grants, caller.PrincipalID, now))
	if err := sharing.ValidateGrantsForCaller(caller, owner, grants); err != nil {
		return nil, err
	}
	vis, err := sharing.NormalizeVisibility(spec.Visibility, len(grants) > 0)
	if err != nil {
		return nil, err
	}

	if _, err := s.store.Get(ctx, caller.TenantID, KindNamespace, spec.ID); err == nil {
		return nil, ErrAlreadyExists
	} else if !errors.Is(err, resources.ErrNotFound) {
		return nil, err
	}

	hooksEnabled := true
	if spec.EnableHooks != nil {
		hooksEnabled = *spec.EnableHooks
	}
	ns := &NamespaceSpec{
		ID:                spec.ID,
		TenantID:          caller.TenantID,
		DisplayName:       spec.DisplayName,
		Description:       spec.Description,
		Visibility:        vis,
		Owner:             owner,
		Grants:            grants,
		Provenance:        sharing.NewProvenance(caller, now, nil),
		MaxEntries:        maxEntries,
		MaxValueBytes:     maxValueBytes,
		DefaultTTLSeconds: defaultTTL,
		MaxTTLSeconds:     maxTTL,
		Tags:              tags,
		EnableHooks:       &hooksEnabled,
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	raw, err := json.Marshal(ns)
	if err != nil {
		return nil, err
	}
	// Listed before the namespace exists, so that none of its own entries is among them.
	leftovers, err := s.entryRecords(ctx, caller.TenantID, ns.ID)
	if err != nil {
		return nil, err
	}
	saved, err := s.store.Put(ctx, resources.Record{
		TenantID: caller.TenantID,
		Kind:     KindNamespace,
		ID:       ns.ID,
		Spec:     raw,
	}, 0)
	if err != nil {
		if errors.Is(err, resources.ErrConflict) {
			return nil, ErrAlreadyExists
		}
		return nil, err
	}
	// Nobody can read what an earlier namespace left. What stays here because of an
	// error goes when this namespace is deleted.
	_ = s.deleteRecords(ctx, leftovers)
	ns.Revision = saved.Revision
	return ns.Clone(), nil
}

// entryRecords lists the records of all entries under a namespace ID, without content.
func (s *Service) entryRecords(ctx context.Context, tenantID, namespaceID string) ([]resources.Record, error) {
	var out []resources.Record
	q := resources.Query{Prefix: namespaceID + "/", Limit: resources.MaxLimit}
	for {
		page, err := resources.ListPage(ctx, s.store, tenantID, KindEntry, q)
		if err != nil {
			return nil, err
		}
		for _, rec := range page.Records {
			rec.Spec = nil
			out = append(out, rec)
		}
		if page.NextCursor == "" {
			return out, nil
		}
		q.Cursor = page.NextCursor
	}
}

// deleteRecords deletes these revisions in this order. A record that somebody else has
// changed or deleted since stays as it is.
func (s *Service) deleteRecords(ctx context.Context, records []resources.Record) error {
	for _, rec := range records {
		err := s.store.Delete(ctx, rec.TenantID, rec.Kind, rec.ID, rec.Revision)
		if err != nil && !errors.Is(err, resources.ErrNotFound) && !errors.Is(err, resources.ErrConflict) {
			return err
		}
	}
	return nil
}

// GetNamespace returns a memory namespace if the caller holds VerbRead.
func (s *Service) GetNamespace(ctx context.Context, caller sharing.Caller, id string) (*NamespaceSpec, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	_, ns, err := s.loadAndAuthorizeNamespace(ctx, caller, id, sharing.VerbRead, s.currentTime())
	if err != nil {
		return nil, err
	}
	return ns.Clone(), nil
}

// ListNamespaces lists all namespaces in caller.TenantID visible to caller via VerbRead.
func (s *Service) ListNamespaces(ctx context.Context, caller sharing.Caller, filter ListNamespacesFilter) ([]*NamespaceSpec, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := s.requireCaller(caller); err != nil {
		return nil, err
	}
	if filter.Visibility != "" && !sharing.ValidVisibility(filter.Visibility) {
		return nil, fmt.Errorf("%w: invalid visibility %q", ErrInvalid, filter.Visibility)
	}
	records, err := s.store.List(ctx, caller.TenantID, KindNamespace)
	if err != nil {
		return nil, err
	}
	now := s.currentTime()
	qLower := strings.ToLower(strings.TrimSpace(filter.Query))
	out := make([]*NamespaceSpec, 0, len(records))
	for _, rec := range records {
		ns, decErr := decodeNamespaceRecord(rec, caller.TenantID)
		if decErr != nil {
			continue
		}
		dec := sharing.Authorize(caller, caller.TenantID, ns.Owner, ns.Visibility, ns.Grants, sharing.VerbRead, "", "", "unverified", s.tierRank, now)
		if !dec.Allowed {
			continue
		}
		if filter.OwnerPrincipalID != "" && ns.Owner.PrincipalID != filter.OwnerPrincipalID {
			continue
		}
		if filter.OwnerGroup != "" &&
			ns.Owner.Group != filter.OwnerGroup &&
			(caller.GroupSource == "" || ns.Owner.Group != sharing.QualifyGroup(caller.GroupSource, filter.OwnerGroup)) {
			continue
		}
		if filter.Visibility != "" && ns.Visibility != filter.Visibility {
			continue
		}
		if len(filter.Tags) > 0 {
			matched := true
			for k, v := range filter.Tags {
				if ns.Tags[k] != v {
					matched = false
					break
				}
			}
			if !matched {
				continue
			}
		}
		if qLower != "" {
			hay := strings.ToLower(ns.ID + " " + ns.DisplayName + " " + ns.Description)
			if !strings.Contains(hay, qLower) {
				continue
			}
		}
		out = append(out, ns.Clone())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// UpdateNamespace updates mutable configuration on namespace id (requires VerbManage).
func (s *Service) UpdateNamespace(ctx context.Context, caller sharing.Caller, id string, in UpdateNamespaceInput) (*NamespaceSpec, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := s.requireCaller(caller); err != nil {
		return nil, err
	}
	if !ValidNamespaceID(id) {
		return nil, ErrNotFound
	}
	validatedTags, err := validateUpdateNamespaceInput(in)
	if err != nil {
		return nil, err
	}

	maxAttempts := 16
	if in.ExpectedRevision != 0 {
		maxAttempts = 1
	}
	for attempt := 0; attempt < maxAttempts; attempt++ {
		now := s.currentTime()
		rec, ns, err := s.loadAndAuthorizeNamespace(ctx, caller, id, sharing.VerbManage, now)
		if err != nil {
			return nil, err
		}
		if in.ExpectedRevision != 0 && rec.Revision != in.ExpectedRevision {
			return nil, ErrConflict
		}
		if err := applyNamespacePatch(ns, in, validatedTags, now); err != nil {
			return nil, err
		}
		specBytes, err := json.Marshal(ns)
		if err != nil {
			return nil, err
		}
		saved, err := s.store.Put(ctx, resources.Record{
			TenantID: caller.TenantID,
			Kind:     KindNamespace,
			ID:       id,
			Spec:     specBytes,
		}, rec.Revision)
		if errors.Is(err, resources.ErrConflict) {
			if in.ExpectedRevision != 0 {
				return nil, ErrConflict
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		ns.Revision = saved.Revision
		return ns.Clone(), nil
	}
	return nil, ErrConflict
}

func validateUpdateNamespaceInput(in UpdateNamespaceInput) (map[string]string, error) {
	if in.DisplayName != nil {
		if err := validateBoundedText(*in.DisplayName, MaxDisplayNameBytes, "display_name", false); err != nil {
			return nil, err
		}
	}
	if in.Description != nil {
		if err := validateBoundedText(*in.Description, MaxDescriptionBytes, "description", true); err != nil {
			return nil, err
		}
	}
	if in.MaxEntries != nil && (*in.MaxEntries < 1 || *in.MaxEntries > MaxEntriesLimit) {
		return nil, fmt.Errorf("%w: max_entries must be between 1 and %d", ErrInvalid, MaxEntriesLimit)
	}
	if in.MaxValueBytes != nil && (*in.MaxValueBytes < 1 || *in.MaxValueBytes > MaxValueBytesLimit) {
		return nil, fmt.Errorf("%w: max_value_bytes must be between 1 and %d", ErrInvalid, MaxValueBytesLimit)
	}
	if in.MaxTTLSeconds != nil && (*in.MaxTTLSeconds < 1 || *in.MaxTTLSeconds > MaxTTLSecondsLimit) {
		return nil, fmt.Errorf("%w: max_ttl_seconds must be between 1 and %d", ErrInvalid, MaxTTLSecondsLimit)
	}
	if in.DefaultTTLSeconds != nil && *in.DefaultTTLSeconds < 0 {
		return nil, fmt.Errorf("%w: default_ttl_seconds must be non-negative", ErrInvalid)
	}
	if in.Tags != nil {
		return validateTags(in.Tags)
	}
	return nil, nil
}

func applyNamespacePatch(ns *NamespaceSpec, in UpdateNamespaceInput, validatedTags map[string]string, now time.Time) error {
	if in.DisplayName != nil {
		ns.DisplayName = *in.DisplayName
	}
	if in.Description != nil {
		ns.Description = *in.Description
	}
	if in.MaxEntries != nil {
		ns.MaxEntries = *in.MaxEntries
	}
	if in.MaxValueBytes != nil {
		ns.MaxValueBytes = *in.MaxValueBytes
	}
	if in.MaxTTLSeconds != nil {
		ns.MaxTTLSeconds = *in.MaxTTLSeconds
	}
	if in.DefaultTTLSeconds != nil {
		ns.DefaultTTLSeconds = *in.DefaultTTLSeconds
	}
	if _, _, _, _, err := validateNamespaceLimits(ns.MaxEntries, ns.MaxValueBytes, ns.DefaultTTLSeconds, ns.MaxTTLSeconds); err != nil {
		return err
	}
	if in.ClearTags {
		ns.Tags = nil
	} else if in.Tags != nil {
		ns.Tags = validatedTags
	}
	if in.EnableHooks != nil {
		b := *in.EnableHooks
		ns.EnableHooks = &b
	}
	ns.UpdatedAt = now
	ns.Revision = 0
	return nil
}

// ShareNamespace updates visibility, grants, and optional ownership on namespace id (requires VerbManage).
func (s *Service) ShareNamespace(
	ctx context.Context,
	caller sharing.Caller,
	id string,
	expectedRevision uint64,
	visibility sharing.Visibility,
	grants []sharing.Grant,
	newOwner *sharing.Owner,
) (*NamespaceSpec, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := s.requireCaller(caller); err != nil {
		return nil, err
	}
	if !ValidNamespaceID(id) {
		return nil, ErrNotFound
	}

	maxAttempts := 16
	if expectedRevision != 0 {
		maxAttempts = 1
	}
	for attempt := 0; attempt < maxAttempts; attempt++ {
		now := s.currentTime()
		rec, ns, err := s.loadAndAuthorizeNamespace(ctx, caller, id, sharing.VerbManage, now)
		if err != nil {
			return nil, err
		}
		if expectedRevision != 0 && rec.Revision != expectedRevision {
			return nil, ErrConflict
		}

		originalOwner := ns.Owner
		targetOwner := ns.Owner
		if newOwner != nil {
			isHumanOwner := originalOwner.PrincipalID != "" && caller.PrincipalID == originalOwner.PrincipalID && caller.CallerKind != sharing.CallerAgent
			isHumanAdmin := caller.IsAdmin && caller.CallerKind != sharing.CallerAgent
			if !isHumanOwner && !isHumanAdmin {
				return nil, fmt.Errorf("%w: %w: only human owner or admin may modify ownership", ErrForbidden, sharing.ErrForbidden)
			}
			validatedOwner, oErr := sharing.ValidateOwnerForCaller(caller, *newOwner)
			if oErr != nil {
				return nil, oErr
			}
			targetOwner = validatedOwner
		}

		stampedGrants := sharing.QualifyGrantsForCaller(caller, stampGrants(grants, caller.PrincipalID, now))
		if err := sharing.ValidateGrantsForCaller(caller, originalOwner, stampedGrants); err != nil {
			return nil, err
		}
		vis, err := sharing.NormalizeVisibility(visibility, len(stampedGrants) > 0)
		if err != nil {
			return nil, err
		}

		ns.Owner = targetOwner
		ns.Visibility = vis
		ns.Grants = stampedGrants
		ns.UpdatedAt = now
		ns.Revision = 0

		specBytes, err := json.Marshal(ns)
		if err != nil {
			return nil, err
		}
		saved, err := s.store.Put(ctx, resources.Record{
			TenantID: caller.TenantID,
			Kind:     KindNamespace,
			ID:       id,
			Spec:     specBytes,
		}, rec.Revision)
		if errors.Is(err, resources.ErrConflict) {
			if expectedRevision != 0 {
				return nil, ErrConflict
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		ns.Revision = saved.Revision
		return ns.Clone(), nil
	}
	return nil, ErrConflict
}

// DeleteNamespace removes namespace id (requires VerbManage) and deletes its entries.
// The entries go first: if the store fails, the namespace is still there and its owner
// can delete the rest. It does not lock the namespace: writers would wait for as long as
// that takes, and hold request slots that others need.
func (s *Service) DeleteNamespace(ctx context.Context, caller sharing.Caller, id string, expectedRevision uint64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.requireCaller(caller); err != nil {
		return err
	}
	if !ValidNamespaceID(id) {
		return ErrNotFound
	}
	rec, ns, err := s.loadAndAuthorizeNamespace(ctx, caller, id, sharing.VerbManage, s.currentTime())
	if err != nil {
		return err
	}
	if expectedRevision != 0 && rec.Revision != expectedRevision {
		return ErrConflict
	}

	// A client that leaves does not stop the delete halfway. The hour ends it on a stuck
	// store, not on a slow one.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Hour)
	defer cancel()
	for { // Until nothing is left of what others wrote meanwhile.
		records, err := s.entryRecords(ctx, caller.TenantID, id)
		if err != nil {
			return err
		}
		// Read after the entries. If nobody else has the ID by then, nobody needs them.
		rec, err := s.store.Get(ctx, caller.TenantID, KindNamespace, id)
		if err == nil {
			current, err := decodeNamespaceRecord(rec, caller.TenantID)
			if err != nil {
				return err
			}
			if !current.CreatedAt.Equal(ns.CreatedAt) {
				return nil
			}
			records = append(records, rec)
		} else if !errors.Is(err, resources.ErrNotFound) {
			return err
		}
		if len(records) == 0 {
			return nil
		}
		if err := s.deleteRecords(ctx, records); err != nil {
			return err
		}
	}
}

// PutEntry writes or updates a memory entry in a namespace (requires VerbUse).
func (s *Service) PutEntry(ctx context.Context, caller sharing.Caller, in PutEntryInput) (*Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := s.requireCaller(caller); err != nil {
		return nil, err
	}
	tags, emb, trimmedVal, err := validatePutEntryInput(in)
	if err != nil {
		return nil, err
	}

	now := s.currentTime()
	_, ns, err := s.loadAndAuthorizeNamespace(ctx, caller, in.Namespace, sharing.VerbUse, now)
	if err != nil {
		return nil, err
	}
	if err := validatePutEntrySizes(len(in.Value), len(in.Text), ns); err != nil {
		return nil, err
	}
	expiresAt, err := resolveEntryExpiry(now, ns, in.TTLSeconds, in.ExpiresAt)
	if err != nil {
		return nil, err
	}

	jsonVal, textVal, err := normalizePutEntryPayload(ctx, s.hook, ns, trimmedVal, in.Text)
	if err != nil {
		return nil, err
	}
	if err := validatePutEntrySizes(len(jsonVal), len(textVal), ns); err != nil {
		return nil, err
	}
	digest, err := ComputeContentDigest(jsonVal, textVal)
	if err != nil {
		return nil, err
	}

	unlock := s.lockNamespace(caller.TenantID, ns.ID)
	defer unlock()

	// Read before the namespace: an entry of another one is then a leftover, and never a
	// note of the next owner.
	recID := EntryRecordID(ns.ID, in.Key)
	current, err := s.store.Get(ctx, caller.TenantID, KindEntry, recID)
	if err != nil && !errors.Is(err, resources.ErrNotFound) {
		return nil, err
	}
	// Re-check namespace existence & authorization inside the namespace critical section.
	writeNow := s.currentTime()
	_, ns, err = s.loadAndAuthorizeNamespace(ctx, caller, in.Namespace, sharing.VerbUse, writeNow)
	if err != nil {
		return nil, err
	}
	if len(jsonVal) > ns.MaxValueBytes || len(textVal) > ns.MaxValueBytes {
		return nil, fmt.Errorf("%w: payload exceeds updated namespace max_value_bytes %d", ErrInvalid, ns.MaxValueBytes)
	}

	createdAt, err := s.preparePutEntrySlot(ctx, ns, current, in.ExpectedRevision, writeNow)
	if err != nil {
		return nil, err
	}

	entry := &Entry{
		TenantID:           caller.TenantID,
		Namespace:          ns.ID,
		Key:                in.Key,
		Value:              jsonVal,
		Text:               textVal,
		Tags:               tags,
		Embedding:          emb,
		ContentDigest:      digest,
		WrittenByPrincipal: caller.PrincipalID,
		WrittenByActor:     caller.AgentID,
		WrittenByKind:      caller.CallerKind,
		SourceRequestID:    in.SourceRequestID,
		CreatedAt:          createdAt,
		UpdatedAt:          writeNow,
		ExpiresAt:          expiresAt,
	}
	specBytes, err := json.Marshal(storedEntry{Entry: *entry, NamespaceCreatedAt: ns.CreatedAt})
	if err != nil {
		return nil, err
	}
	saved, err := s.store.Put(ctx, resources.Record{
		TenantID: caller.TenantID,
		Kind:     KindEntry,
		ID:       recID,
		Spec:     specBytes,
	}, current.Revision)
	if err != nil {
		if errors.Is(err, resources.ErrConflict) {
			return nil, ErrConflict
		}
		return nil, err
	}
	entry.Revision = saved.Revision
	return entry.Clone(), nil
}

func validatePutEntryInput(in PutEntryInput) (map[string]string, []float32, []byte, error) {
	if !ValidNamespaceID(in.Namespace) {
		return nil, nil, nil, fmt.Errorf("%w: invalid namespace id %q", ErrInvalid, in.Namespace)
	}
	if err := ValidateKey(in.Key); err != nil {
		return nil, nil, nil, err
	}
	trimmedVal := bytes.TrimSpace(in.Value)
	if len(trimmedVal) == 0 && in.Text == "" {
		return nil, nil, nil, fmt.Errorf("%w: value or text is required", ErrInvalid)
	}
	if len(trimmedVal) > 0 && !json.Valid(trimmedVal) {
		return nil, nil, nil, fmt.Errorf("%w: value must be valid JSON", ErrInvalid)
	}
	if err := validateBoundedText(in.Text, MaxValueBytesLimit, "text", true); err != nil {
		return nil, nil, nil, err
	}
	if err := validateBoundedText(in.SourceRequestID, MaxSourceRequestIDBytes, "source_request_id", false); err != nil {
		return nil, nil, nil, err
	}
	tags, err := validateTags(in.Tags)
	if err != nil {
		return nil, nil, nil, err
	}
	emb, err := ValidateEmbedding(in.Embedding)
	if err != nil {
		return nil, nil, nil, err
	}
	if in.TTLSeconds < 0 {
		return nil, nil, nil, fmt.Errorf("%w: ttl_seconds must be non-negative", ErrInvalid)
	}
	if in.TTLSeconds > 0 && in.ExpiresAt != nil {
		return nil, nil, nil, fmt.Errorf("%w: specify either ttl_seconds or expires_at, not both", ErrInvalid)
	}
	return tags, emb, trimmedVal, nil
}

func validatePutEntrySizes(valBytes, textBytes int, ns *NamespaceSpec) error {
	if valBytes > ns.MaxValueBytes {
		return fmt.Errorf("%w: value size %d exceeds namespace max_value_bytes %d", ErrInvalid, valBytes, ns.MaxValueBytes)
	}
	if textBytes > ns.MaxValueBytes {
		return fmt.Errorf("%w: text size %d exceeds namespace max_value_bytes %d", ErrInvalid, textBytes, ns.MaxValueBytes)
	}
	return nil
}

func normalizePutEntryPayload(ctx context.Context, hook HookFunc, ns *NamespaceSpec, trimmedVal []byte, textVal string) (json.RawMessage, string, error) {
	var jsonVal json.RawMessage
	if len(trimmedVal) > 0 {
		var buf bytes.Buffer
		if err := json.Compact(&buf, trimmedVal); err != nil {
			return nil, "", fmt.Errorf("%w: invalid json value: %v", ErrInvalid, err)
		}
		jsonVal = json.RawMessage(buf.Bytes())
	}
	if hook == nil || !ns.HooksEnabled() {
		return jsonVal, textVal, nil
	}
	if textVal != "" {
		redacted, err := evalMemoryHook(ctx, hook, textVal)
		if err != nil {
			return nil, "", err
		}
		if redacted != "" {
			textVal = redacted
		}
	}
	if len(jsonVal) > 0 {
		redacted, err := evalMemoryHook(ctx, hook, string(jsonVal))
		if err != nil {
			return nil, "", err
		}
		if redacted != "" {
			encoded, encErr := compactOrQuoteHookJSON(redacted)
			if encErr != nil {
				return nil, "", encErr
			}
			jsonVal = encoded
		}
	}
	return jsonVal, textVal, nil
}

func evalMemoryHook(ctx context.Context, hook HookFunc, input string) (string, error) {
	redacted, denied, reason, err := hook(ctx, input)
	if err != nil {
		return "", fmt.Errorf("%w: hook evaluation failed: %v", ErrHookDenied, err)
	}
	if denied {
		if reason != "" {
			return "", fmt.Errorf("%w: %s", ErrHookDenied, reason)
		}
		return "", ErrHookDenied
	}
	return redacted, nil
}

func compactOrQuoteHookJSON(redacted string) (json.RawMessage, error) {
	rBytes := bytes.TrimSpace([]byte(redacted))
	if len(rBytes) > 0 && json.Valid(rBytes) {
		var buf bytes.Buffer
		if err := json.Compact(&buf, rBytes); err != nil {
			return nil, fmt.Errorf("%w: redacted json invalid: %v", ErrHookDenied, err)
		}
		return json.RawMessage(buf.Bytes()), nil
	}
	quoted, err := json.Marshal(redacted)
	if err != nil {
		return nil, fmt.Errorf("%w: failed to encode redacted value: %v", ErrHookDenied, err)
	}
	return json.RawMessage(quoted), nil
}

// preparePutEntrySlot checks that an entry of ns may replace current, the record of its
// key, which has no revision if there is none. It returns the creation time of the entry.
func (s *Service) preparePutEntrySlot(ctx context.Context, ns *NamespaceSpec, current resources.Record, expectedRev *uint64, writeNow time.Time) (time.Time, error) {
	if current.Revision != 0 {
		existing, err := decodeEntryRecord(current, ns)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return time.Time{}, err
		}
		if err == nil && !existing.IsExpired(writeNow) {
			if expectedRev != nil && *expectedRev != current.Revision {
				return time.Time{}, ErrConflict
			}
			return existing.CreatedAt, nil
		}
	}
	if expectedRev != nil && *expectedRev > 0 {
		return time.Time{}, ErrConflict
	}
	liveCount, err := s.countLiveEntries(ctx, ns, writeNow)
	if err != nil {
		return time.Time{}, err
	}
	if liveCount >= ns.MaxEntries {
		return time.Time{}, fmt.Errorf("%w: namespace %q max_entries (%d) reached", ErrCapacityExceeded, ns.ID, ns.MaxEntries)
	}
	return writeNow, nil
}

func resolveEntryExpiry(now time.Time, ns *NamespaceSpec, ttlSeconds int, explicitExpires *time.Time) (*time.Time, error) {
	if ttlSeconds > 0 {
		if ns.MaxTTLSeconds > 0 && ttlSeconds > ns.MaxTTLSeconds {
			return nil, fmt.Errorf("%w: ttl_seconds %d exceeds namespace max_ttl_seconds %d", ErrInvalid, ttlSeconds, ns.MaxTTLSeconds)
		}
		exp := now.Add(time.Duration(ttlSeconds) * time.Second).UTC()
		return &exp, nil
	}
	if explicitExpires != nil {
		exp := explicitExpires.UTC()
		if !exp.After(now) {
			return nil, fmt.Errorf("%w: expires_at must be in the future", ErrInvalid)
		}
		if ns.MaxTTLSeconds > 0 && exp.Sub(now) > time.Duration(ns.MaxTTLSeconds)*time.Second {
			return nil, fmt.Errorf("%w: expires_at exceeds namespace max_ttl_seconds %d", ErrInvalid, ns.MaxTTLSeconds)
		}
		return &exp, nil
	}
	if ns.DefaultTTLSeconds > 0 {
		exp := now.Add(time.Duration(ns.DefaultTTLSeconds) * time.Second).UTC()
		return &exp, nil
	}
	return nil, nil
}

func (s *Service) countLiveEntries(ctx context.Context, ns *NamespaceSpec, now time.Time) (int, error) {
	records, err := s.store.List(ctx, ns.TenantID, KindEntry)
	if err != nil {
		return 0, err
	}
	prefix := ns.ID + "/"
	live := 0
	for _, rec := range records {
		if !strings.HasPrefix(rec.ID, prefix) {
			continue
		}
		e, decErr := decodeEntryRecord(rec, ns)
		if errors.Is(decErr, ErrNotFound) {
			continue
		}
		if decErr != nil {
			// Count conservatively so malformed records cannot bypass capacity limits.
			live++
			continue
		}
		if !e.IsExpired(now) {
			live++
		}
	}
	return live, nil
}

// GetEntry retrieves a live memory entry if caller holds VerbRead on the namespace.
// Unauthorized namespaces and missing or expired entries all return ErrNotFound.
func (s *Service) GetEntry(ctx context.Context, caller sharing.Caller, namespace, key string) (*Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	now := s.currentTime()
	_, ns, err := s.loadAndAuthorizeNamespace(ctx, caller, namespace, sharing.VerbRead, now)
	if err != nil {
		return nil, err
	}
	if err := ValidateKey(key); err != nil {
		return nil, ErrNotFound
	}
	rec, err := s.store.Get(ctx, caller.TenantID, KindEntry, EntryRecordID(namespace, key))
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	e, err := decodeEntryRecord(rec, ns)
	if err != nil {
		return nil, err
	}
	if e.IsExpired(now) {
		return nil, ErrNotFound
	}
	return e.Clone(), nil
}

// DeleteEntry removes a live memory entry if caller holds VerbUse on the namespace.
// Unreadable namespaces return ErrNotFound; readable namespaces without VerbUse return ErrForbidden
// without inspecting entry existence; missing or expired entries return ErrNotFound.
func (s *Service) DeleteEntry(ctx context.Context, caller sharing.Caller, namespace, key string, expectedRevision ...uint64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(expectedRevision) > 1 {
		return fmt.Errorf("%w: at most one expected revision may be supplied", ErrInvalid)
	}
	var expRev uint64
	if len(expectedRevision) == 1 {
		expRev = expectedRevision[0]
	}

	now := s.currentTime()
	if _, _, err := s.loadAndAuthorizeNamespace(ctx, caller, namespace, sharing.VerbUse, now); err != nil {
		return err
	}
	if err := ValidateKey(key); err != nil {
		return ErrNotFound
	}

	unlock := s.lockNamespace(caller.TenantID, namespace)
	defer unlock()

	now = s.currentTime()
	_, ns, err := s.loadAndAuthorizeNamespace(ctx, caller, namespace, sharing.VerbUse, now)
	if err != nil {
		return err
	}

	recID := EntryRecordID(namespace, key)
	rec, err := s.store.Get(ctx, caller.TenantID, KindEntry, recID)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return ErrNotFound
		}
		return err
	}
	e, err := decodeEntryRecord(rec, ns)
	if err != nil {
		return err
	}
	if e.IsExpired(now) {
		return ErrNotFound
	}
	if expRev != 0 && rec.Revision != expRev {
		return ErrConflict
	}
	targetRev := rec.Revision
	if expRev != 0 {
		targetRev = expRev
	}
	if err := s.store.Delete(ctx, caller.TenantID, KindEntry, recID, targetRev); err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return ErrNotFound
		}
		if errors.Is(err, resources.ErrConflict) {
			return ErrConflict
		}
		return err
	}
	return nil
}

type entryPageCursor struct {
	Tenant    string `json:"t"`
	Namespace string `json:"n"`
	Key       string `json:"k"`
}

func encodeEntryPageCursor(tenant, namespace, key string) string {
	raw, _ := json.Marshal(entryPageCursor{Tenant: tenant, Namespace: namespace, Key: key})
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeEntryPageCursor(cursor, tenant, namespace string) (string, error) {
	if cursor == "" {
		return "", nil
	}
	if len(cursor) > 2048 {
		return "", fmt.Errorf("%w: cursor too long", ErrInvalid)
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return "", fmt.Errorf("%w: malformed cursor", ErrInvalid)
	}
	var c entryPageCursor
	if err := json.Unmarshal(raw, &c); err != nil || c.Tenant != tenant || c.Namespace != namespace || c.Key == "" {
		return "", fmt.Errorf("%w: invalid cursor", ErrInvalid)
	}
	return c.Key, nil
}

// ListEntries returns a sorted, cursor-paginated slice of live entries matching prefix and tags.
func (s *Service) ListEntries(ctx context.Context, caller sharing.Caller, q ListEntriesQuery) (EntryPage, error) {
	if err := ctx.Err(); err != nil {
		return EntryPage{}, err
	}
	now := s.currentTime()
	_, ns, err := s.loadAndAuthorizeNamespace(ctx, caller, q.Namespace, sharing.VerbRead, now)
	if err != nil {
		return EntryPage{}, err
	}
	if q.Limit < 0 {
		return EntryPage{}, fmt.Errorf("%w: limit must be non-negative", ErrInvalid)
	}
	if err := validateBoundedText(q.Prefix, MaxKeyLength, "prefix", false); err != nil {
		return EntryPage{}, err
	}
	if strings.Contains(q.Prefix, "..") {
		return EntryPage{}, fmt.Errorf("%w: invalid prefix", ErrInvalid)
	}
	afterKey, err := decodeEntryPageCursor(q.Cursor, caller.TenantID, q.Namespace)
	if err != nil {
		return EntryPage{}, err
	}
	limit := q.Limit
	if limit == 0 {
		limit = DefaultListLimit
	} else if limit > MaxListLimit {
		limit = MaxListLimit
	}

	entries, err := s.collectMatchingLiveEntries(ctx, ns, q.Prefix, q.Tag, q.Tags, now)
	if err != nil {
		return EntryPage{}, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Key < entries[j].Key })

	page := EntryPage{Entries: make([]*Entry, 0)}
	for _, e := range entries {
		if afterKey != "" && e.Key <= afterKey {
			continue
		}
		if len(page.Entries) == limit {
			page.NextCursor = encodeEntryPageCursor(caller.TenantID, q.Namespace, page.Entries[len(page.Entries)-1].Key)
			break
		}
		page.Entries = append(page.Entries, e.Clone())
	}
	return page, nil
}

func (s *Service) collectMatchingLiveEntries(
	ctx context.Context,
	ns *NamespaceSpec,
	prefix, tag string,
	tags map[string]string,
	now time.Time,
) ([]*Entry, error) {
	records, err := s.store.List(ctx, ns.TenantID, KindEntry)
	if err != nil {
		return nil, err
	}
	nsPrefix := ns.ID + "/"
	out := make([]*Entry, 0)
	for _, rec := range records {
		if !strings.HasPrefix(rec.ID, nsPrefix) {
			continue
		}
		e, decErr := decodeEntryRecord(rec, ns)
		if decErr != nil {
			continue
		}
		if e.IsExpired(now) {
			continue
		}
		if prefix != "" && !strings.HasPrefix(e.Key, prefix) {
			continue
		}
		if !matchesEntryTag(e.Tags, tag) || !matchesEntryTags(e.Tags, tags) {
			continue
		}
		out = append(out, e)
	}
	return out, nil
}

func matchesEntryTag(tags map[string]string, raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return true
	}
	if len(tags) == 0 {
		return false
	}
	if k, v, ok := strings.Cut(raw, "="); ok {
		val, exists := tags[strings.TrimSpace(k)]
		return exists && val == strings.TrimSpace(v)
	}
	if k, v, ok := strings.Cut(raw, ":"); ok {
		val, exists := tags[strings.TrimSpace(k)]
		return exists && val == strings.TrimSpace(v)
	}
	val, exists := tags[raw]
	return exists && val != "" && !strings.EqualFold(val, "false")
}

func matchesEntryTags(entryTags, required map[string]string) bool {
	if len(required) == 0 {
		return true
	}
	for k, v := range required {
		if entryTags[k] != v {
			return false
		}
	}
	return true
}
