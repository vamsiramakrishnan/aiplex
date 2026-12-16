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

var (
	sessionID         = regexp.MustCompile("^" + SessionPrefix + "[0-9a-f]{64}$")
	errSessionHistory = errors.New("could not verify delegated session history")
)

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
		return errSessionHistory
	}
	prev, err := PreviousVersion(id, committed)
	if err != nil || prev == "" {
		return err
	}
	old, err := m.client.GetSecretVersion(ctx, &pb.GetSecretVersionRequest{Name: prev})
	if err != nil || !m.matchesVersion(prev, old) {
		return errSessionHistory
	}
	if retired(old) {
		return nil
	}
	// Only the repair path needs this extra read. Check that the successor
	// still exists after observing the predecessor, then fence the mutation.
	head, err := m.client.GetSecretVersion(ctx, &pb.GetSecretVersionRequest{Name: committed})
	if err != nil || !m.matchesVersion(committed, head) || !superseded(old, head) {
		return errSessionHistory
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
		return nil, errSessionHistory
	}
	v, err := m.client.DestroySecretVersion(ctx, &pb.DestroySecretVersionRequest{Name: name, Etag: etag})
	if err != nil || !m.matchesVersion(name, v) || !retired(v) {
		// A lost reply or concurrent cleanup is resolved from metadata on
		// the next pass. Never retry an unconditional destroy here.
		return nil, errSessionHistory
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
}

// ReconcileSessions inventories the reserved namespace using the operator's
// metadata permissions. Zero is a read-only audit. Bound attempts, including
// ambiguous writes, and share a conservative request budget across all pages.
func (m *Manager) ReconcileSessions(ctx context.Context, maxDestroy int) (SessionReport, error) {
	return m.reconcile(ctx, maxDestroy, rate.NewLimiter(4, 1))
}

func (m *Manager) reconcile(ctx context.Context, maxDestroy int, limit *rate.Limiter) (SessionReport, error) {
	var report SessionReport
	if m == nil || m.client == nil || m.projectID == "" || maxDestroy < 0 || maxDestroy > 10000 {
		return report, errSessionHistory
	}
	scan := sessionScan{SessionReport: &report, limit: limit, apply: maxDestroy > 0, remaining: maxDestroy, cutoff: time.Now().Add(-time.Hour)}
	it := m.client.ListSecrets(ctx, &pb.ListSecretsRequest{
		Parent: "projects/" + m.projectID, Filter: "name:" + SessionPrefix, PageSize: 100,
	})
	seen := make(map[string]struct{})
	for {
		if it.PageInfo().Remaining() == 0 {
			if it.Response != nil && it.PageInfo().Token == "" {
				break
			}
			if err := limit.Wait(ctx); err != nil {
				return report, err
			}
		}
		secret, err := it.Next()
		if err == iterator.Done {
			break
		}
		if err != nil {
			return report, errSessionHistory
		}
		// Google's name filter is substring-based. Revalidate the full ID
		// and use the configured project, never the listing as a target.
		parts := strings.Split(secret.GetName(), "/")
		if len(parts) != 4 || parts[0] != "projects" || parts[2] != "secrets" {
			return report, errSessionHistory
		}
		id := parts[3]
		if !sessionID.MatchString(id) {
			continue
		}
		if !m.matchesProject(parts[1]) || !secret.GetCreateTime().IsValid() {
			return report, errSessionHistory
		}
		// Concurrent changes can repeat an entry at a page boundary. Never
		// issue two mutations for an uncertain response in a single pass.
		if _, duplicate := seen[id]; duplicate {
			return report, errSessionHistory
		}
		seen[id] = struct{}{}
		report.Sessions++
		if err := scan.session(ctx, m, id, secret.CreateTime.AsTime()); err != nil {
			report.Failed++
			if ctx.Err() != nil {
				return report, ctx.Err()
			}
		}
	}
	report.Complete = report.Failed == 0
	if !report.Complete {
		return report, errSessionHistory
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
	for {
		if it.PageInfo().Remaining() == 0 {
			if it.Response != nil && it.PageInfo().Token == "" {
				break
			}
			if err := s.limit.Wait(ctx); err != nil {
				return err
			}
		}
		version, err := it.Next()
		if err == iterator.Done {
			break
		}
		if err != nil {
			return errSessionHistory
		}
		name, err := m.returnedVersion(id, version.GetName())
		if err != nil {
			return errSessionHistory
		}
		if err := h.observe(ctx, m, s, name, version, created); err != nil {
			return err
		}
	}
	if h.head == nil {
		return errSessionHistory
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
	if err != nil || !m.matchesVersion(h.headName, live) || live.GetState() != pb.SecretVersion_ENABLED ||
		live.GetEtag() != h.head.Etag || live.ScheduledDestroyTime != nil || !live.GetCreateTime().IsValid() ||
		!live.CreateTime.AsTime().Equal(h.head.CreateTime.AsTime()) {
		return errSessionHistory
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
	_, _, number, _ := splitVersion(name) // validated by returnedVersion
	if (h.previous != 0 && number >= h.previous) || !v.GetCreateTime().IsValid() || v.CreateTime.AsTime().Before(created) {
		return errSessionHistory
	}
	gap := h.previous > number+1
	h.previous = number
	if v.State == pb.SecretVersion_DESTROYED {
		return nil
	}
	if v.State != pb.SecretVersion_ENABLED && v.State != pb.SecretVersion_DISABLED {
		return errSessionHistory
	}
	s.Active++
	if pending(v) {
		s.Pending++
		if v.ScheduledDestroyTime.AsTime().Before(s.cutoff) {
			return errSessionHistory
		}
	}
	// Use the next visible successor's age for grace. The old version
	// could be months old and still have been displaced only seconds ago.
	displaced := h.newer
	h.newer = v.CreateTime.AsTime()
	if h.head == nil {
		if v.State != pb.SecretVersion_ENABLED || v.ScheduledDestroyTime != nil || v.Etag == "" {
			return errSessionHistory
		}
		h.head, h.headName = v, name
		return nil
	}
	if !h.newer.Before(displaced) {
		return errSessionHistory
	}
	if pending(v) {
		return nil
	}
	if !superseded(v, h.head) {
		return errSessionHistory
	}
	if gap && displaced.After(s.cutoff) && h.newer.Before(s.cutoff) {
		// A frequently refreshed slot may never have an hour-old head.
		// Check the missing successor, including destroyed versions, so
		// frequent activity cannot indefinitely hide historical debt.
		if err := s.limit.Wait(ctx); err != nil {
			return err
		}
		project, id, _, _ := splitVersion(name)
		next := fmt.Sprintf("projects/%s/secrets/%s/versions/%d", project, id, number+1)
		proof, err := m.client.GetSecretVersion(ctx, &pb.GetSecretVersionRequest{Name: next})
		if err != nil || !m.matchesVersion(next, proof) || !proof.GetCreateTime().IsValid() ||
			!proof.CreateTime.AsTime().After(h.newer) || !proof.CreateTime.AsTime().Before(displaced) {
			return errSessionHistory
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
