package connections

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	lru "github.com/hashicorp/golang-lru/v2"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/vamsiramakrishnan/aiplex/internal/secrets"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/retry"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
	"golang.org/x/time/rate"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	maxDelegatedOAuthSessionBytes = 1 << 20 // 1 MiB

	// A lost attempt means that another write to the same session succeeded. A
	// sign-in writes three times, so 15 suffice for five of them at once.
	maxRecordAttempts = 15
	// maxRecordCleanup bounds the record. Only late or failed cleanup adds entries.
	maxRecordCleanup = 32
	// maxUnrecorded bounds the versions in a row that no record names.
	maxUnrecorded = maxRecordCleanup / 2
	// sessionCleanupTimeout bounds the destroy requests after a commit.
	sessionCleanupTimeout = 5 * time.Second
	// unrecordedGrace covers a write that has stored its version but not
	// recorded it yet. The broker gives a write 15 s, and clocks can differ.
	unrecordedGrace  = 30 * time.Second
	knownVersionLife = 30 * time.Second
	// maxKnownVersions bounds what one replica remembers about Secret Manager.
	maxKnownVersions = 10_000
)

// sessionRecord is what all replicas share about one user's delegated session:
// the exact secret version that holds it, or the reason it ended. A replica
// reads it before every use, so a sign-out or a new sign-in applies everywhere
// as soon as it is written. It holds no token and names no user.
type sessionRecord struct {
	Version  string `json:"version"`
	TenantID string `json:"tenant_id"`
	// Generation counts every change of the session, but not cleanup.
	Generation    uint64 `json:"generation"`
	SecretVersion string `json:"secret_version,omitempty"`
	// Storage is secrets.StoredVersion.Storage, or "" when not known yet.
	Storage string `json:"storage,omitempty"`
	// Ended is the reason that the user has to sign in again.
	Ended string `json:"ended,omitempty"`
	// Unrevoked is true after a sign-out while the provider still has to revoke
	// the grant. SecretVersion holds it, or is "" until somebody could look.
	Unrevoked bool `json:"unrevoked,omitempty"`
	// Claim is the random name of the exchange that may send the refresh token
	// until ClaimedUntil. It outlives a sign-out, because the provider has to
	// revoke the refresh token that comes out of the exchange. Unstored means
	// that a replica keeps this result because it could not be stored.
	Claim        string    `json:"claim,omitempty"`
	ClaimedUntil time.Time `json:"claimed_until,omitzero"`
	Unstored     bool      `json:"unstored,omitempty"`
	// A session that this record does not name counts only when it was written
	// after AcceptAfter.
	AcceptAfter time.Time `json:"accept_after"`
	// Until SigningIn a sign-in may still record the version that it has stored.
	// Nobody else does it before: the version could be replaced again meanwhile,
	// and the sign-in would then bring back the old one. A sign-out clears it.
	SigningIn time.Time `json:"signing_in,omitzero"`
	// Cleanup lists versions that have to be destroyed, each with the time
	// before which it must stay.
	Cleanup map[string]time.Time `json:"cleanup,omitempty"`

	revision uint64
}

func (r sessionRecord) exists() bool { return r.Generation > 0 }

// version identifies the session for a broker. Secret Manager restarts version
// numbers when a deleted secret is created again; the generation does not.
func (r sessionRecord) version() string { return fmt.Sprintf("%s#%d", r.SecretVersion, r.Generation) }

func (r sessionRecord) refusal() error {
	if r.Ended == "" {
		return &identityplex.SessionEndedError{Reason: identityplex.OAuthReasonNoSession}
	}
	return &identityplex.SessionEndedError{Reason: r.Ended}
}

// holder is the version whose grant is still needed: for calls, or after a
// sign-out for the provider.
func (r sessionRecord) holder() string {
	if r.Ended != "" && !r.Unrevoked {
		return ""
	}
	return r.SecretVersion
}

// secretID is the secret that holds the session. It is the first one unless the
// session moved.
func (r sessionRecord) secretID(tenant, key string) string {
	if r.SecretVersion != "" {
		return secrets.SecretIDOf(r.SecretVersion)
	}
	return delegatedOAuthSecretID(tenant, key)
}

// holding returns the record that follows r when v holds the session. The
// versions before v that r does not name, as far as limit, belong to writes that
// failed, or to one that is about to record its version.
func (r sessionRecord) holding(v secrets.StoredVersion, limit int, now time.Time) sessionRecord {
	next := sessionRecord{Generation: r.Generation + 1, SecretVersion: v.Name, Storage: v.Storage, AcceptAfter: now, Cleanup: r.Cleanup, revision: r.revision}
	return next.obsolete(now, r.holder()).
		obsolete(now.Add(unrecordedGrace), secrets.VersionsBetween(r.SecretVersion, v.Name, limit)...)
}

// signingIn returns r while a sign-in stores its version.
func (r sessionRecord) signingIn(now time.Time) sessionRecord {
	if !r.exists() {
		r = r.ending(identityplex.OAuthReasonNoSession, now)
	}
	r.SigningIn = now.Add(unrecordedGrace)
	return r
}

// ending returns the record that follows r when the session ends for reason and
// nobody needs its grant any more.
func (r sessionRecord) ending(reason string, now time.Time) sessionRecord {
	r = r.obsolete(now, r.holder()).unclaimed()
	r.Generation, r.Ended, r.Unrevoked = r.Generation+1, reason, false
	return r
}

// signedOut returns the record that follows r when the user signs out and the
// provider has not been told.
func (r sessionRecord) signedOut() sessionRecord {
	r.Generation, r.Ended, r.Unrevoked, r.SigningIn = r.Generation+1, identityplex.OAuthReasonSignedOut, true, time.Time{}
	return r
}

// revoking returns the signed-out record r with version as the holder of the
// grant that the provider has to revoke.
func (r sessionRecord) revoking(version string, now time.Time) sessionRecord {
	r = r.obsolete(now, r.holder()).unclaimed().
		obsolete(now.Add(unrecordedGrace), secrets.VersionsBetween(r.SecretVersion, version, maxUnrecorded)...)
	r.SecretVersion, r.Unrevoked = version, true
	return r
}

// revoked returns r without the grant that the provider had to revoke.
func (r sessionRecord) revoked(now time.Time) sessionRecord {
	r = r.obsolete(now, r.holder()).unclaimed()
	r.Unrevoked = false
	return r
}

