package aiplex

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"github.com/vamsiramakrishnan/aiplex/pkg/sandboxplex"
)

// SandboxPolicy sets tenant-wide limits for managed sandbox allocations.
type SandboxPolicy = sandboxplex.Policy

// SandboxRequest describes an admission check, reservation or lifecycle transition.
type SandboxRequest = sandboxplex.Request

// SandboxLease is a reservation and its latest runtime state.
type SandboxLease = sandboxplex.Lease

// SandboxReceipt is the scheduler's evidence of an allocation's outcome.
type SandboxReceipt = sandboxplex.Receipt

const sandboxPath = "/api/v1/sandboxes/"

// GetSandboxPolicy returns the current tenant policy and its revision.
func (c *Client) GetSandboxPolicy(ctx context.Context) (*SandboxPolicy, error) {
	var out SandboxPolicy
	if err := c.do(ctx, http.MethodGet, sandboxPath+"policy", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// PutSandboxPolicy updates exactly expectedRevision. Zero only creates a new policy.
func (c *Client) PutSandboxPolicy(ctx context.Context, p SandboxPolicy, expectedRevision uint64) (*SandboxPolicy, error) {
	if p.Revision != 0 && p.Revision != expectedRevision {
		return nil, inputErr("policy revision differs from the expected revision")
	}
	p.Revision = 0
	var out SandboxPolicy
	headers := map[string]string{"If-Match": strconv.FormatUint(expectedRevision, 10)}
	if err := c.doWithHeaders(ctx, http.MethodPut, sandboxPath+"policy", p, &out, headers); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListSandboxLeases returns outstanding allocations, including those awaiting reconciliation.
func (c *Client) ListSandboxLeases(ctx context.Context) ([]SandboxLease, error) {
	var out struct {
		Leases []SandboxLease `json:"leases"`
	}
	if err := c.do(ctx, http.MethodGet, sandboxPath+"leases", nil, &out); err != nil {
		return nil, err
	}
	if out.Leases == nil {
		return nil, errors.New("aiplex: sandbox response lacks a leases array")
	}
	return out.Leases, nil
}

// GetSandboxLease returns a lease and any recorded usage receipt.
func (c *Client) GetSandboxLease(ctx context.Context, id string) (*SandboxLease, error) {
	if err := validateResourceID(id); err != nil {
		return nil, err
	}
	var out SandboxLease
	if err := c.do(ctx, http.MethodGet, sandboxPath+"leases/"+url.PathEscape(id), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// AdmitSandbox checks a proposed allocation without reserving capacity.
func (c *Client) AdmitSandbox(ctx context.Context, request SandboxRequest) (*SandboxLease, error) {
	return c.sandboxAction(ctx, "admit", request)
}

// ReserveSandbox holds capacity for an attempt. Reuse the attempt ID on retries.
func (c *Client) ReserveSandbox(ctx context.Context, request SandboxRequest) (*SandboxLease, error) {
	return c.sandboxAction(ctx, "reserve", request)
}

// ActivateSandbox binds a reservation to an observed runtime.
func (c *Client) ActivateSandbox(ctx context.Context, request SandboxRequest) (*SandboxLease, error) {
	return c.sandboxAction(ctx, "activate", request)
}

// RenewSandbox extends an allocation subject to the policy's lifetime limit.
func (c *Client) RenewSandbox(ctx context.Context, request SandboxRequest) (*SandboxLease, error) {
	return c.sandboxAction(ctx, "renew", request)
}

// CancelSandbox requests cancellation of the given lease generation.
func (c *Client) CancelSandbox(ctx context.Context, request SandboxRequest) (*SandboxLease, error) {
	return c.sandboxAction(ctx, "cancel", request)
}

// SettleSandbox records a scheduler receipt. Unknown outcomes continue to hold capacity.
func (c *Client) SettleSandbox(ctx context.Context, request SandboxRequest) (*SandboxLease, error) {
	return c.sandboxAction(ctx, "settle", request)
}

// ReconcileSandboxLease resolves an uncertain outcome with an administrator's receipt.
func (c *Client) ReconcileSandboxLease(ctx context.Context, request SandboxRequest) (*SandboxLease, error) {
	return c.sandboxAction(ctx, "reconcile", request)
}

func (c *Client) sandboxAction(ctx context.Context, action string, request SandboxRequest) (*SandboxLease, error) {
	var out SandboxLease
	if err := c.do(ctx, http.MethodPost, sandboxPath+action, request, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
