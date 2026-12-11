package resources

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
)

const (
	// MaxBatchChunkOps keeps single transactions safely below Cloud Firestore's
	// 500-write ceiling (250 ops = 250 writes max even including tombstones).
	MaxBatchChunkOps = 250
	// MaxBatchChunkBytes bounds serialized commit size per chunk safely below
	// gRPC/Firestore 10 MiB payload ceilings.
	MaxBatchChunkBytes = 4 << 20
)

// BatchOp describes one put or tombstone delete inside a chunked batch.
type BatchOp struct {
	Record        Record
	Expected      uint64
	Unconditional bool
	Delete        bool
}

// BatchStore is an optional Store capability executing an atomic chunk of <= MaxBatchChunkOps.
type BatchStore interface {
	ApplyBatch(ctx context.Context, tenant, kind string, ops []BatchOp) ([]Record, error)
}

// ValidateBatchOps validates a slice of batch operations before any chunk is executed.
func ValidateBatchOps(tenant, kind string, ops []BatchOp) error {
	if tenant == "" || kind == "" || len(tenant) > 512 || len(kind) > 128 {
		return fmt.Errorf("invalid batch namespace")
	}
	seen := make(map[string]struct{}, len(ops))
	for i, op := range ops {
		r := op.Record
		if r.TenantID != tenant || r.Kind != kind || r.ID == "" || len(r.ID) > 512 {
			return fmt.Errorf("batch op %d has invalid tenant, kind, or id", i)
		}
		if _, dup := seen[r.ID]; dup {
			return fmt.Errorf("batch op %d repeats resource id %q", i, r.ID)
		}
		seen[r.ID] = struct{}{}
		if op.Unconditional && op.Expected != 0 {
			return fmt.Errorf("batch op %d cannot combine unconditional with expected revision", i)
		}
		if !op.Delete {
			if err := r.Validate(); err != nil {
				return fmt.Errorf("batch op %d invalid: %w", i, err)
			}
		}
	}
	return nil
}

func estimatedBatchOpBytes(op BatchOp) int {
	return len(op.Record.TenantID) + len(op.Record.Kind) + len(op.Record.ID) + len(op.Record.Spec) + 128
}

// ApplyChunkedBatch pre-validates ops and executes them in chunks bounded by
// MaxBatchChunkOps and MaxBatchChunkBytes.
func ApplyChunkedBatch(ctx context.Context, store Store, tenant, kind string, ops []BatchOp) ([]Record, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if store == nil {
		return nil, fmt.Errorf("resource store unavailable")
	}
	if err := ValidateBatchOps(tenant, kind, ops); err != nil {
		return nil, err
	}
	if len(ops) == 0 {
		return []Record{}, nil
	}

	out := make([]Record, 0, len(ops))
	bs, hasBatch := store.(BatchStore)
	for start := 0; start < len(ops); {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		end := start
		chunkBytes := 0
		for end < len(ops) && (end-start) < MaxBatchChunkOps {
			opBytes := estimatedBatchOpBytes(ops[end])
			if end > start && chunkBytes+opBytes > MaxBatchChunkBytes {
				break
			}
			chunkBytes += opBytes
			end++
		}
		chunk := ops[start:end]
		if hasBatch {
			saved, err := bs.ApplyBatch(ctx, tenant, kind, chunk)
			if err != nil {
				return out, err
			}
			out = append(out, saved...)
		} else {
			for _, op := range chunk {
				saved, err := applyFallbackBatchOp(ctx, store, tenant, kind, op)
				if err != nil {
					return out, err
				}
				out = append(out, saved)
			}
		}
		start = end
	}
	return out, nil
}