// writing reports whether a refresh or a sign-in may still record a version that
// it has stored. Until then a sign-out must not take that version for the
// leftover of a write that failed.
func (r sessionRecord) writing(now time.Time) bool {
	return now.Before(r.ClaimedUntil) || now.Before(r.SigningIn)
}

func (r sessionRecord) claimed(claim string, unstored bool, now time.Time) sessionRecord {
	r.Claim, r.ClaimedUntil, r.Unstored = claim, now.Add(identityplex.RefreshClaimLife), unstored
	return r
}

func (r sessionRecord) unclaimed() sessionRecord {
	r.Claim, r.ClaimedUntil, r.Unstored = "", time.Time{}, false
	return r
}

// obsolete puts versions on the cleanup list. They must stay until from.
func (r sessionRecord) obsolete(from time.Time, versions ...string) sessionRecord {
	r.Cleanup = maps.Clone(r.Cleanup)
	if r.Cleanup == nil {
		r.Cleanup = map[string]time.Time{}
	}
	for _, v := range versions {
		if known, ok := r.Cleanup[v]; !ok || from.Before(known) {
			r.Cleanup[v] = from
		}
	}
	return r
}

// due returns the listed versions that can go now. After a sign-out nobody
// comes back for the rest, so only a write in progress keeps them.
func (r sessionRecord) due(now time.Time) []string {
	all := r.Ended == identityplex.OAuthReasonSignedOut && !r.writing(now)
	var due []string
	for _, version := range slices.Sorted(maps.Keys(r.Cleanup)) {
		if all || !now.Before(r.Cleanup[version]) {
			due = append(due, version)
		}
	}
	return due
}

// continues reports whether a refresh of version may still commit. Two replicas
// can exchange one refresh token at the same time when the provider kept it so
// far and begins to replace it, or when a claim ran out. The provider then
// refuses the slower request, and that replica can record the refusal first.
// The successful exchange proves the refusal wrong.
func (r sessionRecord) continues(version string) bool {
	switch r.Ended {
	case "":
		return r.exists() && r.version() == version
	case identityplex.OAuthReasonInvalidGrant:
		r.Generation--
		return r.version() == version
	}
	return false
}

// needs reports whether the result of a refresh of version still has a use: for
// calls, or after a sign-out for the provider.
func (r sessionRecord) needs(version string) bool {
	name, _, _ := strings.Cut(version, "#")
	return r.continues(version) || (r.Unrevoked && r.SecretVersion == name)
}

type sessionVault interface {
	AppendVersion(ctx context.Context, secretID string, data []byte) (secrets.StoredVersion, error)
	DescribeVersion(ctx context.Context, secretID, name string) (secrets.StoredVersion, error)
	GetLatestVersion(ctx context.Context, secretID string) ([]byte, string, error)
	GetVersion(ctx context.Context, name string) ([]byte, error)
	DestroyVersion(ctx context.Context, name string) error
	RequiredStorage() string
	OwnsVersion(name string) bool
}

var _ sessionVault = (*secrets.Manager)(nil)
var _ identityplex.SharedSessionStore = (*SecretManagerSessionStore)(nil)

// SecretManagerSessionStore keeps the sealed session in Secret Manager and its
// record in the resource store.
type SecretManagerSessionStore struct {
	Manager sessionVault
	Records resources.Store
	Now     func() time.Time
	started time.Time
	known   *lru.Cache[string, knownVersion]
	looked  *lru.Cache[string, struct{}] // first secrets of moved sessions
	// uncleaned lists the sessions whose cleanup failed last. Refused requests
	// count against the write quota that sign-ins need. Until one cleanup works
	// again, the refreshes of all these sessions share cleanAgain.
	uncleaned  *lru.Cache[string, struct{}]
	cleanAgain *rate.Limiter
}

// knownVersion is the last answer to a question for metadata, or its error.
type knownVersion struct {
	secrets.StoredVersion
	err   error
	until time.Time
}

func newSessionStore(vault sessionVault, records resources.Store) *SecretManagerSessionStore {
	known, _ := lru.New[string, knownVersion](maxKnownVersions)
	looked, _ := lru.New[string, struct{}](maxKnownVersions)
	uncleaned, _ := lru.New[string, struct{}](maxKnownVersions)
	return &SecretManagerSessionStore{Manager: vault, Records: records, started: time.Now().UTC(),
		known: known, looked: looked, uncleaned: uncleaned, cleanAgain: rate.NewLimiter(1, 1)}
}

func (SecretManagerSessionStore) String() string   { return "SecretManagerSessionStore(redacted)" }
func (SecretManagerSessionStore) GoString() string { return "SecretManagerSessionStore(redacted)" }

func NewDelegatedOAuthSessionStore(sm *secrets.Manager, records resources.Store, allowMemoryDev bool) (identityplex.SessionSecretStore, error) {
	if sm != nil {
		if records == nil {
			return nil, fmt.Errorf("delegated OAuth session store requires a resource store")
		}
		return newSessionStore(sm, records), nil
	}
	if allowMemoryDev {
		return identityplex.NewMemorySessionSecretStore(), nil
	}
	return nil, fmt.Errorf("delegated OAuth session store requires Secret Manager outside development mode")
}

func (s *SecretManagerSessionStore) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

type delegatedOAuthSessionEnvelope struct {
	Version  string `json:"version"`
	TenantID string `json:"tenant_id"`
	Key      string `json:"key"`
	Deleted  bool   `json:"deleted,omitempty"`
	Sealed   []byte `json:"sealed,omitempty"`
}

func (delegatedOAuthSessionEnvelope) String() string {
	return "delegatedOAuthSessionEnvelope(redacted)"
}
func (delegatedOAuthSessionEnvelope) GoString() string {
	return "delegatedOAuthSessionEnvelope(redacted)"
}

func hashedSecretID(parts any) string {
	b, _ := json.Marshal(parts)
	sum := sha256.Sum256(b)
	return secrets.SessionPrefix + hex.EncodeToString(sum[:])
}

func delegatedOAuthSecretID(tenant, key string) string { return hashedSecretID([2]string{tenant, key}) }

// recordID is the digest at the end of the first secret name of the session.
func recordID(tenant, key string) string {
	return strings.TrimPrefix(delegatedOAuthSecretID(tenant, key), secrets.SessionPrefix)
}

