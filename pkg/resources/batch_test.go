package resources

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

type spyBatchStore struct {
	*MemoryStore
	chunkSizes []int
}

func (s *spyBatchStore) ApplyBatch(ctx context.Context, tenant, kind string, ops []BatchOp) ([]Record, error) {
	s.chunkSizes = append(s.chunkSizes, len(ops))
	return s.MemoryStore.ApplyBatch(ctx, tenant, kind, ops)
}

func TestApplyChunkedBatchSplitsUnderOpAndByteCapsAndRollsBackAtomically(t *testing.T) {
	ctx := context.Background()
	spy := &spyBatchStore{MemoryStore: NewMemoryStore()}

	// 1. > 500 ops splits cleanly into chunks <= MaxBatchChunkOps (250).
	ops := make([]BatchOp, 610)
	for i := range ops {
		ops[i] = BatchOp{
			Record: Record{
				TenantID: "t1",
				Kind:     "budget-adjustment",
				ID:       fmt.Sprintf("budget:b1/%04d", i),
				Spec:     json.RawMessage(`{"amount":"10"}`),
			},
			Unconditional: true,
		}
	}
	res, err := ApplyChunkedBatch(ctx, spy, "t1", "budget-adjustment", ops)
	if err != nil || len(res) != 610 {
		t.Fatalf("ApplyChunkedBatch len=%d err=%v", len(res), err)
	}
	wantChunks := []int{250, 250, 110}
	if len(spy.chunkSizes) != len(wantChunks) {
		t.Fatalf("chunk counts = %v, want %v", spy.chunkSizes, wantChunks)
	}
	for i, n := range spy.chunkSizes {
		if n != wantChunks[i] {
			t.Fatalf("chunk %d size = %d, want %d", i, n, wantChunks[i])
		}
	}

	// 2. Duplicate ID anywhere fails pre-validation before touching store.
	dupOps := []BatchOp{
		{Record: Record{TenantID: "t1", Kind: "budget-adjustment", ID: "dup-1", Spec: json.RawMessage(`{}`)}, Unconditional: true},
		{Record: Record{TenantID: "t1", Kind: "budget-adjustment", ID: "dup-1", Spec: json.RawMessage(`{}`)}, Unconditional: true},
	}
	spy.chunkSizes = nil
	if _, err := ApplyChunkedBatch(ctx, spy, "t1", "budget-adjustment", dupOps); err == nil || len(spy.chunkSizes) != 0 {
		t.Fatalf("expected duplicate pre-validation failure with 0 writes, got err=%v chunks=%v", err, spy.chunkSizes)
	}

	// 3. Atomic CAS failure in MemoryStore.ApplyBatch rolls back earlier valid ops in the same chunk.
	conflictChunk := []BatchOp{
		{Record: Record{TenantID: "t1", Kind: "budget-adjustment", ID: "budget:b1/0000", Spec: json.RawMessage(`{"amount":"99"}`)}, Unconditional: true},
		{Record: Record{TenantID: "t1", Kind: "budget-adjustment", ID: "budget:b1/0001", Spec: json.RawMessage(`{"amount":"99"}`)}, Expected: 999},
	}
	if _, err := spy.ApplyBatch(ctx, "t1", "budget-adjustment", conflictChunk); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict, got %v", err)
	}
	got0, _ := spy.Get(ctx, "t1", "budget-adjustment", "budget:b1/0000")
	if string(got0.Spec) != `{"amount":"10"}` {
		t.Fatalf("atomic batch leaked partial write: %s", string(got0.Spec))
	}

	// 4. Byte-cap chunking splits large payloads below MaxBatchChunkBytes (4 MiB).
	bigSpec := json.RawMessage(fmt.Sprintf(`{"pad":%q}`, strings.Repeat("x", 900<<10)))
	bigOps := make([]BatchOp, 6)
	for i := range bigOps {
		bigOps[i] = BatchOp{
			Record:        Record{TenantID: "t1", Kind: "blob", ID: fmt.Sprintf("b-%d", i), Spec: bigSpec},
			Unconditional: true,
		}
	}
	spy.chunkSizes = nil
	if _, err := ApplyChunkedBatch(ctx, spy, "t1", "blob", bigOps); err != nil {
		t.Fatalf("byte-capped ApplyChunkedBatch: %v", err)
	}
	if len(spy.chunkSizes) < 2 {
		t.Fatalf("expected >4 MiB total payload to split into multiple chunks, got %v", spy.chunkSizes)
	}
}
