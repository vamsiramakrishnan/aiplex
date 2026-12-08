package toolexec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

const (
	// KindSession is the resources.Store record kind for durable MCP sessions.
	KindSession = "mcp-session"

	DefaultMaxSessions = 4096
	DefaultSessionTTL  = 30 * time.Minute

	maxSessionFieldBytes = 512
	maxTouchCASAttempts  = 32
)

var (
	ErrSessionNotFound  = errors.New("mcp session not found")
	ErrSessionForbidden = errors.New("mcp session ownership mismatch")
	ErrSessionExpired   = errors.New("mcp session expired")
	ErrInvalidSession   = errors.New("invalid mcp session")
	ErrSessionConflict  = errors.New("mcp session revision conflict")
	ErrSessionStoreFull = errors.New("mcp session store capacity reached")
)

// SessionOwner binds an MCP session to its exact authenticated caller and
// target connection. Every read, touch, and delete must match all five fields.
type SessionOwner struct {
	TenantID      string `json:"tenant_id"`
	PrincipalID   string `json:"principal_id"`
	ActorID       string `json:"actor_id,omitempty"`
	AccessPointID string `json:"access_point_id,omitempty"`
	ConnectionID  string `json:"connection_id"`
}

func (o SessionOwner) Validate() error {
	if !validSessionIdentifier(o.TenantID) || !validSessionIdentifier(o.PrincipalID) || !validSessionIdentifier(o.ConnectionID) {
		return fmt.Errorf("%w: tenant_id, principal_id, and connection_id must be bounded non-empty identifiers", ErrInvalidSession)
	}
	if o.ActorID != "" && !validSessionIdentifier(o.ActorID) {
		return fmt.Errorf("%w: actor_id must be a bounded identifier", ErrInvalidSession)
	}
	if o.AccessPointID != "" && !validSessionIdentifier(o.AccessPointID) {
		return fmt.Errorf("%w: access_point_id must be a bounded identifier", ErrInvalidSession)
	}
	return nil
}

func (o SessionOwner) Equal(other SessionOwner) bool {
	return o.TenantID == other.TenantID &&
		o.PrincipalID == other.PrincipalID &&
		o.ActorID == other.ActorID &&
		o.AccessPointID == other.AccessPointID &&
		o.ConnectionID == other.ConnectionID
}

func validSessionIdentifier(value string) bool {
	return validIdentifier(value) && len(value) <= maxSessionFieldBytes
}

func validSessionID(id string) bool {
	if id == "" || len(id) > maxSessionFieldBytes {
		return false
	}
	for i := 0; i < len(id); i++ {
		b := id[i]
		if b < 0x21 || b > 0x7e {
			return false
		}
	}
	return true
}

// Session represents an ownership-bound, TTL-enforced MCP session.
type Session struct {
	ID              string       `json:"id"`
	Owner           SessionOwner `json:"owner"`
	ProtocolVersion string       `json:"protocol_version,omitempty"`
	CreatedAt       time.Time    `json:"created_at"`
	LastSeenAt      time.Time    `json:"last_seen_at"`
	ExpiresAt       time.Time    `json:"expires_at"`
}

func (s Session) Validate() error {
	if !validSessionID(s.ID) {
		return fmt.Errorf("%w: session id must be bounded printable ASCII", ErrInvalidSession)
	}
	if err := s.Owner.Validate(); err != nil {
		return err
	}
	if s.ProtocolVersion != "" {
		if _, err := time.Parse("2006-01-02", s.ProtocolVersion); err != nil || !protocolVersion.MatchString(s.ProtocolVersion) {
			return fmt.Errorf("%w: invalid protocol_version", ErrInvalidSession)
		}
	}
	if s.ExpiresAt.IsZero() {
		return fmt.Errorf("%w: expires_at is required", ErrInvalidSession)
	}
	if !s.CreatedAt.IsZero() && !s.ExpiresAt.After(s.CreatedAt) {
		return fmt.Errorf("%w: expires_at must follow created_at", ErrInvalidSession)
	}
	if !s.CreatedAt.IsZero() && !s.LastSeenAt.IsZero() && s.LastSeenAt.Before(s.CreatedAt) {
		return fmt.Errorf("%w: last_seen_at cannot precede created_at", ErrInvalidSession)
	}
	return nil
}

// SessionStore persists and verifies ownership-bound MCP sessions.
type SessionStore interface {
	Put(ctx context.Context, session Session) error
	GetVerified(ctx context.Context, owner SessionOwner, sessionID string) (Session, error)
	Touch(ctx context.Context, owner SessionOwner, sessionID string, ttl time.Duration) (Session, error)
	Delete(ctx context.Context, owner SessionOwner, sessionID string) error
}