// A secret keeps its locations for life. A session whose secret does not
// satisfy the configured location and key therefore moves to another name.
func movedSecretID(tenant, key, storage string) string {
	return hashedSecretID([3]string{tenant, key, storage})
}

func decodeDelegatedSessionEnvelope(raw []byte, tenant, key string) (delegatedOAuthSessionEnvelope, error) {
	if len(raw) == 0 || len(raw) > maxDelegatedOAuthSessionBytes {
		return delegatedOAuthSessionEnvelope{}, fmt.Errorf("invalid delegated OAuth session envelope size")
	}
	var env delegatedOAuthSessionEnvelope
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&env); err != nil {
		return delegatedOAuthSessionEnvelope{}, fmt.Errorf("invalid delegated OAuth session envelope")
	}
	if dec.Decode(new(any)) != io.EOF {
		return delegatedOAuthSessionEnvelope{}, fmt.Errorf("trailing delegated OAuth session envelope")
	}
	if env.Version != "v1" || env.TenantID != tenant || env.Key != key {
		return delegatedOAuthSessionEnvelope{}, fmt.Errorf("delegated OAuth session namespace mismatch")
	}
	return env, nil
}

func (s *SecretManagerSessionStore) seal(tenant, key string, sealed []byte, deleted bool) ([]byte, error) {
	if !deleted && (len(sealed) == 0 || len(sealed) > maxDelegatedOAuthSessionBytes) {
		return nil, fmt.Errorf("bounded sealed payload is required")
	}
	return json.Marshal(delegatedOAuthSessionEnvelope{Version: "v1", TenantID: tenant, Key: key, Deleted: deleted, Sealed: sealed})
}

func (s *SecretManagerSessionStore) check(ctx context.Context, tenant, key string) error {
	if s == nil || s.Manager == nil || s.Records == nil {
		return fmt.Errorf("delegated OAuth session storage is not configured")
	}
	if !validDelegatedPrincipalPart(tenant) || !validDelegatedPrincipalPart(key) {
		return fmt.Errorf("tenant and session key are required")
	}
	return ctx.Err()
}

func (s *SecretManagerSessionStore) readRecord(ctx context.Context, tenant, key string) (sessionRecord, error) {
	stored, err := s.Records.Get(ctx, identityplex.PendingStatePlatformTenant, identityplex.KindOAuthSession, recordID(tenant, key))
	if errors.Is(err, resources.ErrNotFound) {
		return sessionRecord{}, nil
	}
	if err != nil {
		return sessionRecord{}, s.unavailable(ctx, "record", tenant, "", err)
	}
	var r sessionRecord
	if json.Unmarshal(stored.Spec, &r) != nil || r.Version != "v1" || r.TenantID != tenant || r.Generation == 0 {
		// Damaged, or written by a later release. Only a new sign-in through
		// this store replaces it. Every generation is one write, so the
		// revision is at least as high.
		logUnreadable(tenant, "", errors.New("the session record is damaged or was written by a later release"))
		return sessionRecord{Generation: stored.Revision, Ended: identityplex.OAuthReasonNoSession, AcceptAfter: s.now(), revision: stored.Revision}, nil
	}
	r.revision = stored.Revision
	if r.SecretVersion != "" && !s.Manager.OwnsVersion(r.SecretVersion) {
		// Copied from a deployment that uses another project. Keep the counters
		// so that no version is ever used twice.
		logUnreadable(tenant, secrets.SecretIDOf(r.SecretVersion), errors.New("the session record names a secret in another project"))
		return sessionRecord{Generation: r.Generation, revision: r.revision, Ended: identityplex.OAuthReasonNoSession}, nil
	}
	return r, nil
}

func (s *SecretManagerSessionStore) writeRecord(ctx context.Context, tenant, key string, r sessionRecord) (sessionRecord, error) {
	r.Version, r.TenantID = "v1", tenant
	r.Cleanup = maps.Clone(r.Cleanup)
	maps.DeleteFunc(r.Cleanup, func(v string, _ time.Time) bool { return v == r.holder() || !s.Manager.OwnsVersion(v) })
	if n := len(r.Cleanup) - maxRecordCleanup; n > 0 {
		oldest := slices.SortedFunc(maps.Keys(r.Cleanup), func(a, b string) int { return r.Cleanup[a].Compare(r.Cleanup[b]) })
		for _, v := range oldest[:n] {
			delete(r.Cleanup, v)
		}
	}
	spec, err := json.Marshal(r)
	if err != nil {
		return sessionRecord{}, fmt.Errorf("encode delegated OAuth session record")
	}
	stored, err := s.Records.Put(ctx, resources.Record{TenantID: identityplex.PendingStatePlatformTenant, Kind: identityplex.KindOAuthSession, ID: recordID(tenant, key), Spec: spec}, r.revision)
	if errors.Is(err, resources.ErrConflict) {
		return sessionRecord{}, err
	}
	if err != nil {
		return sessionRecord{}, s.unavailable(ctx, "record", tenant, "", err)
	}
	r.revision = stored.Revision
	return r, nil
}

var errNoChange = errors.New("no change")

// rotationWait covers the time from the provider's answer to the record write
// of the other replica: a secret write and a database write.
var rotationWait = retry.Policy{MaxAttempts: 13, Backoff: retry.Backoff{Base: 250 * time.Millisecond, Max: 250 * time.Millisecond, Jitter: retry.NoJitter}}

// update applies change to the current record until no other write interferes.
// change returns errNoChange to keep the record as it is.
func (s *SecretManagerSessionStore) update(ctx context.Context, tenant, key string, change func(sessionRecord) (sessionRecord, error)) (sessionRecord, error) {
	for range maxRecordAttempts {
		current, err := s.readRecord(ctx, tenant, key)
		if err != nil {
			return sessionRecord{}, err
		}
		next, err := change(current)
		if errors.Is(err, errNoChange) {
			return current, nil
		}
		if err != nil {
			return sessionRecord{}, err
		}
		next.revision = current.revision
		next, err = s.writeRecord(ctx, tenant, key, next)
		if !errors.Is(err, resources.ErrConflict) {
			return next, err
		}
	}
	return sessionRecord{}, s.unavailable(ctx, "record", tenant, "", errors.New("too many concurrent changes"))
}

