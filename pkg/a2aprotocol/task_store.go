package a2aprotocol

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

const (
	KindTaskOwner   = "a2a-task-owner"
	DefaultMaxTasks = 16384
	DefaultTaskTTL  = 24 * time.Hour

	maxCoordinateBytes          = 512
	maxCASAttempts              = 3
	defaultResourceCleanupLimit = 64
)

var (
	ErrTaskNotFound  = errors.New("a2a task not found")
	ErrTaskForbidden = errors.New("a2a task owned by another caller")
	ErrTaskExpired   = errors.New("a2a task ownership expired")
	ErrTaskInvalid   = errors.New("invalid a2a task ownership record")
	ErrTaskStoreFull = errors.New("a2a task ownership store full")
)

// TaskOwner binds an A2A task_id to its initiating tenant, principal, optional
// delegated actor, optional access point, and target connection.
type TaskOwner struct {
	TaskID        string    `json:"task_id"`
	TenantID      string    `json:"tenant_id"`
	PrincipalID   string    `json:"principal_id"`
	ActorID       string    `json:"actor_id,omitempty"`
	AccessPointID string    `json:"access_point_id,omitempty"`
	ConnectionID  string    `json:"connection_id"`
	CreatedAt     time.Time `json:"created_at"`
	ExpiresAt     time.Time `json:"expires_at"`
}

// TaskOwnershipStore enforces fail-closed task_id ownership for A2A tasks.
type TaskOwnershipStore interface {
	// Bind records task ownership. It is idempotent only when the existing
	// record has identical (TenantID, PrincipalID, ActorID, ConnectionID) and
	// has not expired; attempting to steal an existing TaskID returns ErrTaskForbidden.
	Bind(ctx context.Context, owner TaskOwner) error

	// VerifyOwner verifies that taskID exists, belongs to the exact
	// (tenant, principal, actor, connID) tuple, and has not expired.
	VerifyOwner(ctx context.Context, tenant, principal, actor, connID, taskID string) (TaskOwner, error)
}

type taskStoreConfig struct {
	clock    func() time.Time
	ttl      time.Duration
	maxTasks int
}

// TaskStoreOption configures MemoryTaskStore or ResourceTaskStore.
type TaskStoreOption func(*taskStoreConfig)

// WithTaskClock overrides the clock used for timestamps and TTL expiration.
func WithTaskClock(clock func() time.Time) TaskStoreOption {
	return func(c *taskStoreConfig) {
		if clock != nil {
			c.clock = clock
		}
	}
}

// WithTaskTTL sets the default ownership TTL applied when ExpiresAt is zero.
func WithTaskTTL(ttl time.Duration) TaskStoreOption {
	return func(c *taskStoreConfig) {
		if ttl > 0 {
			c.ttl = ttl
		}
	}
}

// WithMaxTasks sets the maximum number of entries retained by MemoryTaskStore.
func WithMaxTasks(maxTasks int) TaskStoreOption {
	return func(c *taskStoreConfig) {
		if maxTasks > 0 {
			c.maxTasks = maxTasks
		}
	}
}

