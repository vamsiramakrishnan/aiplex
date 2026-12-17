package secrets

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	pb "cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"golang.org/x/time/rate"
	"google.golang.org/api/iterator"
)

// This namespace is exclusively for the delegated session store. Tool
// sessions, client registrations and operator-managed secrets have different
// ownership and retention rules.
const SessionPrefix = IDPrefix + "oauth-session-"

var sessionID = regexp.MustCompile("^" + SessionPrefix + "[0-9a-f]{64}$")

// DefaultSessionGrace is the default destroy grace. Reconciliation retires a
// displaced version only after its successor is at least this old, and treats
// a scheduled destruction overdue by more than this as an ambiguous history.
const DefaultSessionGrace = time.Hour

// SessionClock sets the time source and destroy grace used by session
// reconciliation and tool session expiry.
type SessionClock struct {
	// Now returns the current time. Nil means time.Now.
	Now func() time.Time
	// Grace is the destroy grace. Zero means DefaultSessionGrace.
	Grace time.Duration
}

// WithSessionClock returns a view that uses c. The original manager owns the
// shared client and remains unchanged.
func (m *Manager) WithSessionClock(c SessionClock) (*Manager, error) {
	if m == nil || c.Grace < 0 {
		return nil, fmt.Errorf("session clock requires a manager and a non-negative grace")
	}
	view := *m
	view.clock = c
	return &view, nil
}

func (m *Manager) now() time.Time {
	if m.clock.Now != nil {
		return m.clock.Now()
	}
	return time.Now()
}

func (m *Manager) grace() time.Duration {
	if m.clock.Grace > 0 {
		return m.clock.Grace
	}
	return DefaultSessionGrace
}

func pending(v *pb.SecretVersion) bool {
	return v.GetState() == pb.SecretVersion_DISABLED && v.GetScheduledDestroyTime().IsValid()
}

func retired(v *pb.SecretVersion) bool {
	return v.GetState() == pb.SecretVersion_DESTROYED || pending(v)
}

func (m *Manager) matchesVersion(expected string, v *pb.SecretVersion) bool {
	_, id, _, ok := splitVersion(expected)
	got, err := m.returnedVersion(id, v.GetName())
	return ok && err == nil && got == expected
}

// EnsurePredecessorRetired is a precondition of exchanging an expiring grant.
// A crash after commit, including a lost append reply, needs no local journal:
// the successor itself records the cleanup obligation. No list permission or
// additional request on ordinary, unexpired access is required.
func (m *Manager) EnsurePredecessorRetired(ctx context.Context, id, committed string) error {
	if m == nil || m.client == nil || !sessionID.MatchString(id) || !m.exactSecretVersion(committed) {
		return sessionError(SessionInvalidRequest)
	}
	prev, err := PreviousVersion(id, committed)
	if err != nil {
		return sessionError(SessionInvalidRequest)
	}
	if prev == "" {
		return nil
	}
	old, err := m.client.GetSecretVersion(ctx, &pb.GetSecretVersionRequest{Name: prev})
	if err != nil {
		return sessionRPCError(SessionReadFailed, err)
	}
	if !m.matchesVersion(prev, old) {
		return sessionError(SessionUnexpectedName)
	}
	if retired(old) {
		return nil
	}
	// Only the repair path needs this extra read. Check that the successor
	// still exists after observing the predecessor, then fence the mutation.
	head, err := m.client.GetSecretVersion(ctx, &pb.GetSecretVersionRequest{Name: committed})
	if err != nil {
		return sessionRPCError(SessionReadFailed, err)
	}
	if !m.matchesVersion(committed, head) {
		return sessionError(SessionUnexpectedName)
	}
	if !superseded(old, head) {
		return sessionError(SessionAmbiguousHistory)
	}
	_, err = m.retireObserved(ctx, prev, old.Etag)
	return err
}

