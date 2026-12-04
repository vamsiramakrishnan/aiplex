package usageledger

import (
	"context"

	"github.com/vamsiramakrishnan/aiplex/pkg/pagination"
)

// Walk traverses one tenant's filtered ledger with explicit work budgets. It
// shares empty-page, cancellation and cursor-cycle semantics with resource SDKs.
func Walk(ctx context.Context, store Store, tenant string, query Query, limits pagination.Limits, visit func(context.Context, []Record) error) (pagination.Result, error) {
	return pagination.Walk(ctx, query.Cursor, limits, func(ctx context.Context, cursor string, limit int) (Page, error) {
		q := query
		q.Cursor, q.Limit = cursor, limit
		return store.List(ctx, tenant, q)
	}, visit)
}
