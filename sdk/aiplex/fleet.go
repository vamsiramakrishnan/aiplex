package aiplex

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"github.com/vamsiramakrishnan/aiplex/pkg/fleet"
	"github.com/vamsiramakrishnan/aiplex/pkg/pagination"
)

// Fleet rollouts and device evidence; see docs/fleet-rollouts.md.

// FleetRingRecord is a stored fleet ring with its revision.
type FleetRingRecord = fleet.RingRecord

// FleetRolloutRecord is a stored fleet rollout with its revision. The spec
// carries the server-owned status.
type FleetRolloutRecord = fleet.RolloutRecord

// FleetDeviceRecord is a stored enrolled device with its revision.
type FleetDeviceRecord = fleet.DeviceRecord

// FleetDeviceDetail is an enrolled device with its derived state in the
// rollout that covers it.
type FleetDeviceDetail = fleet.DeviceDetail

// Cursor-paginated page types returned by ListFleet*Page.
type (
	FleetRingPage    = pagination.Page[FleetRingRecord]
	FleetRolloutPage = pagination.Page[FleetRolloutRecord]
	FleetDevicePage  = pagination.Page[FleetDeviceRecord]
)

func fleetPath(collection, id string) (string, error) {
	if err := validateResourceID(id); err != nil {
		return "", err
	}
	return "/api/v1/fleet/" + collection + "/" + url.PathEscape(id), nil
}

func ifMatch(rev uint64) map[string]string {
	return map[string]string{"If-Match": strconv.FormatUint(rev, 10)}
}