func superseded(old, head *pb.SecretVersion) bool {
	return head.GetState() == pb.SecretVersion_ENABLED && head.GetScheduledDestroyTime() == nil &&
		(old.GetState() == pb.SecretVersion_ENABLED || old.GetState() == pb.SecretVersion_DISABLED) &&
		old.GetScheduledDestroyTime() == nil && old.GetEtag() != "" &&
		old.GetCreateTime().IsValid() && head.GetCreateTime().IsValid() &&
		old.CreateTime.AsTime().Before(head.CreateTime.AsTime())
}

func (m *Manager) retireObserved(ctx context.Context, name, etag string) (*pb.SecretVersion, error) {
	if etag == "" || !m.exactSecretVersion(name) {
		return nil, sessionError(SessionInvalidRequest)
	}
	// A lost reply or concurrent cleanup is resolved from metadata on the
	// next pass. Never retry an unconditional destroy here.
	v, err := m.client.DestroySecretVersion(ctx, &pb.DestroySecretVersionRequest{Name: name, Etag: etag})
	if err != nil {
		return nil, sessionRPCError(SessionDestroyFailed, err)
	}
	if !m.matchesVersion(name, v) || !retired(v) {
		return nil, sessionError(SessionDestroyFailed)
	}
	return v, nil
}

// SessionReport contains only aggregate counts. Active includes Pending.
// Counts describe the inventory before any retirement requests. Eligible
// includes candidates beyond the write cap. Scheduled is newly delayed work.
type SessionReport struct {
	Sessions  int  `json:"sessions" yaml:"sessions"`
	Active    int  `json:"active" yaml:"active"`
	Pending   int  `json:"pending" yaml:"pending"`
	Eligible  int  `json:"eligible" yaml:"eligible"`
	Destroyed int  `json:"destroyed" yaml:"destroyed"`
	Scheduled int  `json:"scheduled" yaml:"scheduled"`
	Skipped   int  `json:"skipped" yaml:"skipped"`
	Failed    int  `json:"failed" yaml:"failed"`
	Complete  bool `json:"complete" yaml:"complete"`
	// Failures breaks Failed down by SessionErrorKind.
	Failures SessionFailures `json:"failures" yaml:"failures"`
}

// sessionRequestRate paces every page fetch, check and write in one pass.
// The rate was chosen without a recorded measurement against Secret Manager
// quotas or latency.
const sessionRequestRate = 4

// ReconcileSessions inventories the reserved namespace using the operator's
// metadata permissions. Zero is a read-only audit. Bound attempts, including
// ambiguous writes, and share a conservative request budget across all pages.
// Errors are *SessionError values, or the error of the context or of the
// request budget waiting on it.
func (m *Manager) ReconcileSessions(ctx context.Context, maxDestroy int) (SessionReport, error) {
	return m.reconcile(ctx, maxDestroy, rate.NewLimiter(sessionRequestRate, 1))
}

// pager is the part of a generated Secret Manager iterator that paged uses.
type pager[T any] interface {
	PageInfo() *iterator.PageInfo
	Next() (T, error)
}

// paged visits every item of it. Before any request for a page, including the
// first, it waits on limit, so all pages share one request budget. fetched
// reports whether a response has arrived: generated iterators expose that only
// as their Response field. A page with no token after a response ends the
// listing without another request. A failed request becomes a
// SessionListFailed error; errors from limit and visit are returned as is.
func paged[T any](ctx context.Context, it pager[T], fetched func() bool, limit *rate.Limiter, visit func(T) error) error {
	for {
		if it.PageInfo().Remaining() == 0 {
			if fetched() && it.PageInfo().Token == "" {
				return nil
			}
			if err := limit.Wait(ctx); err != nil {
				return err
			}
		}
		item, err := it.Next()
		if errors.Is(err, iterator.Done) {
			return nil
		}
		if err != nil {
			return sessionRPCError(SessionListFailed, err)
		}
		if err := visit(item); err != nil {
			return err
		}
	}
}