type sessionStoreConfig struct {
	clock      func() time.Time
	maxEntries int
	ttl        time.Duration
}

// SessionStoreOption configures MemorySessionStore or ResourceSessionStore.
type SessionStoreOption func(*sessionStoreConfig)

// WithSessionClock overrides the clock used for creation, TTL checks, and touches.
func WithSessionClock(clock func() time.Time) SessionStoreOption {
	return func(c *sessionStoreConfig) {
		if clock != nil {
			c.clock = clock
		}
	}
}

// WithSessionMaxEntries bounds the number of live sessions retained in MemorySessionStore.
func WithSessionMaxEntries(n int) SessionStoreOption {
	return func(c *sessionStoreConfig) {
		if n > 0 {
			c.maxEntries = n
		}
	}
}

// WithSessionTTL sets the default TTL applied when Put receives a zero ExpiresAt.
func WithSessionTTL(ttl time.Duration) SessionStoreOption {
	return func(c *sessionStoreConfig) {
		if ttl > 0 {
			c.ttl = ttl
		}
	}
}

func defaultSessionStoreConfig(opts []SessionStoreOption) sessionStoreConfig {
	cfg := sessionStoreConfig{
		clock:      time.Now,
		maxEntries: DefaultMaxSessions,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return cfg
}

type memorySessionKey struct {
	tenantID string
	id       string
}

// MemorySessionStore is a bounded, concurrency-safe, TTL-enforcing SessionStore
// with an injectable clock.
type MemorySessionStore struct {
	mu         sync.Mutex
	clock      func() time.Time
	maxEntries int
	ttl        time.Duration
	sessions   map[memorySessionKey]Session
}

func NewMemorySessionStore(opts ...SessionStoreOption) *MemorySessionStore {
	cfg := defaultSessionStoreConfig(opts)
	return &MemorySessionStore{
		clock:      cfg.clock,
		maxEntries: cfg.maxEntries,
		ttl:        cfg.ttl,
		sessions:   make(map[memorySessionKey]Session),
	}
}

func (s *MemorySessionStore) ensureLocked() {
	if s.clock == nil {
		s.clock = time.Now
	}
	if s.maxEntries <= 0 {
		s.maxEntries = DefaultMaxSessions
	}
	if s.sessions == nil {
		s.sessions = make(map[memorySessionKey]Session)
	}
}

func normalizeNewSession(session Session, now time.Time, defaultTTL time.Duration) (Session, error) {
	if session.CreatedAt.IsZero() {
		session.CreatedAt = now
	}
	if session.LastSeenAt.IsZero() {
		session.LastSeenAt = session.CreatedAt
	}
	if session.ExpiresAt.IsZero() && defaultTTL > 0 {
		session.ExpiresAt = session.CreatedAt.Add(defaultTTL)
	}
	if err := session.Validate(); err != nil {
		return Session{}, err
	}
	if !now.Before(session.ExpiresAt) {
		return Session{}, ErrSessionExpired
	}
	return session, nil
}

func (s *MemorySessionStore) Put(ctx context.Context, session Session) error {
	if s == nil {
		return fmt.Errorf("%w: nil session store", ErrInvalidSession)
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureLocked()

	now := s.clock().UTC()
	normalized, err := normalizeNewSession(session, now, s.ttl)
	if err != nil {
		return err
	}

	key := memorySessionKey{tenantID: normalized.Owner.TenantID, id: normalized.ID}
	if existing, ok := s.sessions[key]; ok {
		if !existing.Owner.Equal(normalized.Owner) {
			return ErrSessionForbidden
		}
		return ErrSessionConflict
	}

	if len(s.sessions) >= s.maxEntries {
		for k, entry := range s.sessions {
			if !now.Before(entry.ExpiresAt) {
				delete(s.sessions, k)
			}
		}
		if len(s.sessions) >= s.maxEntries {
			return ErrSessionStoreFull
		}
	}

	s.sessions[key] = normalized
	return nil
}

func (s *MemorySessionStore) GetVerified(ctx context.Context, owner SessionOwner, sessionID string) (Session, error) {
	if s == nil {
		return Session{}, fmt.Errorf("%w: nil session store", ErrInvalidSession)
	}
	if err := ctx.Err(); err != nil {
		return Session{}, err
	}
	if err := owner.Validate(); err != nil {
		return Session{}, err
	}
	if !validSessionID(sessionID) {
		return Session{}, fmt.Errorf("%w: invalid session id", ErrInvalidSession)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureLocked()

	now := s.clock().UTC()
	key := memorySessionKey{tenantID: owner.TenantID, id: sessionID}
	entry, ok := s.sessions[key]
	if !ok {
		return Session{}, ErrSessionNotFound
	}
	if !entry.Owner.Equal(owner) {
		return Session{}, ErrSessionForbidden
	}
	if !now.Before(entry.ExpiresAt) {
		return Session{}, ErrSessionExpired
	}
	return entry, nil
}

func (s *MemorySessionStore) Touch(ctx context.Context, owner SessionOwner, sessionID string, ttl time.Duration) (Session, error) {
	if s == nil {
		return Session{}, fmt.Errorf("%w: nil session store", ErrInvalidSession)
	}
	if err := ctx.Err(); err != nil {
		return Session{}, err
	}
	if err := owner.Validate(); err != nil {
		return Session{}, err
	}
	if !validSessionID(sessionID) || ttl < 0 {
		return Session{}, fmt.Errorf("%w: invalid session touch request", ErrInvalidSession)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureLocked()

	now := s.clock().UTC()
	key := memorySessionKey{tenantID: owner.TenantID, id: sessionID}
	entry, ok := s.sessions[key]
	if !ok {
		return Session{}, ErrSessionNotFound
	}
	if !entry.Owner.Equal(owner) {
		return Session{}, ErrSessionForbidden
	}
	if !now.Before(entry.ExpiresAt) {
		return Session{}, ErrSessionExpired
	}

	if now.After(entry.LastSeenAt) {
		entry.LastSeenAt = now
	}
	if ttl > 0 {
		entry.ExpiresAt = now.Add(ttl)
	}
	s.sessions[key] = entry
	return entry, nil
}

func (s *MemorySessionStore) Delete(ctx context.Context, owner SessionOwner, sessionID string) error {
	if s == nil {
		return fmt.Errorf("%w: nil session store", ErrInvalidSession)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := owner.Validate(); err != nil {
		return err
	}
	if !validSessionID(sessionID) {
		return fmt.Errorf("%w: invalid session id", ErrInvalidSession)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureLocked()

	key := memorySessionKey{tenantID: owner.TenantID, id: sessionID}
	entry, ok := s.sessions[key]
	if !ok {
		return ErrSessionNotFound
	}
	if !entry.Owner.Equal(owner) {
		return ErrSessionForbidden
	}
	delete(s.sessions, key)
	return nil
}

// Len returns the current number of entries stored in MemorySessionStore.
func (s *MemorySessionStore) Len() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions)
}

// ResourceSessionStore persists ownership-bound MCP sessions in resources.Store
// under KindSession ("mcp-session") using optimistic CAS revision checks.
type ResourceSessionStore struct {
	store resources.Store
	clock func() time.Time
	ttl   time.Duration
}

func NewResourceSessionStore(store resources.Store, opts ...SessionStoreOption) *ResourceSessionStore {
	cfg := defaultSessionStoreConfig(opts)
	return &ResourceSessionStore{
		store: store,
		clock: cfg.clock,
		ttl:   cfg.ttl,
	}
}

func (s *ResourceSessionStore) now() time.Time {
	if s.clock != nil {
		return s.clock().UTC()
	}
	return time.Now().UTC()
}

func decodeSessionRecord(rec resources.Record, expectedID string) (Session, error) {
	var sess Session
	if err := json.Unmarshal(rec.Spec, &sess); err != nil {
		return Session{}, fmt.Errorf("%w: malformed session record", ErrInvalidSession)
	}
	if err := sess.Validate(); err != nil {
		return Session{}, err
	}
	if sess.ID != expectedID || sess.Owner.TenantID != rec.TenantID || rec.Kind != KindSession {
		return Session{}, fmt.Errorf("%w: session record identity mismatch", ErrInvalidSession)
	}
	return sess, nil
}

func (s *ResourceSessionStore) Put(ctx context.Context, session Session) error {
	if s == nil || s.store == nil {
		return fmt.Errorf("%w: nil resource session store", ErrInvalidSession)
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	now := s.now()
	normalized, err := normalizeNewSession(session, now, s.ttl)
	if err != nil {
		return err
	}
	spec, err := json.Marshal(normalized)
	if err != nil {
		return fmt.Errorf("%w: encode session: %v", ErrInvalidSession, err)
	}

	rec := resources.Record{
		TenantID: normalized.Owner.TenantID,
		Kind:     KindSession,
		ID:       normalized.ID,
		Spec:     spec,
	}
	if _, err = s.store.Put(ctx, rec, 0); err != nil {
		if errors.Is(err, resources.ErrConflict) {
			existing, getErr := s.store.Get(ctx, normalized.Owner.TenantID, KindSession, normalized.ID)
			if getErr == nil {
				if prior, decErr := decodeSessionRecord(existing, normalized.ID); decErr == nil && !prior.Owner.Equal(normalized.Owner) {
					return ErrSessionForbidden
				}
			}
			return fmt.Errorf("%w: %w", ErrSessionConflict, err)
		}
		return err
	}
	return nil
}

func (s *ResourceSessionStore) GetVerified(ctx context.Context, owner SessionOwner, sessionID string) (Session, error) {
	if s == nil || s.store == nil {
		return Session{}, fmt.Errorf("%w: nil resource session store", ErrInvalidSession)
	}
	if err := ctx.Err(); err != nil {
		return Session{}, err
	}
	if err := owner.Validate(); err != nil {
		return Session{}, err
	}
	if !validSessionID(sessionID) {
		return Session{}, fmt.Errorf("%w: invalid session id", ErrInvalidSession)
	}

	rec, err := s.store.Get(ctx, owner.TenantID, KindSession, sessionID)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return Session{}, ErrSessionNotFound
		}
		return Session{}, err
	}
	sess, err := decodeSessionRecord(rec, sessionID)
	if err != nil {
		return Session{}, err
	}
	if !sess.Owner.Equal(owner) {
		return Session{}, ErrSessionForbidden
	}
	if !s.now().Before(sess.ExpiresAt) {
		return Session{}, ErrSessionExpired
	}
	return sess, nil
}

func (s *ResourceSessionStore) Touch(ctx context.Context, owner SessionOwner, sessionID string, ttl time.Duration) (Session, error) {
	if s == nil || s.store == nil {
		return Session{}, fmt.Errorf("%w: nil resource session store", ErrInvalidSession)
	}
	if err := ctx.Err(); err != nil {
		return Session{}, err
	}
	if err := owner.Validate(); err != nil {
		return Session{}, err
	}
	if !validSessionID(sessionID) || ttl < 0 {
		return Session{}, fmt.Errorf("%w: invalid session touch request", ErrInvalidSession)
	}

	for attempt := 0; attempt < maxTouchCASAttempts; attempt++ {
		rec, err := s.store.Get(ctx, owner.TenantID, KindSession, sessionID)
		if err != nil {
			if errors.Is(err, resources.ErrNotFound) {
				return Session{}, ErrSessionNotFound
			}
			return Session{}, err
		}
		sess, err := decodeSessionRecord(rec, sessionID)
		if err != nil {
			return Session{}, err
		}
		if !sess.Owner.Equal(owner) {
			return Session{}, ErrSessionForbidden
		}
		now := s.now()
		if !now.Before(sess.ExpiresAt) {
			return Session{}, ErrSessionExpired
		}
		if now.After(sess.LastSeenAt) {
			sess.LastSeenAt = now
		}
		if ttl > 0 {
			sess.ExpiresAt = now.Add(ttl)
		}
		spec, err := json.Marshal(sess)
		if err != nil {
			return Session{}, fmt.Errorf("%w: encode session: %v", ErrInvalidSession, err)
		}
		_, err = s.store.Put(ctx, resources.Record{
			TenantID: owner.TenantID,
			Kind:     KindSession,
			ID:       sessionID,
			Spec:     spec,
		}, rec.Revision)
		if err == nil {
			return sess, nil
		}
		if !errors.Is(err, resources.ErrConflict) {
			return Session{}, err
		}
	}
	return Session{}, fmt.Errorf("%w: %w", ErrSessionConflict, resources.ErrConflict)
}

func (s *ResourceSessionStore) Delete(ctx context.Context, owner SessionOwner, sessionID string) error {
	if s == nil || s.store == nil {
		return fmt.Errorf("%w: nil resource session store", ErrInvalidSession)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := owner.Validate(); err != nil {
		return err
	}
	if !validSessionID(sessionID) {
		return fmt.Errorf("%w: invalid session id", ErrInvalidSession)
	}

	rec, err := s.store.Get(ctx, owner.TenantID, KindSession, sessionID)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return ErrSessionNotFound
		}
		return err
	}
	sess, err := decodeSessionRecord(rec, sessionID)
	if err != nil {
		return err
	}
	if !sess.Owner.Equal(owner) {
		return ErrSessionForbidden
	}
	if err = s.store.Delete(ctx, owner.TenantID, KindSession, sessionID, rec.Revision); err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return ErrSessionNotFound
		}
		if errors.Is(err, resources.ErrConflict) {
			return fmt.Errorf("%w: %w", ErrSessionConflict, err)
		}
		return err
	}
	return nil
}
