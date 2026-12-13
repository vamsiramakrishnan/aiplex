// Package sandboxplex defines the control-plane contract for compute reservations.
// The trusted scheduler owns runtime operations and provides termination evidence.
package sandboxplex

import "time"

// Policy bounds aggregate concurrent tenant capacity and the maximum total
// lifetime of a reservation. A zero MaxPerActor leaves only the tenant cap.
// Set MaxStorageMiB to require an explicit storage reservation for every
// attempt. Leave it zero for schedulers that do not reserve storage.
type Policy struct {
	Revision           uint64   `json:"revision,omitempty"`
	MaxConcurrent      int64    `json:"max_concurrent"`
	MaxPerActor        int64    `json:"max_per_actor,omitempty"`
	MaxCPUMillis       int64    `json:"max_cpu_millis"`
	MaxMemoryMiB       int64    `json:"max_memory_mib"`
	MaxStorageMiB      int64    `json:"max_storage_mib,omitempty"`
	MaxLifetimeSeconds int64    `json:"max_lifetime_seconds"`
	Providers          []string `json:"providers"`
	ImageDigests       []string `json:"image_digests,omitempty"`
	EgressDigests      []string `json:"egress_digests,omitempty"`
}

// Request identifies either a new attempt (admit/reserve) or an existing
// allocation by its ID and generation. Identity comes from authentication.
// StorageMiB is reserved capacity. Only a receipt can report measured usage.
// ParentGeneration pins a child to an active parent's current generation.
type Request struct {
	AttemptID        string   `json:"attempt_id,omitempty"`
	ParentID         string   `json:"parent_id,omitempty"`
	ParentGeneration uint64   `json:"parent_generation,omitempty"`
	Provider         string   `json:"provider,omitempty"`
	ImageDigest      string   `json:"image_digest,omitempty"`
	EgressDigest     string   `json:"egress_digest,omitempty"`
	CPUMillis        int64    `json:"cpu_millis,omitempty"`
	MemoryMiB        int64    `json:"memory_mib,omitempty"`
	StorageMiB       int64    `json:"storage_mib,omitempty"`
	LifetimeSeconds  int64    `json:"lifetime_seconds,omitempty"`
	ID               string   `json:"id,omitempty"`
	Generation       uint64   `json:"generation,omitempty"`
	RuntimeID        string   `json:"runtime_id,omitempty"`
	Receipt          *Receipt `json:"receipt,omitempty"`
}

// Receipt reports a trusted scheduler's observation for one lease. Omit
// measurements when unknown. An unknown outcome retains the entire hold.
type Receipt struct {
	ID                  string `json:"id"`
	RuntimeID           string `json:"runtime_id,omitempty"`
	Outcome             string `json:"outcome"`
	CPUMillisSeconds    *int64 `json:"cpu_millis_seconds,omitempty"`
	StorageBytesSeconds *int64 `json:"storage_bytes_seconds,omitempty"`
}

// Lease is the server's decision and receipt. LifetimeSeconds is the original
// request. ExpiresAt is the effective deadline, including approved renewals.
type Lease struct {
	Request
	Actor          string     `json:"actor"`
	State          string     `json:"state"`
	PolicyRevision uint64     `json:"policy_revision"`
	ReservedAt     time.Time  `json:"reserved_at"`
	ExpiresAt      time.Time  `json:"expires_at"`
	ActivatedAt    *time.Time `json:"activated_at,omitempty"`
	SettledAt      *time.Time `json:"settled_at,omitempty"`
	WallSeconds    *int64     `json:"wall_seconds,omitempty"`
	UnknownReceipt *Receipt   `json:"unknown_receipt,omitempty"`
}