func fleetList[T any](ctx context.Context, c *Client, collection string) ([]T, error) {
	out := []T{}
	if err := c.do(ctx, http.MethodGet, "/api/v1/fleet/"+collection, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func fleetListPage[T any](ctx context.Context, c *Client, collection string, options ResourcePageOptions) (*pagination.Page[T], error) {
	query, err := options.query()
	if err != nil {
		return nil, err
	}
	var out pagination.Page[T]
	if err := c.do(ctx, http.MethodGet, "/api/v1/fleet/"+collection+query, nil, &out); err != nil {
		return nil, err
	}
	if out.Records == nil {
		out.Records = []T{}
	}
	return &out, nil
}

func fleetGet[T any](ctx context.Context, c *Client, collection, id string) (*T, error) {
	path, err := fleetPath(collection, id)
	if err != nil {
		return nil, err
	}
	var out T
	if err = c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func fleetPut[T any](ctx context.Context, c *Client, collection, id string, spec any, rev uint64) (*T, error) {
	path, err := fleetPath(collection, id)
	if err != nil {
		return nil, err
	}
	var out T
	if err = c.doWithHeaders(ctx, http.MethodPut, path, spec, &out, ifMatch(rev)); err != nil {
		return nil, err
	}
	return &out, nil
}

func fleetDelete(ctx context.Context, c *Client, collection, id string, rev uint64) error {
	path, err := fleetPath(collection, id)
	if err != nil {
		return err
	}
	if rev == 0 {
		return inputErr("positive expected revision required")
	}
	return c.doWithHeaders(ctx, http.MethodDelete, path, nil, nil, ifMatch(rev))
}

// ListFleetRings returns every ring of the tenant (operators only).
func (c *Client) ListFleetRings(ctx context.Context) ([]FleetRingRecord, error) {
	return fleetList[FleetRingRecord](ctx, c, "rings")
}

// ListFleetRingsPage returns one cursor-paginated page of fleet rings.
func (c *Client) ListFleetRingsPage(ctx context.Context, options ResourcePageOptions) (*FleetRingPage, error) {
	return fleetListPage[FleetRingRecord](ctx, c, "rings", options)
}

// GetFleetRing returns one ring with its current revision.
func (c *Client) GetFleetRing(ctx context.Context, id string) (*FleetRingRecord, error) {
	return fleetGet[FleetRingRecord](ctx, c, "rings", id)
}

// PutFleetRing creates (expectedRevision 0) or replaces the ring named by spec.ID.
func (c *Client) PutFleetRing(ctx context.Context, spec fleet.Ring, expectedRevision uint64) (*FleetRingRecord, error) {
	return fleetPut[FleetRingRecord](ctx, c, "rings", spec.ID, spec, expectedRevision)
}

// DeleteFleetRing removes a ring; the current revision is required.
func (c *Client) DeleteFleetRing(ctx context.Context, id string, expectedRevision uint64) error {
	return fleetDelete(ctx, c, "rings", id, expectedRevision)
}

// ListFleetRollouts returns every fleet rollout of the tenant.
func (c *Client) ListFleetRollouts(ctx context.Context) ([]FleetRolloutRecord, error) {
	return fleetList[FleetRolloutRecord](ctx, c, "rollouts")
}

// ListFleetRolloutsPage returns one cursor-paginated page of fleet rollouts.
func (c *Client) ListFleetRolloutsPage(ctx context.Context, options ResourcePageOptions) (*FleetRolloutPage, error) {
	return fleetListPage[FleetRolloutRecord](ctx, c, "rollouts", options)
}

// GetFleetRollout returns one rollout with its current revision and status.
func (c *Client) GetFleetRollout(ctx context.Context, id string) (*FleetRolloutRecord, error) {
	return fleetGet[FleetRolloutRecord](ctx, c, "rollouts", id)
}

// PutFleetRollout creates (expectedRevision 0) or replaces the rollout named
// by spec.ID. The server refuses a spec that carries status.
func (c *Client) PutFleetRollout(ctx context.Context, spec fleet.Rollout, expectedRevision uint64) (*FleetRolloutRecord, error) {
	return fleetPut[FleetRolloutRecord](ctx, c, "rollouts", spec.ID, spec, expectedRevision)
}

// DeleteFleetRollout removes a preparing, completed or rolled-back rollout.
func (c *Client) DeleteFleetRollout(ctx context.Context, id string, expectedRevision uint64) error {
	return fleetDelete(ctx, c, "rollouts", id, expectedRevision)
}

// FleetRolloutStatus returns the derived state of a rollout's rings and devices.
func (c *Client) FleetRolloutStatus(ctx context.Context, id string) (*fleet.RolloutReport, error) {
	path, err := fleetPath("rollouts", id)
	if err != nil {
		return nil, err
	}
	// A missing truncation flag must never turn an unknown scan into a
	// complete one. Decode its presence alongside the normal status fields.
	var out struct {
		fleet.RolloutReport
		Truncated *bool `json:"truncated"`
	}
	if err = c.do(ctx, http.MethodGet, path+"/status", nil, &out); err != nil {
		return nil, err
	}
	if out.Truncated == nil {
		return nil, errors.New("aiplex: rollout status missing truncation flag")
	}
	out.RolloutReport.Truncated = *out.Truncated
	return &out.RolloutReport, nil
}

// DecideFleetRollout applies a decision (administrators only). The rollout
// revision is required.
func (c *Client) DecideFleetRollout(ctx context.Context, id string, expectedRevision uint64, req fleet.DecisionRequest) (*fleet.DecisionResult, error) {
	path, err := fleetPath("rollouts", id)
	if err != nil {
		return nil, err
	}
	if expectedRevision == 0 {
		return nil, inputErr("positive expected revision required")
	}
	var out fleet.DecisionResult
	if err = c.doWithHeaders(ctx, http.MethodPost, path+"/decisions", req, &out, ifMatch(expectedRevision)); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListFleetDevices returns every enrolled device of the tenant.
func (c *Client) ListFleetDevices(ctx context.Context) ([]FleetDeviceRecord, error) {
	return fleetList[FleetDeviceRecord](ctx, c, "devices")
}

// ListFleetDevicesPage returns one cursor-paginated page of fleet devices.
func (c *Client) ListFleetDevicesPage(ctx context.Context, options ResourcePageOptions) (*FleetDevicePage, error) {
	return fleetListPage[FleetDeviceRecord](ctx, c, "devices", options)
}

// GetFleetDevice returns an enrolled device and its derived state.
func (c *Client) GetFleetDevice(ctx context.Context, id string) (*FleetDeviceDetail, error) {
	return fleetGet[FleetDeviceDetail](ctx, c, "devices", id)
}

// EnrollFleetDevice pins a device's agent identity binding to a ring and an
// operating system (administrators only).
func (c *Client) EnrollFleetDevice(ctx context.Context, req fleet.EnrollRequest) (*FleetDeviceRecord, error) {
	var out FleetDeviceRecord
	if err := c.do(ctx, http.MethodPost, "/api/v1/fleet/devices", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpdateFleetDevice changes an enrolled device's ring and operating system.
func (c *Client) UpdateFleetDevice(ctx context.Context, id string, expectedRevision uint64, upd fleet.DeviceUpdate) (*FleetDeviceRecord, error) {
	if expectedRevision == 0 {
		return nil, inputErr("positive expected revision required")
	}
	return fleetPut[FleetDeviceRecord](ctx, c, "devices", id, upd, expectedRevision)
}

// DeleteFleetDevice removes an enrolled device.
func (c *Client) DeleteFleetDevice(ctx context.Context, id string, expectedRevision uint64) error {
	return fleetDelete(ctx, c, "devices", id, expectedRevision)
}

// SubmitFleetReceipt sends one device or developer receipt. The tenant, device
// and developer come from the verified credential.
func (c *Client) SubmitFleetReceipt(ctx context.Context, r fleet.Receipt) (*fleet.ReceiptResult, error) {
	var out fleet.ReceiptResult
	if err := c.do(ctx, http.MethodPost, "/api/v1/fleet/receipts", r, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