func defaultTaskStoreConfig(opts []TaskStoreOption) taskStoreConfig {
	cfg := taskStoreConfig{
		clock:    time.Now,
		ttl:      DefaultTaskTTL,
		maxTasks: DefaultMaxTasks,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return cfg
}

// MemoryTaskStore is a bounded, thread-safe, TTL-enforcing in-memory
// TaskOwnershipStore with an injected clock.
type MemoryTaskStore struct {
	mu       sync.Mutex
	entries  map[[2]string]TaskOwner
	maxTasks int
	ttl      time.Duration
	clock    func() time.Time
}

// NewMemoryTaskStore constructs a bounded MemoryTaskStore.
func NewMemoryTaskStore(opts ...TaskStoreOption) *MemoryTaskStore {
	cfg := defaultTaskStoreConfig(opts)
	return &MemoryTaskStore{
		entries:  make(map[[2]string]TaskOwner),
		maxTasks: cfg.maxTasks,
		ttl:      cfg.ttl,
		clock:    cfg.clock,
	}
}

// Bind records ownership for (owner.TenantID, owner.TaskID) or succeeds
// idempotently when already bound to the exact same owner and not yet expired.
func (s *MemoryTaskStore) Bind(ctx context.Context, owner TaskOwner) error {
	if s == nil {
		return ErrTaskInvalid
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	now := s.clock().UTC()
	normalized, err := normalizeAndValidateTaskOwner(owner, now, s.ttl)
	if err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	key := [2]string{normalized.TenantID, normalized.TaskID}
	if existing, ok := s.entries[key]; ok {
		if !now.Before(existing.ExpiresAt) {
			return ErrTaskExpired
		}
		if !sameTaskOwner(existing, normalized) {
			return ErrTaskForbidden
		}
		return nil
	}

	if len(s.entries) >= s.maxTasks {
		for id, entry := range s.entries {
			if !now.Before(entry.ExpiresAt) {
				delete(s.entries, id)
			}
		}
		if len(s.entries) >= s.maxTasks {
			return ErrTaskStoreFull
		}
	}
	s.entries[key] = normalized
	return nil
}

// VerifyOwner checks that taskID is owned by (tenant, principal, actor, connID)
// and has not expired.
func (s *MemoryTaskStore) VerifyOwner(ctx context.Context, tenant, principal, actor, connID, taskID string) (TaskOwner, error) {
	if s == nil {
		return TaskOwner{}, ErrTaskInvalid
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return TaskOwner{}, err
		}
	}
	if err := validateVerifyInputs(tenant, principal, actor, connID, taskID); err != nil {
		return TaskOwner{}, err
	}

	now := s.clock().UTC()

	s.mu.Lock()
	defer s.mu.Unlock()

	entry, ok := s.entries[[2]string{tenant, taskID}]
	if !ok || entry.TenantID != tenant {
		return TaskOwner{}, ErrTaskNotFound
	}
	if entry.PrincipalID != principal || entry.ActorID != actor || entry.ConnectionID != connID {
		return TaskOwner{}, ErrTaskForbidden
	}
	if !now.Before(entry.ExpiresAt) {
		return TaskOwner{}, ErrTaskExpired
	}
	return entry, nil
}

// Len returns the number of entries currently stored in MemoryTaskStore.
func (s *MemoryTaskStore) Len() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.entries)
}

// ResourceTaskStore persists A2A task ownership in a resources.Store using
// KindTaskOwner ("a2a-task-owner") and compare-and-swap creation (Put(rec, 0))
// to prevent concurrent callers across replicas from claiming the same task_id.
type ResourceTaskStore struct {
	store resources.Store
	ttl   time.Duration
	clock func() time.Time
}

// NewResourceTaskStore constructs a CAS-backed ResourceTaskStore over store.
func NewResourceTaskStore(store resources.Store, opts ...TaskStoreOption) *ResourceTaskStore {
	cfg := defaultTaskStoreConfig(opts)
	return &ResourceTaskStore{
		store: store,
		ttl:   cfg.ttl,
		clock: cfg.clock,
	}
}