func applyFallbackBatchOp(ctx context.Context, store Store, tenant, kind string, op BatchOp) (Record, error) {
	if op.Delete {
		if !op.Unconditional {
			if err := store.Delete(ctx, tenant, kind, op.Record.ID, op.Expected); err != nil {
				return Record{}, err
			}
			return Record{TenantID: tenant, Kind: kind, ID: op.Record.ID, Revision: op.Expected}, nil
		}
		const maxRetries = 4
		for attempt := 0; attempt < maxRetries; attempt++ {
			cur, err := store.Get(ctx, tenant, kind, op.Record.ID)
			if errors.Is(err, ErrNotFound) {
				return Record{TenantID: tenant, Kind: kind, ID: op.Record.ID}, nil
			}
			if err != nil {
				return Record{}, err
			}
			derr := store.Delete(ctx, tenant, kind, op.Record.ID, cur.Revision)
			if derr == nil {
				return Record{TenantID: tenant, Kind: kind, ID: op.Record.ID, Revision: cur.Revision}, nil
			}
			if errors.Is(derr, ErrNotFound) {
				return Record{TenantID: tenant, Kind: kind, ID: op.Record.ID}, nil
			}
			if !errors.Is(derr, ErrConflict) || attempt+1 >= maxRetries {
				return Record{}, derr
			}
		}
		return Record{}, ErrConflict
	}
	if !op.Unconditional {
		return store.Put(ctx, op.Record, op.Expected)
	}
	const maxRetries = 4
	for attempt := 0; attempt < maxRetries; attempt++ {
		cur, err := store.Get(ctx, tenant, kind, op.Record.ID)
		var expected uint64
		if err == nil {
			expected = cur.Revision
		} else if !errors.Is(err, ErrNotFound) {
			return Record{}, err
		}
		saved, perr := store.Put(ctx, op.Record, expected)
		if perr == nil {
			return saved, nil
		}
		if !errors.Is(perr, ErrConflict) || attempt+1 >= maxRetries {
			return Record{}, perr
		}
	}
	return Record{}, ErrConflict
}

// ApplyBatch atomically validates and commits up to MaxBatchChunkOps puts/deletes.
func (s *MemoryStore) ApplyBatch(ctx context.Context, tenant, kind string, ops []BatchOp) ([]Record, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(ops) > MaxBatchChunkOps {
		return nil, fmt.Errorf("batch size %d exceeds max chunk ops %d", len(ops), MaxBatchChunkOps)
	}
	if err := ValidateBatchOps(tenant, kind, ops); err != nil {
		return nil, err
	}
	if len(ops) == 0 {
		return []Record{}, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	type resolved struct {
		nextRev uint64
		spec    json.RawMessage
		del     bool
		skip    bool
	}
	plan := make([]resolved, len(ops))
	for i, op := range ops {
		k := key{tenant, kind, op.Record.ID}
		cur, exists := s.records[k]
		isDeleted := s.deleted[k]
		if op.Delete {
			if !exists || isDeleted {
				if !op.Unconditional {
					return nil, ErrNotFound
				}
				plan[i] = resolved{del: true, skip: true}
				continue
			}
			if !op.Unconditional && cur.Revision != op.Expected {
				return nil, ErrConflict
			}
			plan[i] = resolved{nextRev: cur.Revision, del: true}
			continue
		}
		if !op.Unconditional {
			if (isDeleted && op.Expected != 0) || (!isDeleted && cur.Revision != op.Expected) {
				return nil, ErrConflict
			}
		}
		if cur.Revision >= math.MaxInt64 {
			return nil, ErrConflict
		}
		plan[i] = resolved{
			nextRev: cur.Revision + 1,
			spec:    append(json.RawMessage(nil), op.Record.Spec...),
		}
	}

	if s.deleted == nil {
		s.deleted = make(map[key]bool)
	}
	if s.versions == nil {
		s.versions = make(map[kindKey]uint64)
	}
	mutated := false
	out := make([]Record, len(ops))
	for i, op := range ops {
		p := plan[i]
		k := key{tenant, kind, op.Record.ID}
		if p.del {
			if p.skip {
				out[i] = Record{TenantID: tenant, Kind: kind, ID: op.Record.ID}
				continue
			}
			cur := s.records[k]
			cur.Spec = nil
			s.records[k] = cur
			s.deleted[k] = true
			mutated = true
			out[i] = Record{TenantID: tenant, Kind: kind, ID: op.Record.ID, Revision: cur.Revision}
			continue
		}
		rec := Record{
			TenantID: tenant,
			Kind:     kind,
			ID:       op.Record.ID,
			Revision: p.nextRev,
			Spec:     p.spec,
		}
		s.records[k] = clone(rec)
		delete(s.deleted, k)
		mutated = true
		out[i] = rec
	}
	if mutated {
		s.versions[kindKey{tenant, kind}]++
	}
	return out, nil
}

var _ BatchStore = (*MemoryStore)(nil)
