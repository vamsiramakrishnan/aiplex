package sandboxplex

import (
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// Bound sums even if the full active set is loaded from storage.
	maxUnits    int64 = 1 << 40
	maxLifetime int64 = 7 * 24 * 60 * 60
)

var (
	name     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@-]{0,127}$`)
	provider = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	digest   = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
	leaseKey = regexp.MustCompile(`^sbx-[a-f0-9]{64}$`)
)

func seconds(n int64) time.Duration { return time.Duration(n) * time.Second }
func validID(id string) bool        { return leaseKey.MatchString(id) }
func validActor(actor string) bool {
	return len(actor) > 0 && len(actor) <= 256 && utf8.ValidString(actor) &&
		strings.TrimSpace(actor) == actor && !strings.ContainsFunc(actor, unicode.IsControl)
}
func validUnits(v int64) bool    { return v > 0 && v <= maxUnits }
func optionalUnits(v int64) bool { return v == 0 || validUnits(v) }
func validLifetime(v int64) bool { return v > 0 && v <= maxLifetime }

func validList(items []string, pattern *regexp.Regexp) bool {
	if len(items) > 128 {
		return false
	}
	for _, x := range items {
		if !pattern.MatchString(x) {
			return false
		}
	}
	return true
}

func validPolicy(p Policy) bool {
	return p.MaxConcurrent > 0 && p.MaxConcurrent <= maxConcurrent &&
		p.MaxPerActor >= 0 && p.MaxPerActor <= p.MaxConcurrent &&
		validUnits(p.MaxCPUMillis) && validUnits(p.MaxMemoryMiB) && optionalUnits(p.MaxStorageMiB) &&
		validLifetime(p.MaxLifetimeSeconds) &&
		len(p.Providers) > 0 && validList(p.Providers, provider) &&
		validList(p.ImageDigests, digest) && validList(p.EgressDigests, digest)
}

func validRequest(action string, r Request) bool {
	if action == "reserve" || action == "admit" {
		return name.MatchString(r.AttemptID) && ((r.ParentID == "" && r.ParentGeneration == 0) || validID(r.ParentID)) &&
			provider.MatchString(r.Provider) && digest.MatchString(r.ImageDigest) && digest.MatchString(r.EgressDigest) &&
			validLifetime(r.LifetimeSeconds) && validUnits(r.CPUMillis) && validUnits(r.MemoryMiB) && optionalUnits(r.StorageMiB) &&
			r.ID == "" && r.Generation == 0 && r.RuntimeID == "" && r.Receipt == nil
	}
	if !validID(r.ID) || r.Generation == 0 {
		return false
	}
	want := Request{ID: r.ID, Generation: r.Generation}
	switch action {
	case "activate":
		if !name.MatchString(r.RuntimeID) {
			return false
		}
		want.RuntimeID = r.RuntimeID
	case "renew":
		if !validLifetime(r.LifetimeSeconds) {
			return false
		}
		want.LifetimeSeconds = r.LifetimeSeconds
	case "cancel":
	case "settle", "reconcile":
		if !validReceipt(r.Receipt) {
			return false
		}
		want.Receipt = r.Receipt
	default:
		return false
	}
	return r == want
}

func validReceipt(r *Receipt) bool {
	if r == nil || !name.MatchString(r.ID) || (r.RuntimeID != "" && !name.MatchString(r.RuntimeID)) ||
		(r.CPUMillisSeconds != nil && *r.CPUMillisSeconds < 0) ||
		(r.StorageBytesSeconds != nil && *r.StorageBytesSeconds < 0) {
		return false
	}
	switch r.Outcome {
	case "destroyed":
		return r.RuntimeID != ""
	case "not_started":
		return r.RuntimeID == "" && r.CPUMillisSeconds == nil && r.StorageBytesSeconds == nil
	case "unknown":
		return true
	}
	return false
}

func validLease(tenant, id string, l Lease) bool {
	if id != l.ID || id != leaseID(tenant, l.Actor, l.AttemptID) || l.Generation == 0 || l.PolicyRevision == 0 ||
		!validActor(l.Actor) || !validRequest("reserve", original(l)) || l.ReservedAt.IsZero() ||
		!l.ExpiresAt.After(l.ReservedAt) || l.ExpiresAt.After(l.ReservedAt.Add(seconds(maxLifetime))) {
		return false
	}
	switch l.State {
	case "reserved":
		return l.RuntimeID == "" && l.Receipt == nil
	case "active":
		return name.MatchString(l.RuntimeID) && l.ActivatedAt != nil && l.Receipt == nil
	case "canceling":
		return l.Receipt == nil
	case "unknown":
		return validReceipt(l.Receipt) && l.Receipt.Outcome == "unknown"
	case "settled":
		return validReceipt(l.Receipt) && l.Receipt.Outcome != "unknown" && l.SettledAt != nil
	}
	return false
}

type capacity struct {
	cpu, memory, storage int64
}

func (c *capacity) add(l Lease) {
	c.cpu += l.CPUMillis
	c.memory += l.MemoryMiB
	c.storage += l.StorageMiB
}

func (c capacity) fits(cpu, memory, storage int64) bool {
	return c.cpu <= cpu && c.memory <= memory && c.storage <= storage
}

func (p pool) delegated(l Lease, children capacity, now time.Time) bool {
	parent, ok := p.Holds[l.ParentID]
	return ok && parent.Actor == l.Actor && parent.State == "active" && now.Before(parent.ExpiresAt) &&
		(l.ParentGeneration == 0 || l.ParentGeneration == parent.Generation) &&
		parent.ImageDigest == l.ImageDigest && parent.Provider == l.Provider && parent.EgressDigest == l.EgressDigest &&
		!l.ExpiresAt.After(parent.ExpiresAt) &&
		children.fits(parent.CPUMillis, parent.MemoryMiB, parent.StorageMiB)
}

// allow evaluates the same conditions for preview, reservation, activation and
// renewal. Never release a slot purely because the deadline has passed.
func (p pool) allow(l Lease, now time.Time) error {
	q := p.Policy
	if (q.MaxStorageMiB == 0) != (l.StorageMiB == 0) || !slices.Contains(q.Providers, l.Provider) ||
		(len(q.ImageDigests) > 0 && !slices.Contains(q.ImageDigests, l.ImageDigest)) ||
		(len(q.EgressDigests) > 0 && !slices.Contains(q.EgressDigests, l.EgressDigest)) ||
		l.ExpiresAt.After(l.ReservedAt.Add(seconds(q.MaxLifetimeSeconds))) {
		return ErrDenied
	}
	var slots, actorSlots int64 = 1, 1
	var total capacity
	total.add(l)
	children := total
	for id, held := range p.Holds {
		if id == l.ID {
			continue
		}
		// When switching policy modes, drain outstanding reservations first.
		// A legacy reservation has unknown storage and cannot count as zero.
		if (held.StorageMiB == 0) != (q.MaxStorageMiB == 0) {
			return ErrExhausted
		}
		slots++
		total.add(held)
		if held.Actor == l.Actor {
			actorSlots++
		}
		if l.ParentID != "" && held.ParentID == l.ParentID {
			children.add(held)
		}
	}
	if l.ParentID != "" && !p.delegated(l, children, now) {
		return ErrDenied
	}
	if slots > q.MaxConcurrent || !total.fits(q.MaxCPUMillis, q.MaxMemoryMiB, q.MaxStorageMiB) ||
		(q.MaxPerActor > 0 && actorSlots > q.MaxPerActor) {
		return ErrExhausted
	}
	return nil
}
