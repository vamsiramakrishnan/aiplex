package aiplex

import (
	"context"
	"net/http"

	"github.com/vamsiramakrishnan/aiplex/pkg/receipts"
)

// AuditCheckpoint is the signed per-tenant tamper-evident audit chain head
// returned by GET /api/v1/audit/checkpoint.
type AuditCheckpoint = receipts.Checkpoint

// GetAuditCheckpoint returns the signed current audit log chain checkpoint for
// the caller's tenant.
func (c *Client) GetAuditCheckpoint(ctx context.Context) (*AuditCheckpoint, error) {
	var out AuditCheckpoint
	if err := c.do(ctx, http.MethodGet, "/api/v1/audit/checkpoint", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
