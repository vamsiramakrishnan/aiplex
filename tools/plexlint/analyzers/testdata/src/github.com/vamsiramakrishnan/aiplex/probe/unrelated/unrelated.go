// Package unrelated declares the guarded method names outside the guarded
// packages. None of them acquire a contract by coincidence.
package unrelated

import "context"

type Engine struct{}

func (*Engine) Settle() (int, error) { return 0, nil }
func (*Engine) Abort() error         { return nil }

type Store struct{}

func (*Store) Append(string) error { return nil }

type Request struct {
	ID         string
	Generation uint64
}
type Client struct{}

func (*Client) RenewSandbox(ctx context.Context, r Request) (int, error) { return 0, nil }

func exercise(ctx context.Context, e *Engine, s *Store, c *Client) {
	e.Abort()
	_, _ = e.Settle()
	_ = s.Append("r")
	_, _ = c.RenewSandbox(ctx, Request{})
}