// Bind atomically creates a task ownership record via Put(rec, 0). On
// resources.ErrConflict, it inspects the committed owner and succeeds only if
// (TenantID, PrincipalID, ActorID, ConnectionID) match and the record is live.
func (s *ResourceTaskStore) Bind(ctx context.Context, owner TaskOwner) error {
	if s == nil || s.store == nil {
		return ErrTaskInvalid
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	now := s.clock().UTC()
	normalized, err := normalizeAndValidateTaskOwner(owner, now, s.ttl)
	if err != nil {
		return err
	}
	spec, err := json.Marshal(normalized)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrTaskInvalid, err)
	}
	rec := resources.Record{
		TenantID: normalized.TenantID,
		Kind:     KindTaskOwner,
		ID:       normalized.TaskID,
		Spec:     spec,
	}
	for attempt := 0; attempt < maxCASAttempts; attempt++ {
		if _, err := s.store.Put(ctx, rec, 0); err == nil {
			if _, cleanErr := s.cleanupExpiredExcept(ctx, normalized.TenantID, normalized.TaskID, defaultResourceCleanupLimit); cleanErr != nil {
				slog.Warn("a2aprotocol: cleanup expired task owners failed", "tenant", normalized.TenantID, "err", cleanErr)
			}
			return nil
		} else if !errors.Is(err, resources.ErrConflict) {
			return err
		}

		existingRec, getErr := s.store.Get(ctx, normalized.TenantID, KindTaskOwner, normalized.TaskID)
		if errors.Is(getErr, resources.ErrNotFound) {
			continue
		}
		if getErr != nil {
			return getErr
		}
		var existing TaskOwner
		if err := json.Unmarshal(existingRec.Spec, &existing); err != nil {
			return fmt.Errorf("%w: corrupt stored task ownership", ErrTaskInvalid)
		}
		if err := validateStoredTaskOwner(existing, normalized.TaskID); err != nil {
			return err
		}
		if !now.Before(existing.ExpiresAt) {
			return ErrTaskExpired
		}
		if !sameTaskOwner(existing, normalized) {
			return ErrTaskForbidden
		}
		return nil
	}
	return ErrTaskForbidden
}

// VerifyOwner verifies stored ownership for taskID in tenant against
// (principal, actor, connID) and checks TTL expiration.
func (s *ResourceTaskStore) VerifyOwner(ctx context.Context, tenant, principal, actor, connID, taskID string) (TaskOwner, error) {
	if s == nil || s.store == nil {
		return TaskOwner{}, ErrTaskInvalid
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return TaskOwner{}, err
	}
	if err := validateVerifyInputs(tenant, principal, actor, connID, taskID); err != nil {
		return TaskOwner{}, err
	}
	rec, err := s.store.Get(ctx, tenant, KindTaskOwner, taskID)
	if errors.Is(err, resources.ErrNotFound) {
		return TaskOwner{}, ErrTaskNotFound
	}
	if err != nil {
		return TaskOwner{}, err
	}
	var existing TaskOwner
	if err := json.Unmarshal(rec.Spec, &existing); err != nil {
		return TaskOwner{}, fmt.Errorf("%w: corrupt stored task ownership", ErrTaskInvalid)
	}
	if err := validateStoredTaskOwner(existing, taskID); err != nil {
		return TaskOwner{}, err
	}
	if existing.TenantID != tenant {
		return TaskOwner{}, ErrTaskNotFound
	}
	if existing.PrincipalID != principal || existing.ActorID != actor || existing.ConnectionID != connID {
		return TaskOwner{}, ErrTaskForbidden
	}
	now := s.clock().UTC()
	if !now.Before(existing.ExpiresAt) {
		return TaskOwner{}, ErrTaskExpired
	}
	return existing, nil
}

