package fleet

// Record is a stored fleet resource as the API returns it: the identity and
// revision the store keeps, and the typed spec. It is the wire shape of the
// ring, rollout and device records, and the one the control-plane contract
// generates its schemas from.
type Record[T any] struct {
	TenantID string `json:"tenant_id"`
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	Revision uint64 `json:"revision"`
	Spec     T      `json:"spec"`
}

// RingRecord is a stored ring with its revision.
type RingRecord = Record[Ring]

// RolloutRecord is a stored rollout with its revision. The spec carries the
// server-owned status.
type RolloutRecord = Record[Rollout]

// DeviceRecord is a stored enrolled device with its revision.
type DeviceRecord = Record[Device]

// DeviceDetail is the response of GET /api/v1/fleet/devices/{id}: the device
// record and its derived state in the rollout that covers it.
type DeviceDetail struct {
	Device    DeviceRecord `json:"device"`
	RolloutID string       `json:"rollout_id,omitempty"`
	Report    DeviceReport `json:"report"`
}