func (m *Manager) reconcile(ctx context.Context, maxDestroy int, limit *rate.Limiter) (SessionReport, error) {
	var report SessionReport
	if m == nil || m.client == nil || m.projectID == "" || maxDestroy < 0 || maxDestroy > 10000 {
		return report, sessionError(SessionInvalidRequest)
	}
	scan := sessionScan{SessionReport: &report, limit: limit, apply: maxDestroy > 0, remaining: maxDestroy, cutoff: m.now().Add(-m.grace())}
	it := m.client.ListSecrets(ctx, &pb.ListSecretsRequest{
		Parent: "projects/" + m.projectID, Filter: "name:" + SessionPrefix, PageSize: 100,
	})
	seen := make(map[string]struct{})
	err := paged(ctx, it, func() bool { return it.Response != nil }, limit, func(secret *pb.Secret) error {
		// Google's name filter is substring-based. Revalidate the full ID
		// and use the configured project, never the listing as a target.
		parts := strings.Split(secret.GetName(), "/")
		if len(parts) != 4 || parts[0] != "projects" || parts[2] != "secrets" {
			return sessionError(SessionUnexpectedName)
		}
		id := parts[3]
		if !sessionID.MatchString(id) {
			return nil
		}
		if !m.matchesProject(parts[1]) {
			return sessionError(SessionUnexpectedName)
		}
		if !secret.GetCreateTime().IsValid() {
			return sessionError(SessionAmbiguousHistory)
		}
		// Concurrent changes can repeat an entry at a page boundary. Never
		// issue two mutations for an uncertain response in a single pass.
		if _, duplicate := seen[id]; duplicate {
			return sessionError(SessionAmbiguousHistory)
		}
		seen[id] = struct{}{}
		report.Sessions++
		if err := scan.session(ctx, m, id, secret.CreateTime.AsTime()); err != nil {
			report.Failed++
			report.Failures.add(err)
			if ctx.Err() != nil {
				return ctx.Err()
			}
		}
		return nil
	})
	if err != nil {
		return report, err
	}
	report.Complete = report.Failed == 0
	if !report.Complete {
		return report, sessionError(SessionIncomplete)
	}
	return report, nil
}

type retirement struct{ name, etag string }

type sessionScan struct {
	*SessionReport
	limit     *rate.Limiter
	apply     bool
	remaining int
	cutoff    time.Time
}

// List results are eventually consistent. Finish validating a secret's
// history before mutating it. Retain at most the remaining write budget.
func (s *sessionScan) session(ctx context.Context, m *Manager, id string, created time.Time) error {
	parent := fmt.Sprintf("projects/%s/secrets/%s", m.projectID, id)
	it := m.client.ListSecretVersions(ctx, &pb.ListSecretVersionsRequest{
		Parent: parent, Filter: "state:(ENABLED OR DISABLED)", PageSize: 100,
	})
	var h sessionHistory
	err := paged(ctx, it, func() bool { return it.Response != nil }, s.limit, func(version *pb.SecretVersion) error {
		name, err := m.returnedVersion(id, version.GetName())
		if err != nil {
			return sessionError(SessionUnexpectedName)
		}
		return h.observe(ctx, m, s, name, version, created)
	})
	if err != nil {
		return err
	}
	if h.head == nil {
		return sessionError(SessionAmbiguousHistory)
	}
	if h.eligible == 0 {
		return nil
	}
	// latest can veto a stale or ambiguous listing. It never chooses a
	// deletion target. A newer append can only make a candidate older.
	if err := s.limit.Wait(ctx); err != nil {
		return err
	}
	live, err := m.client.GetSecretVersion(ctx, &pb.GetSecretVersionRequest{Name: parent + "/versions/latest"})
	if err != nil {
		return sessionRPCError(SessionReadFailed, err)
	}
	// latest resolving to another version is a changed head, not a
	// malformed reply: the version number is all that differs.
	if !m.matchesVersion(h.headName, live) || live.GetState() != pb.SecretVersion_ENABLED ||
		live.GetEtag() != h.head.Etag || live.ScheduledDestroyTime != nil || !live.GetCreateTime().IsValid() ||
		!live.CreateTime.AsTime().Equal(h.head.CreateTime.AsTime()) {
		return sessionError(SessionAmbiguousHistory)
	}
	s.Eligible += h.eligible
	if s.apply {
		s.Skipped += h.eligible - len(h.candidates)
	}
	for _, c := range h.candidates {
		if err := s.limit.Wait(ctx); err != nil {
			return err
		}
		s.remaining--
		result, err := m.retireObserved(ctx, c.name, c.etag)
		if err != nil {
			return err
		}
		if pending(result) {
			s.Scheduled++
		} else {
			s.Destroyed++
		}
	}
	return nil
}