func (s *SecretManagerSessionStore) allowed(storage string) bool {
	required := s.Manager.RequiredStorage()
	return required == "" || storage == required
}

func (s *SecretManagerSessionStore) usable(r sessionRecord) bool {
	return r.Ended == "" && r.SecretVersion != "" && s.allowed(r.Storage)
}

func (s *SecretManagerSessionStore) SessionVersion(ctx context.Context, tenant, key string) (string, error) {
	if err := s.check(ctx, tenant, key); err != nil {
		return "", err
	}
	r, err := s.readRecord(ctx, tenant, key)
	if err != nil || !s.usable(r) {
		return "", err
	}
	return r.version(), nil
}

func (s *SecretManagerSessionStore) PrepareRefresh(ctx context.Context, tenant, key, version string) error {
	if err := s.check(ctx, tenant, key); err != nil {
		return err
	}
	r, err := s.readRecord(ctx, tenant, key)
	if err != nil {
		return err
	}
	if r.version() != version {
		return identityplex.ErrSessionChanged
	}
	now := s.now()
	waits := len(r.due(now)) > 0 && s.uncleaned.Contains(recordID(tenant, key)) && !s.cleanAgain.AllowN(now, 1)
	if waits || s.retire(ctx, tenant, key, r) != nil {
		return &identityplex.SessionUnavailableError{Reason: identityplex.OAuthReasonCleanupPending}
	}
	return nil
}

func (s *SecretManagerSessionStore) ClaimRefresh(ctx context.Context, tenant, key, version, claim string) error {
	if err := s.check(ctx, tenant, key); err != nil {
		return err
	}
	_, err := s.update(ctx, tenant, key, func(current sessionRecord) (sessionRecord, error) {
		now := s.now()
		switch held := now.Before(current.ClaimedUntil) && current.Claim != claim; {
		case current.version() != version:
			return current, identityplex.ErrSessionChanged
		case held && current.Unstored:
			return current, identityplex.ErrNotStored
		case held:
			return current, identityplex.ErrRefreshClaimed
		}
		return current.claimed(claim, false, now), nil
	})
	return err
}

func (s *SecretManagerSessionStore) RenewClaim(ctx context.Context, tenant, key, version, claim string) error {
	if err := s.check(ctx, tenant, key); err != nil {
		return err
	}
	r, err := s.update(ctx, tenant, key, func(current sessionRecord) (sessionRecord, error) {
		if !current.needs(version) {
			return current, errNoChange
		}
		return current.claimed(claim, true, s.now()), nil
	})
	if err == nil && !r.needs(version) {
		return s.tooLate(ctx, tenant, key, r)
	}
	return err
}

// tooLate answers a refresh whose session has ended or was replaced meanwhile.
// This or an earlier attempt may have stored the result all the same.
func (s *SecretManagerSessionStore) tooLate(ctx context.Context, tenant, key string, r sessionRecord) error {
	if r.Ended != "" {
		_ = s.finish(ctx, tenant, key, r) // A 2.2.0 replica would use it.
	}
	return identityplex.ErrSessionChanged
}

func (s *SecretManagerSessionStore) ReleaseRefresh(ctx context.Context, tenant, key, claim string) error {
	if err := s.check(ctx, tenant, key); err != nil {
		return err
	}
	_, err := s.update(ctx, tenant, key, func(current sessionRecord) (sessionRecord, error) {
		if current.Claim != claim {
			return current, errNoChange
		}
		return current.unclaimed(), nil
	})
	return err
}

func (s *SecretManagerSessionStore) Get(ctx context.Context, tenant, key string) ([]byte, error) {
	sealed, _, err := s.GetSessionVersion(ctx, tenant, key)
	return sealed, err
}

func (s *SecretManagerSessionStore) GetSessionVersion(ctx context.Context, tenant, key string) ([]byte, string, error) {
	if err := s.check(ctx, tenant, key); err != nil {
		return nil, "", err
	}
	for range maxRecordAttempts {
		r, err := s.readRecord(ctx, tenant, key)
		if err != nil {
			return nil, "", err
		}
		if r.Ended == "" && r.Storage != "" && !s.allowed(r.Storage) {
			mismatchLog.Do(func() {
				s.mismatch(log.Warn(), tenant, secrets.SecretIDOf(r.SecretVersion), r.Storage).
					Msg("delegated OAuth session is stored outside the configured location or key; the user has to sign in again")
			})
			return nil, "", &identityplex.SessionEndedError{Reason: identityplex.OAuthReasonStoragePolicy}
		}
		if s.usable(r) {
			if changed, err := s.checkFirst(ctx, tenant, key, r); err != nil {
				return nil, "", err
			} else if changed {
				continue
			}
			env, _, err := s.read(ctx, tenant, key, secrets.SecretIDOf(r.SecretVersion), r.SecretVersion)
			if err == nil {
				return env.Sealed, r.version(), nil
			}
			if !errors.Is(err, errVersionGone) {
				return nil, "", err
			}
		}
		if err := s.takeOver(ctx, tenant, key, r); err != nil {
			return nil, "", err
		}
	}
	return nil, "", s.unavailable(ctx, "record", tenant, "", errors.New("too many concurrent changes"))
}

var errVersionGone = errors.New("secret version is gone")

// read returns the exact version name, or the latest one when name is empty.
func (s *SecretManagerSessionStore) read(ctx context.Context, tenant, key, id, name string) (env delegatedOAuthSessionEnvelope, exact string, err error) {
	var raw []byte
	if name == "" {
		raw, name, err = s.Manager.GetLatestVersion(ctx, id)
	} else {
		raw, err = s.Manager.GetVersion(ctx, name)
	}
	if status.Code(err) == codes.FailedPrecondition {
		// A destroyed version and an unusable KMS key give the same answer.
		v, derr := s.describe(ctx, id, name)
		switch {
		case derr != nil: // The first answer is closer to the cause.
		case v.Retired:
			return env, v.Name, errVersionGone
		case v.Name != name: // The latest alias lagged behind.
			return s.read(ctx, tenant, key, id, v.Name)
		}
	}
	switch status.Code(err) {
	case codes.OK:
		if env, err = decodeDelegatedSessionEnvelope(raw, tenant, key); err != nil {
			// Something else wrote it. Only a sign-in replaces it.
			logUnreadable(tenant, id, err)
			err = &identityplex.SessionEndedError{Reason: identityplex.OAuthReasonNoSession}
		}
		return env, name, err
	case codes.NotFound:
		return env, name, errVersionGone
	}
	return env, name, s.unavailable(ctx, "read", tenant, id, err)
}