// CleanupExpired removes up to limit expired task ownership records for tenant.
// When limit <= 0, defaultResourceCleanupLimit is used.
func (s *ResourceTaskStore) CleanupExpired(ctx context.Context, tenant string, limit int) (int, error) {
	if s == nil || s.store == nil {
		return 0, ErrTaskInvalid
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if !validCoordinate(tenant, maxCoordinateBytes) {
		return 0, fmt.Errorf("%w: invalid tenant_id", ErrTaskInvalid)
	}
	return s.cleanupExpiredExcept(ctx, tenant, "", limit)
}

func (s *ResourceTaskStore) cleanupExpiredExcept(ctx context.Context, tenant, skipID string, limit int) (int, error) {
	if limit <= 0 {
		limit = defaultResourceCleanupLimit
	}
	recs, err := s.store.List(ctx, tenant, KindTaskOwner)
	if err != nil {
		return 0, err
	}
	now := s.clock().UTC()
	deleted := 0
	for _, rec := range recs {
		if deleted >= limit {
			break
		}
		if skipID != "" && rec.ID == skipID {
			continue
		}
		var existing TaskOwner
		if err := json.Unmarshal(rec.Spec, &existing); err != nil {
			continue
		}
		if existing.ExpiresAt.IsZero() || now.Before(existing.ExpiresAt) {
			continue
		}
		if delErr := s.store.Delete(ctx, tenant, KindTaskOwner, rec.ID, rec.Revision); delErr != nil {
			if errors.Is(delErr, resources.ErrNotFound) || errors.Is(delErr, resources.ErrConflict) {
				continue
			}
			return deleted, delErr
		}
		deleted++
	}
	return deleted, nil
}

func normalizeAndValidateTaskOwner(owner TaskOwner, now time.Time, ttl time.Duration) (TaskOwner, error) {
	if !ValidTaskID(owner.TaskID) {
		return TaskOwner{}, fmt.Errorf("%w: invalid task_id", ErrTaskInvalid)
	}
	if !validCoordinate(owner.TenantID, maxCoordinateBytes) || !validCoordinate(owner.PrincipalID, maxCoordinateBytes) || !validCoordinate(owner.ConnectionID, maxCoordinateBytes) {
		return TaskOwner{}, fmt.Errorf("%w: tenant_id, principal_id, and connection_id are required", ErrTaskInvalid)
	}
	if owner.ActorID != "" && !validCoordinate(owner.ActorID, maxCoordinateBytes) {
		return TaskOwner{}, fmt.Errorf("%w: invalid actor_id", ErrTaskInvalid)
	}
	if owner.AccessPointID != "" && !validCoordinate(owner.AccessPointID, maxCoordinateBytes) {
		return TaskOwner{}, fmt.Errorf("%w: invalid access_point_id", ErrTaskInvalid)
	}
	if owner.CreatedAt.IsZero() {
		owner.CreatedAt = now
	} else {
		owner.CreatedAt = owner.CreatedAt.UTC()
	}
	if owner.ExpiresAt.IsZero() {
		owner.ExpiresAt = owner.CreatedAt.Add(ttl)
	} else {
		owner.ExpiresAt = owner.ExpiresAt.UTC()
	}
	if !owner.ExpiresAt.After(owner.CreatedAt) {
		return TaskOwner{}, fmt.Errorf("%w: expires_at must follow created_at", ErrTaskInvalid)
	}
	if !now.Before(owner.ExpiresAt) {
		return TaskOwner{}, ErrTaskExpired
	}
	return owner, nil
}

func validateStoredTaskOwner(owner TaskOwner, expectedTaskID string) error {
	if owner.TaskID != expectedTaskID || !ValidTaskID(owner.TaskID) ||
		!validCoordinate(owner.TenantID, maxCoordinateBytes) ||
		!validCoordinate(owner.PrincipalID, maxCoordinateBytes) ||
		!validCoordinate(owner.ConnectionID, maxCoordinateBytes) ||
		owner.CreatedAt.IsZero() || !owner.ExpiresAt.After(owner.CreatedAt) {
		return ErrTaskInvalid
	}
	return nil
}

func validateVerifyInputs(tenant, principal, actor, connID, taskID string) error {
	if !ValidTaskID(taskID) {
		return fmt.Errorf("%w: invalid task_id", ErrTaskInvalid)
	}
	if !validCoordinate(tenant, maxCoordinateBytes) || !validCoordinate(principal, maxCoordinateBytes) || !validCoordinate(connID, maxCoordinateBytes) {
		return fmt.Errorf("%w: tenant, principal, and connection_id are required", ErrTaskInvalid)
	}
	if actor != "" && !validCoordinate(actor, maxCoordinateBytes) {
		return fmt.Errorf("%w: invalid actor_id", ErrTaskInvalid)
	}
	return nil
}

func sameTaskOwner(a, b TaskOwner) bool {
	return a.TenantID == b.TenantID &&
		a.PrincipalID == b.PrincipalID &&
		a.ActorID == b.ActorID &&
		a.ConnectionID == b.ConnectionID
}

func validCoordinate(value string, maxBytes int) bool {
	if value == "" || len(value) > maxBytes || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}
