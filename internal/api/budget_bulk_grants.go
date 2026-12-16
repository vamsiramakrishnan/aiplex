package api

import (
	"context"
	"errors"
	"fmt"

	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

// A row and its create-only grant claims are one indivisible write.
// Count the physical writes and bytes for storage, logical rows for receipts.
type grantChunk struct {
	ops  []resources.BatchOp
	rows int
	size int
}

func packGrantRows(rows [][]resources.BatchOp) ([]grantChunk, error) {
	var chunks []grantChunk
	var chunk grantChunk
	for _, row := range rows {
		n := 0
		for _, op := range row {
			r := op.Record
			n += len(r.TenantID) + len(r.Kind) + len(r.ID) + len(r.Spec) + 128
		}
		if len(row) == 0 || len(row) > BulkAdjustmentChunkSize || n > resources.MaxBatchChunkBytes {
			return nil, fmt.Errorf("invalid adjustment transaction size")
		}
		if len(chunk.ops)+len(row) > BulkAdjustmentChunkSize || chunk.size+n > resources.MaxBatchChunkBytes {
			chunks = append(chunks, chunk)
			chunk = grantChunk{}
		}
		chunk.ops = append(chunk.ops, row...)
		chunk.rows++
		chunk.size += n
	}
	if chunk.rows != 0 {
		chunks = append(chunks, chunk)
	}
	return chunks, nil
}

func (c *budgetAdjustmentsController) replaceGrantOps(ctx context.Context, tenant string, p preparedBulkReplace, rec resources.Record) ([]resources.BatchOp, error) {
	// The same snapshot drives transition validation and the revision guard.
	// An override must not reuse an active grant ID, even in a full replacement.
	var prior budgets.Adjustment
	if rec.ID != "" {
		var err error
		prior, err = budgets.DecodeAdjustment(rec.ID, rec.Spec)
		if err != nil || prior.Validate() != nil {
			return nil, resources.ErrConflict
		}
	}
	if err := c.validateGrantTransition(ctx, tenant, prior, p.adjustment); err != nil {
		return nil, err
	}
	return grantWriteOps(p.record, rec.Revision, newGrantMarkerIDs(prior, p.adjustment)...), nil
}

// A conflicting row must not discard unrelated grants in the same chunk.
// Only a definite CAS conflict can be split. A transport error might have
// followed a commit. Leave the batch pending and never guess its outcome.
func applyNamedGrantChunk(ctx context.Context, store resources.BatchStore, tenant string, ops []resources.BatchOp, out []resources.BatchPutResult) error {
	records, err := store.ApplyBatch(ctx, tenant, budgets.KindAdjustment, ops)
	if errors.Is(err, resources.ErrConflict) {
		if len(out) == 1 {
			out[0].Err = resources.ErrConflict
			return nil
		}
		mid := len(out) / 2
		if err = applyNamedGrantChunk(ctx, store, tenant, ops[:mid*2], out[:mid]); err != nil {
			return err
		}
		return applyNamedGrantChunk(ctx, store, tenant, ops[mid*2:], out[mid:])
	}
	if err != nil {
		return err
	}
	if len(records) != len(ops) {
		return fmt.Errorf("incomplete grant transaction receipt")
	}
	for i := range out {
		if records[2*i].ID != ops[2*i].Record.ID {
			return fmt.Errorf("unexpected grant transaction receipt")
		}
		out[i].Record = records[2*i]
	}
	return nil
}

func (c *budgetAdjustmentsController) execGrantBatch(ctx context.Context, tenant string, items []resources.BatchPutItem, indices []int, rows []stagedBulkRow) ([]resources.BatchPutResult, error) {
	store, ok := c.h.Store.(resources.BatchStore)
	if !ok {
		return nil, fmt.Errorf("keyed top-ups require atomic batch support")
	}
	writes := make([][]resources.BatchOp, len(items))
	for i, it := range items {
		writes[i] = grantWriteOps(it.Record, it.Expected, grantMarkerID(it.Record.ID, rows[indices[i]].entryID))
	}
	chunks, err := packGrantRows(writes)
	if err != nil {
		return nil, err
	}
	out := make([]resources.BatchPutResult, len(items))
	offset := 0
	for _, chunk := range chunks {
		if err = applyNamedGrantChunk(ctx, store, tenant, chunk.ops, out[offset:offset+chunk.rows]); err != nil {
			return nil, err
		}
		offset += chunk.rows
	}
	return out, nil
}