// logUnreadable says why a session that is stored counts for nothing.
func logUnreadable(tenant, secretID string, err error) {
	storageErrorLog.Do(func() {
		log.Warn().Err(err).Str("event", "oauth_session_unreadable").Str("tenant_id", tenant).Str("secret_id", secretID).
			Msg("a stored delegated OAuth session cannot be used; the user has to sign in again")
	})
}

// describe asks why a version cannot be read, at most once in knownVersionLife
// however often the session is called: the quota for metadata is small. While it
// is used up the last answer stands.
func (s *SecretManagerSessionStore) describe(ctx context.Context, id, name string) (secrets.StoredVersion, error) {
	ask := cmp.Or(name, id)
	known, ok := s.known.Get(ask)
	now := s.now()
	if ok && now.Before(known.until) {
		return known.StoredVersion, known.err
	}
	v, err := s.Manager.DescribeVersion(ctx, id, name)
	if errors.Is(ctx.Err(), context.Canceled) {
		return v, err // The caller went away.
	}
	if err != nil && ok && known.err == nil && status.Code(err) != codes.NotFound {
		v, err = known.StoredVersion, nil
	}
	s.known.Add(ask, knownVersion{v, err, now.Add(knownVersionLife)})
	return v, err
}

// takeOver looks for a session that no record names. A 2.2.0 replica only
// appends to the secret, and a sign-in can fail after its append. It returns
// nil after it changed the record; the caller then reads the record again.
func (s *SecretManagerSessionStore) takeOver(ctx context.Context, tenant, key string, r sessionRecord) error {
	if r.Ended == identityplex.OAuthReasonSignedOut {
		// Only a sign-in through this store ends a sign-out. A 2.2.0 replica
		// can still store a grant that it was refreshing at the time.
		return r.refusal()
	}
	if r.Ended == "" && r.SecretVersion != "" && r.Storage == "" && s.Manager.RequiredStorage() != "" {
		// Recorded before a location or key was configured.
		v, err := s.Manager.DescribeVersion(ctx, secrets.SecretIDOf(r.SecretVersion), r.SecretVersion)
		if err == nil && !v.Retired {
			r.Storage = v.Storage
			_, err = s.replace(ctx, tenant, key, r)
			return err
		}
		if err != nil && status.Code(err) != codes.NotFound {
			return s.unavailable(ctx, "metadata", tenant, secrets.SecretIDOf(r.SecretVersion), err)
		}
	}
	if s.now().Before(r.SigningIn) {
		if r.Ended == "" {
			return s.changed(ctx, tenant, key, r)
		}
		return r.refusal()
	}
	id := r.secretID(tenant, key)
	env, name, err := s.read(ctx, tenant, key, id, "")
	if err != nil && !errors.Is(err, errVersionGone) {
		if r.Ended != "" {
			return r.refusal() // The recorded end stands.
		}
		return err
	}
	if sess, ok := s.unnamed(r, env, name, err); ok {
		return s.accept(ctx, tenant, key, r, name, sess)
	}
	if r.Ended != "" || !r.exists() {
		return r.refusal()
	}
	if s.now().Before(r.ClaimedUntil) {
		return s.changed(ctx, tenant, key, r)
	}
	return s.end(ctx, tenant, key, r)
}

// changed returns nil when another write has replaced r. Otherwise the version
// that r names is gone because a sign-in or a refresh is about to record the
// next one, and the user stays signed in.
func (s *SecretManagerSessionStore) changed(ctx context.Context, tenant, key string, r sessionRecord) error {
	current, err := s.readRecord(ctx, tenant, key)
	if err == nil && current.revision == r.revision {
		err = identityplex.ErrNotStored
	}
	return err
}

// checkFirst looks at the first secret of a session that has moved, once in the
// life of a replica and only when the session is older than the replica. 2.2.0
// knows no other secret, so what it did after a rollback is there. checkFirst
// reports whether it changed the record.
func (s *SecretManagerSessionStore) checkFirst(ctx context.Context, tenant, key string, r sessionRecord) (bool, error) {
	first := delegatedOAuthSecretID(tenant, key)
	if secrets.SecretIDOf(r.SecretVersion) == first || r.AcceptAfter.After(s.started) || s.looked.Contains(first) {
		return false, nil
	}
	raw, name, err := s.Manager.GetLatestVersion(ctx, first)
	switch status.Code(err) {
	case codes.OK:
	case codes.NotFound, codes.FailedPrecondition:
		// Destroyed after the move, or deleted by an administrator.
		s.looked.Add(first, struct{}{})
		return false, nil
	default:
		return false, s.unavailable(ctx, "read", tenant, first, err)
	}
	// A refresh of this release that ran while the session moved can have left
	// its result there. It is not newer than the move by more than its claim.
	moved := r
	moved.AcceptAfter = r.AcceptAfter.Add(identityplex.RefreshClaimLife)
	env, err := decodeDelegatedSessionEnvelope(raw, tenant, key)
	if sess, ok := s.unnamed(moved, env, name, err); ok {
		return true, s.accept(ctx, tenant, key, r, name, sess)
	}
	if _, listed := r.Cleanup[name]; env.Deleted && !listed {
		marker, err := s.Manager.DescribeVersion(ctx, first, name)
		if err != nil {
			return false, s.unavailable(ctx, "metadata", tenant, first, err)
		}
		if marker.Created.After(moved.AcceptAfter) {
			// It does not say whether the user signed out or the provider
			// refused the grant.
			return true, s.end(ctx, tenant, key, r)
		}
	}
	if err == nil {
		// Nobody has to ask about it again once it is destroyed.
		_ = s.cover(ctx, tenant, key, r, name)
	}
	s.looked.Add(first, struct{}{})
	return false, nil
}

// accept records sess, which it found in version name, as the session. With a
// location or key takeOver asks next where that version is stored.
func (s *SecretManagerSessionStore) accept(ctx context.Context, tenant, key string, r sessionRecord, name string, sess identityplex.OAuthSession) error {
	// After an upgrade or a rollback this happens to every session. 2.2.0 has
	// destroyed what it replaced, so one version before this one is enough.
	next := r.holding(secrets.StoredVersion{Name: name}, 1, s.now())
	next.AcceptAfter = sess.UpdatedAt
	_, err := s.replace(ctx, tenant, key, next)
	return err
}

