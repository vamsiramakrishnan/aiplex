package sandbox

import (
	"context"

	"github.com/vamsiramakrishnan/aiplex/internal/sandboxplex"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func client(ctx context.Context, c *aiplex.Client, r aiplex.Request) error {
	_, _ = c.ReserveSandbox(ctx, r) // want `SANDBOX001 handle the error from ReserveSandbox before assuming the sandbox decision succeeded`
	defer c.CancelSandbox(ctx, r)   // want `SANDBOX001`
	renew := c.RenewSandbox
	go renew(ctx, r)                      // want `SANDBOX001`
	_, ignored := c.CancelSandbox(ctx, r) // want `SANDBOX001`
	_ = ignored
	c.AdmitSandbox(ctx, r) // want `SANDBOX001`
	_, err := c.ReserveSandbox(ctx, r)
	return err
}

func service(s *sandboxplex.Service) error {
	s.Apply()            // want `SANDBOX001 handle the error from Apply`
	_, _ = s.SetPolicy() // want `SANDBOX001`
	_, err := s.Apply()
	return err
}
