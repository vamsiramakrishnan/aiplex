package lease

import (
	"context"

	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func transitions(ctx context.Context, c *aiplex.Client, id string, gen uint64) error {
	r := aiplex.SandboxRequest{ID: id, Generation: gen}
	_, err := c.ReserveSandbox(ctx, aiplex.SandboxRequest{ParentID: id})
	_, err = c.SettleSandbox(ctx, aiplex.SandboxRequest{ID: id})                   // want `SANDBOX002 pass both the lease ID and its current generation to SettleSandbox`
	_, err = c.ActivateSandbox(ctx, aiplex.Request{Generation: gen})               // want `SANDBOX002`
	_, err = c.ReconcileSandboxLease(ctx, aiplex.Request{ID: "", Generation: gen}) // want `SANDBOX002`
	const zero = 1 - 1
	_, err = (*aiplex.Client).CancelSandbox(c, ctx, aiplex.Request{ID: id, Generation: zero}) // want `SANDBOX002`
	partial := aiplex.Request{ID: id}
	_, err = c.RenewSandbox(ctx, partial) // want `SANDBOX002`
	later := aiplex.Request{ID: id}
	later.Generation = gen
	_, err = c.RenewSandbox(ctx, later)
	_, err = c.SettleSandbox(ctx, r)
	_, err = c.SettleSandbox(ctx, aiplex.Request{id, gen, ""})
	return err
}