// end records that there is no session any more.
func (s *SecretManagerSessionStore) end(ctx context.Context, tenant, key string, r sessionRecord) error {
	r, err := s.replace(ctx, tenant, key, r.ending(identityplex.OAuthReasonNoSession, s.now()))
	if err == nil {
		_ = s.retire(ctx, tenant, key, r)
	}
	return err
}

// replace writes next over the revision that it was made from. When another
// write came first it changes nothing and returns an empty record.
func (s *SecretManagerSessionStore) replace(ctx context.Context, tenant, key string, next sessionRecord) (sessionRecord, error) {
	next, err := s.writeRecord(ctx, tenant, key, next)
	if errors.Is(err, resources.ErrConflict) {
		return sessionRecord{}, nil
	}
	return next, err
}

// unnamed reports whether the latest version holds a session that is newer
// than everything r knows.
func (s *SecretManagerSessionStore) unnamed(r sessionRecord, env delegatedOAuthSessionEnvelope, name string, err error) (identityplex.OAuthSession, bool) {
	_, listed := r.Cleanup[name]
	if err != nil || env.Deleted || name == r.SecretVersion || listed {
		return identityplex.OAuthSession{}, false
	}
	sess, err := identityplex.UnmarshalSealedSession(env.Sealed)
	return sess, err == nil && sess.UpdatedAt.After(r.AcceptAfter)
}

// Put stores the session of a new sign-in. The last sign-in to commit wins.
func (s *SecretManagerSessionStore) Put(ctx context.Context, tenant, key string, value []byte) error {
	if err := s.check(ctx, tenant, key); err != nil {
		return err
	}
	payload, err := s.seal(tenant, key, value, false)
	if err != nil {
		return err
	}
	r, err := s.readRecord(ctx, tenant, key)
	if err != nil {
		return err
	}
	unrecorded := maxUnrecorded
	if !r.exists() {
		// Name a session of an earlier release, so that it is destroyed. That
		// release has destroyed the ones before.
		_ = s.takeOver(ctx, tenant, key, r)
		unrecorded = 1
	}
	r, err = s.update(ctx, tenant, key, func(current sessionRecord) (sessionRecord, error) {
		return current.signingIn(s.now()), nil
	})
	if err != nil {
		return err
	}
	id := r.secretID(tenant, key)
	v, err := s.Manager.AppendVersion(ctx, id, payload)
	var mismatch *secrets.VersionPolicyMismatchError
	if errors.As(err, &mismatch) {
		if moved := movedSecretID(tenant, key, s.Manager.RequiredStorage()); moved != id {
			id = moved
			v, err = s.Manager.AppendVersion(ctx, id, payload)
		}
	}
	if errors.As(err, &mismatch) {
		s.mismatch(log.Error(), tenant, mismatch.SecretID, mismatch.ActualSummary).
			Msg("a new delegated OAuth session cannot be stored in the configured location or key")
		return identityplex.ErrSessionStoragePolicyMismatch
	}
	if err != nil {
		return s.unavailable(ctx, "write", tenant, id, err)
	}
	// The version stays when this fails: the write may have been applied.
	r, err = s.update(ctx, tenant, key, func(current sessionRecord) (sessionRecord, error) {
		return current.holding(v, unrecorded, s.now()), nil
	})
	if err != nil {
		return err
	}
	_ = s.retire(ctx, tenant, key, r)
	return nil
}

func (s *SecretManagerSessionStore) ReplaceSession(ctx context.Context, tenant, key, version string, value []byte) (string, error) {
	if err := s.check(ctx, tenant, key); err != nil {
		return "", err
	}
	payload, err := s.seal(tenant, key, value, false)
	if err != nil {
		return "", err
	}
	r, err := s.readRecord(ctx, tenant, key)
	if err == nil && !r.needs(version) {
		return "", s.tooLate(ctx, tenant, key, r)
	}
	// The provider may have replaced the refresh token. Store the new one even
	// when the record cannot be read: the broker keeps it too, but only while
	// its process runs. takeOver finds it then.
	replaced, _, _ := strings.Cut(version, "#")
	id := secrets.SecretIDOf(replaced)
	v, err := s.Manager.AppendVersion(ctx, id, payload)
	if err != nil {
		return "", s.unavailable(ctx, "write", tenant, id, err)
	}
	r, err = s.update(ctx, tenant, key, func(current sessionRecord) (sessionRecord, error) {
		switch {
		case current.SecretVersion == v.Name:
			return current, errNoChange
		case !current.needs(version):
			return current.obsolete(s.now(), v.Name), nil // Nobody else knows v.
		case current.Unrevoked:
			return current.revoking(v.Name, s.now()), nil
		}
		return current.holding(v, maxUnrecorded, s.now()), nil
	})
	if err != nil {
		// A provider can end the whole session when it sees a used refresh token
		// again. Without the old version every replica finds the new one.
		_, _ = s.destroy(ctx, tenant, replaced)
		return "", err
	}
	if r.Ended != "" {
		return "", s.tooLate(ctx, tenant, key, r)
	}
	_ = s.retire(ctx, tenant, key, r)
	if r.SecretVersion != v.Name {
		return "", identityplex.ErrSessionChanged
	}
	return r.version(), nil
}

// EndSession records a refused grant. A provider that replaces the refresh
// token on every use refuses the second of two replicas that exchange it at
// once. Besides the cases that continues names, a 2.2.0 replica does that: it
// claims nothing. An invalid_grant therefore first gives the other replica time
// to store its result.
func (s *SecretManagerSessionStore) EndSession(ctx context.Context, tenant, key, version, reason string) error {
	if err := s.check(ctx, tenant, key); err != nil {
		return err
	}
	if reason == identityplex.OAuthReasonInvalidGrant {
		_ = retry.Do(ctx, rotationWait, func(ctx context.Context, _ int) error {
			if r, err := s.readRecord(ctx, tenant, key); err != nil || r.version() == version {
				return errNoChange
			}
			return nil
		})
	}
	r, err := s.update(ctx, tenant, key, func(current sessionRecord) (sessionRecord, error) {
		if current.version() != version {
			return current, identityplex.ErrSessionChanged
		}
		return current.ending(reason, s.now()), nil
	})
	if err != nil {
		return err
	}
	// What stays on the cleanup list blocks the next refresh.
	if errors.Is(s.finish(ctx, tenant, key, r), identityplex.ErrSessionChanged) {
		return identityplex.ErrSessionChanged
	}
	return nil
}

