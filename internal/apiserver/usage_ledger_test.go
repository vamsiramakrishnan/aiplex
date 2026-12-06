package apiserver

import (
	"context"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func TestMemoryUsageLedgerHonorsConfiguredRetention(t *testing.T) {
	started := time.Now().Add(-2 * time.Hour)
	old := usageledger.Record{ID: "old", TenantID: "t1", Plane: usageledger.PlaneLLM, Status: usageledger.StatusOK, Source: usageledger.SourceManaged, Cost: usageledger.Cost{Basis: usageledger.BasisUnknown}, StartedAt: started, FinishedAt: started.Add(time.Second)}
	cfg := &config.Config{UsageRetention: time.Hour}
	ledger := newMemoryUsageLedger(cfg)
	if err := ledger.Append(context.Background(), old); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Get(context.Background(), "t1", "old"); err == nil {
		t.Fatal("record older than the configured 1h window was retained")
	}
	// Default window keeps the same record.
	def := newMemoryUsageLedger(&config.Config{})
	if err := def.Append(context.Background(), old); err != nil {
		t.Fatal(err)
	}
	if _, err := def.Get(context.Background(), "t1", "old"); err != nil {
		t.Fatalf("default window dropped a 2h-old record: %v", err)
	}
}