type sessionHistory struct {
	head       *pb.SecretVersion
	headName   string
	previous   uint64
	newer      time.Time
	candidates []retirement
	eligible   int
}

func (h *sessionHistory) observe(ctx context.Context, m *Manager, s *sessionScan, name string, v *pb.SecretVersion, created time.Time) error {
	// returnedVersion produced name, so this holds unless that invariant
	// breaks. Never act on a zero version number.
	project, secret, number, ok := splitVersion(name)
	if !ok {
		return sessionError(SessionUnexpectedName)
	}
	if (h.previous != 0 && number >= h.previous) || !v.GetCreateTime().IsValid() || v.CreateTime.AsTime().Before(created) {
		return sessionError(SessionAmbiguousHistory)
	}
	gap := h.previous > number+1
	h.previous = number
	if v.State == pb.SecretVersion_DESTROYED {
		return nil
	}
	if v.State != pb.SecretVersion_ENABLED && v.State != pb.SecretVersion_DISABLED {
		return sessionError(SessionAmbiguousHistory)
	}
	s.Active++
	if pending(v) {
		s.Pending++
		if v.ScheduledDestroyTime.AsTime().Before(s.cutoff) {
			return sessionError(SessionAmbiguousHistory)
		}
	}
	// Use the next visible successor's age for grace. The old version
	// could be months old and still have been displaced only seconds ago.
	displaced := h.newer
	h.newer = v.CreateTime.AsTime()
	if h.head == nil {
		if v.State != pb.SecretVersion_ENABLED || v.ScheduledDestroyTime != nil || v.Etag == "" {
			return sessionError(SessionAmbiguousHistory)
		}
		h.head, h.headName = v, name
		return nil
	}
	if !h.newer.Before(displaced) {
		return sessionError(SessionAmbiguousHistory)
	}
	if pending(v) {
		return nil
	}
	if !superseded(v, h.head) {
		return sessionError(SessionAmbiguousHistory)
	}
	if gap && displaced.After(s.cutoff) && h.newer.Before(s.cutoff) {
		// A frequently refreshed slot may never have an hour-old head.
		// Check the missing successor, including destroyed versions, so
		// frequent activity cannot indefinitely hide historical debt.
		if err := s.limit.Wait(ctx); err != nil {
			return err
		}
		next := fmt.Sprintf("projects/%s/secrets/%s/versions/%d", project, secret, number+1)
		proof, err := m.client.GetSecretVersion(ctx, &pb.GetSecretVersionRequest{Name: next})
		if err != nil {
			return sessionRPCError(SessionReadFailed, err)
		}
		if !m.matchesVersion(next, proof) {
			return sessionError(SessionUnexpectedName)
		}
		if !proof.GetCreateTime().IsValid() ||
			!proof.CreateTime.AsTime().After(h.newer) || !proof.CreateTime.AsTime().Before(displaced) {
			return sessionError(SessionAmbiguousHistory)
		}
		displaced = proof.CreateTime.AsTime()
	}
	if displaced.After(s.cutoff) {
		s.Skipped++
		return nil
	}
	h.eligible++
	if len(h.candidates) < s.remaining {
		h.candidates = append(h.candidates, retirement{name, v.Etag})
	}
	return nil
}