// Delete signs the user out and removes the grant.
func (s *SecretManagerSessionStore) Delete(ctx context.Context, tenant, key string) error {
	if err := s.check(ctx, tenant, key); err != nil {
		return err
	}
	r, err := s.update(ctx, tenant, key, func(current sessionRecord) (sessionRecord, error) {
		// Also after a refused grant: a refresh on another replica that
		// could still disprove the refusal must not commit any more.
		current = current.ending(identityplex.OAuthReasonSignedOut, s.now())
		current.SigningIn = time.Time{}
		return current, nil
	})
	if err != nil {
		return err
	}
	if err = s.finish(ctx, tenant, key, r); err == nil || errors.Is(err, identityplex.ErrSessionChanged) {
		return nil // What a new sign-in finds goes with the next refresh.
	}
	return fmt.Errorf("%w: %w", identityplex.ErrGrantNotRemoved, err)
}

// SignOut records the end first, so that a slow or failing Secret Manager
// cannot delay it.
func (s *SecretManagerSessionStore) SignOut(ctx context.Context, tenant, key string) error {
	if err := s.check(ctx, tenant, key); err != nil {
		return err
	}
	_, err := s.update(ctx, tenant, key, func(current sessionRecord) (sessionRecord, error) {
		// A sign-in since the last sign-out can have failed after it stored its
		// version.
		if current.Ended == identityplex.OAuthReasonSignedOut && current.SigningIn.IsZero() {
			return current, errNoChange
		}
		return current.signedOut(), nil
	})
	return err
}

func (s *SecretManagerSessionStore) UnrevokedGrant(ctx context.Context, tenant, key string) ([]byte, string, error) {
	if err := s.check(ctx, tenant, key); err != nil {
		return nil, "", err
	}
	r, err := s.readRecord(ctx, tenant, key)
	switch {
	case err != nil:
		return nil, "", err
	case r.Ended != identityplex.OAuthReasonSignedOut:
		return nil, "", nil
	case r.writing(s.now()):
		return nil, "", identityplex.ErrRefreshClaimed
	}
	sealed, r, err := s.findGrant(ctx, tenant, key, r)
	switch {
	case errors.Is(err, identityplex.ErrSessionChanged):
		return nil, "", nil // The user has signed in again.
	case err != nil:
		return nil, "", err
	}
	// RemoveGrant reports what fails here, after the provider has been told.
	_ = s.finish(ctx, tenant, key, r)
	return sealed, r.version(), nil
}

// findGrant returns the grant that the provider has to revoke after the sign-out
// r, or nil. The record that it returns names the version of the grant, so that
// a deletion marker cannot hide it.
func (s *SecretManagerSessionStore) findGrant(ctx context.Context, tenant, key string, r sessionRecord) ([]byte, sessionRecord, error) {
	id := r.secretID(tenant, key)
	env, name, err := s.read(ctx, tenant, key, id, r.holder())
	if errors.Is(err, errVersionGone) && r.holder() != "" {
		// A 2.2.0 replica stores a refreshed session in a new version.
		env, name, err = s.read(ctx, tenant, key, id, "")
	}
	switch {
	case env.Deleted, errors.Is(err, errVersionGone), errors.Is(err, identityplex.ErrDelegatedOAuthRequired):
		env.Sealed = nil
	case err != nil:
		return nil, r, err
	case name == r.holder():
		return env.Sealed, r, nil
	}
	r, err = s.update(ctx, tenant, key, func(current sessionRecord) (sessionRecord, error) {
		switch {
		case current.Generation != r.Generation:
			return current, identityplex.ErrSessionChanged
		case current.writing(s.now()):
			return current, identityplex.ErrRefreshClaimed
		case env.Sealed == nil:
			return current.revoked(s.now()), nil
		}
		return current.revoking(name, s.now()), nil
	})
	return env.Sealed, r, err
}

func (s *SecretManagerSessionStore) RemoveGrant(ctx context.Context, tenant, key, version string) error {
	if err := s.check(ctx, tenant, key); err != nil {
		return err
	}
	r, err := s.update(ctx, tenant, key, func(current sessionRecord) (sessionRecord, error) {
		same := current.version() == version
		switch {
		case current.Unrevoked && (!same || s.now().Before(current.ClaimedUntil)):
			return current, identityplex.ErrGrantNotRevoked // A refresh replaces it.
		case current.Unrevoked:
			return current.revoked(s.now()), nil
		case same:
			return current, errNoChange
		}
		return current, identityplex.ErrSessionChanged
	})
	if err == nil {
		err = s.finish(ctx, tenant, key, r)
	}
	if errors.Is(err, identityplex.ErrSessionChanged) {
		return nil
	}
	return err
}

// finish removes what the ended session r leaves in Secret Manager. It returns
// ErrSessionChanged when another write has replaced the end.
func (s *SecretManagerSessionStore) finish(ctx context.Context, tenant, key string, r sessionRecord) error {
	marked := s.markDeleted(ctx, tenant, key, r)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sessionCleanupTimeout)
	defer cancel()
	current, err := s.readRecord(ctx, tenant, key)
	if err == nil {
		err = s.retire(ctx, tenant, key, current)
	}
	return errors.Join(marked, err)
}

