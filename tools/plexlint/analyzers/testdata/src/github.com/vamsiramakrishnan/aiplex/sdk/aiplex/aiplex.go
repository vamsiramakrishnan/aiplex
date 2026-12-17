// Package aiplex declares the sandbox SDK surface for analyzer tests.
package aiplex

import "context"

type Request struct {
	ID         string
	Generation uint64
	ParentID   string
}
type SandboxRequest = Request
type Client struct{}

func (*Client) SettleSandbox(ctx context.Context, r SandboxRequest) (int, error)   { return 0, nil }
func (*Client) ActivateSandbox(ctx context.Context, r SandboxRequest) (int, error) { return 0, nil }
func (*Client) RenewSandbox(ctx context.Context, r SandboxRequest) (int, error)    { return 0, nil }
func (*Client) CancelSandbox(ctx context.Context, r SandboxRequest) (int, error)   { return 0, nil }
func (*Client) ReconcileSandboxLease(ctx context.Context, r SandboxRequest) (int, error) {
	return 0, nil
}
func (*Client) ReserveSandbox(ctx context.Context, r SandboxRequest) (int, error) { return 0, nil }
func (*Client) AdmitSandbox(ctx context.Context, r SandboxRequest) error          { return nil }
