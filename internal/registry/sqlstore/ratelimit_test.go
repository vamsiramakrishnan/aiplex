package sqlstore

import (
	"path/filepath"
	"testing"
	"time"
)

func TestSQLStoreRateLimiterEnforcesWindowAcrossInstances(t *testing.T) {
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "ratelimit.db")
	s1, err := Open(ctx, DialectSQLite, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s1.Close() })
	s2, err := Open(ctx, DialectSQLite, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s2.Close() })

	rl1 := s1.RateLimiter()
	rl2 := s2.RateLimiter()
	now := time.Date(2026, 12, 20, 10, 0, 15, 0, time.UTC)

	if ok, err := rl1.Allow(ctx, "gateway\x00alice", 2, now); err != nil || !ok {
		t.Fatalf("call 1: ok=%v err=%v", ok, err)
	}
	if ok, err := rl2.Allow(ctx, "gateway\x00alice", 2, now.Add(5*time.Second)); err != nil || !ok {
		t.Fatalf("call 2: ok=%v err=%v", ok, err)
	}
	if ok, err := rl1.Allow(ctx, "gateway\x00alice", 2, now.Add(10*time.Second)); err != nil || ok {
		t.Fatalf("call 3 should be limited across shared store: ok=%v err=%v", ok, err)
	}
	// Next minute window resets.
	if ok, err := rl2.Allow(ctx, "gateway\x00alice", 2, now.Add(time.Minute)); err != nil || !ok {
		t.Fatalf("next window call: ok=%v err=%v", ok, err)
	}
}