// markDeleted leaves a deletion marker as the latest version of each secret of
// the ended session r. A 2.2.0 replica reads nothing else, and a call after the
// end then costs one request. A version that no record names can belong to a
// write in progress, so only a sign-out covers it, and not during such a write.
func (s *SecretManagerSessionStore) markDeleted(ctx context.Context, tenant, key string, r sessionRecord) error {
	everything := r.Ended == identityplex.OAuthReasonSignedOut
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*sessionCleanupTimeout)
	defer cancel()
	marker, err := s.seal(tenant, key, nil, true)
	if err != nil {
		return err
	}
	for _, id := range slices.Compact([]string{delegatedOAuthSecretID(tenant, key), r.secretID(tenant, key)}) {
		env, name, err := s.read(ctx, tenant, key, id, "")
		if errors.Is(err, errVersionGone) || (err == nil && env.Deleted) {
			if everything && id == secrets.SecretIDOf(r.SecretVersion) {
				// Sign-ins that failed can have left versions before it.
				if err := s.cover(ctx, tenant, key, r, secrets.VersionsBetween(r.SecretVersion, name, maxUnrecorded)...); err != nil {
					return err
				}
			}
			continue
		}
		// One that cannot be decoded goes as well.
		if err != nil && !(everything && errors.Is(err, identityplex.ErrDelegatedOAuthRequired)) {
			return err
		}
		if _, listed := r.Cleanup[name]; !everything && !listed {
			if _, newer := s.unnamed(r, env, name, nil); newer {
				return identityplex.ErrSessionChanged // takeOver accepts it.
			}
			continue
		}
		obsolete := []string{name}
		if everything {
			obsolete = append(obsolete, secrets.VersionsBetween(r.SecretVersion, name, maxUnrecorded)...)
		}
		if err := s.cover(ctx, tenant, key, r, obsolete...); err != nil {
			return err
		}
		v, err := s.Manager.AppendVersion(ctx, id, marker)
		var mismatch *secrets.VersionPolicyMismatchError
		if errors.As(err, &mismatch) {
			continue
		}
		if err != nil {
			return s.unavailable(ctx, "write", tenant, id, err)
		}
		if everything {
			if err := s.cover(ctx, tenant, key, r, secrets.VersionsBetween(name, v.Name, maxUnrecorded)...); err != nil {
				return err
			}
		}
	}
	return nil
}

// cover lists versions for cleanup, except the one that the record names, unless
// the session has changed since r or a write is about to change it.
func (s *SecretManagerSessionStore) cover(ctx context.Context, tenant, key string, r sessionRecord, versions ...string) error {
	_, err := s.update(ctx, tenant, key, func(current sessionRecord) (sessionRecord, error) {
		unknown := func(v string) bool {
			_, listed := current.Cleanup[v]
			return !listed && v != current.holder()
		}
		switch {
		case current.Generation != r.Generation:
			return current, identityplex.ErrSessionChanged
		case !slices.ContainsFunc(versions, unknown):
			return current, errNoChange
		case current.writing(s.now()):
			return current, identityplex.ErrSessionChanged
		}
		return current.obsolete(s.now(), versions...), nil
	})
	return err
}

// retire destroys the listed versions that are due and takes them off the list.
// One that cannot be destroyed stays there.
func (s *SecretManagerSessionStore) retire(ctx context.Context, tenant, key string, r sessionRecord) error {
	gone, err := s.destroy(ctx, tenant, r.due(s.now())...)
	if err != nil {
		s.uncleaned.Add(recordID(tenant, key), struct{}{})
	}
	if len(gone) == 0 {
		return err
	}
	if err == nil {
		s.uncleaned.Purge()
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sessionCleanupTimeout)
	defer cancel()
	// The requests may have used up the time of the caller. When this fails all
	// the same, the next attempt finds the versions destroyed.
	_, _ = s.update(ctx, tenant, key, func(current sessionRecord) (sessionRecord, error) {
		listed := len(current.Cleanup)
		for _, v := range gone {
			delete(current.Cleanup, v)
		}
		if len(current.Cleanup) == listed {
			return current, errNoChange
		}
		return current, nil
	})
	return err
}

// destroy returns the versions that are gone.
func (s *SecretManagerSessionStore) destroy(ctx context.Context, tenant string, versions ...string) (gone []string, err error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sessionCleanupTimeout)
	defer cancel()
	for _, v := range versions {
		failure := s.Manager.DestroyVersion(ctx, v)
		if failure == nil {
			gone = append(gone, v)
			continue
		}
		err = storageFailure("destroy", failure)
		telemetry.Metrics().RecordOAuthSessionStorageError(ctx, "destroy", storageReason(failure))
		log.Error().Str("event", "oauth_session_cleanup_failed").Str("tenant_id", tenant).Str("secret_id", secrets.SecretIDOf(v)).
			Str("grpc_code", status.Code(failure).String()).Msg("an obsolete delegated OAuth session version could not be destroyed")
	}
	return gone, err
}

// mismatch names the two settings that an administrator has to compare.
func (s *SecretManagerSessionStore) mismatch(event *zerolog.Event, tenant, secretID, storage string) *zerolog.Event {
	return event.Str("event", "oauth_session_policy_mismatch").Str("tenant_id", tenant).Str("secret_id", secretID).
		Str("expected_storage", s.Manager.RequiredStorage()).Str("actual_storage", storage)
}

func storageReason(err error) string {
	if status.Code(err) == codes.ResourceExhausted {
		return identityplex.OAuthReasonStorageRateLimited
	}
	return identityplex.OAuthReasonStorageUnavailable
}

// storageFailure says what failed. The text of err may hold more than a log
// should show.
func storageFailure(phase string, err error) error {
	return &identityplex.SessionUnavailableError{Reason: storageReason(err), Err: fmt.Errorf("%s: %s", phase, status.Code(err))}
}

// These keep an outage, or a changed storage setting, from filling the log.
// The metric counts every storage error, the usage records every refusal.
var (
	refreshErrorLog = rate.Sometimes{First: 5, Interval: 10 * time.Second}
	storageErrorLog = &rate.Sometimes{First: 5, Interval: 10 * time.Second}
	mismatchLog     = rate.Sometimes{First: 5, Interval: 10 * time.Second}
)

func (s *SecretManagerSessionStore) unavailable(ctx context.Context, phase, tenant, secretID string, err error) error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return ctx.Err() // The caller went away. That says nothing about storage.
	}
	reason := storageReason(err)
	telemetry.Metrics().RecordOAuthSessionStorageError(ctx, phase, reason)
	storageErrorLog.Do(func() {
		event := log.Warn().Str("event", "oauth_session_storage_error").Str("phase", phase).Str("reason", reason).Str("tenant_id", tenant)
		if secretID == "" {
			event = event.Err(err) // from the resource store
		} else {
			event = event.Str("secret_id", secretID).Str("grpc_code", status.Code(err).String())
		}
		event.Msg("delegated OAuth session storage failed; the session is kept")
	})
	return storageFailure(phase, err)
}
