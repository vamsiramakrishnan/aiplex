package sqlstore

import (
	"testing"
	"time"
)

func TestBreakerStates(t *testing.T) {
	onBothDatabases(t, func(t *testing.T, a, b *Store) {
		ctx := t.Context()
		writer, reader := a.BreakerStates(), b.BreakerStates()
		set := func(key string, until time.Time) {
			t.Helper()
			if err := writer.SetOpen(ctx, key, until); err != nil {
				t.Fatal(err)
			}
		}
		// want expects the other replica to read this deadline, to the
		// microsecond; the zero time means no row.
		want := func(key string, until time.Time) {
			t.Helper()
			got, err := reader.OpenUntil(ctx, key)
			if err != nil {
				t.Fatal(err)
			}
			if until.IsZero() && !got.IsZero() || !until.IsZero() && got.UnixMicro() != until.UnixMicro() {
				t.Fatalf("%s: open until %v, want %v", key, got, until)
			}
		}

		want("unknown", time.Time{})
		// SetOpen sweeps expired rows by the wall clock, so the deadlines
		// must be relative to it.
		now := time.Now()
		first := now.Add(time.Minute)
		set("k", first)
		want("k", first)
		set("k", first.Add(-30*time.Second))
		want("k", first.Add(-30*time.Second))

		if err := reader.Clear(ctx, "k"); err != nil {
			t.Fatal(err)
		}
		if got, err := writer.OpenUntil(ctx, "k"); err != nil || !got.IsZero() {
			t.Fatalf("after clear: %v, %v", got, err)
		}
		if err := reader.Clear(ctx, "k"); err != nil {
			t.Fatal(err)
		}

		recent := now.Add(-time.Minute)
		set("recent", recent)
		set("old", now.Add(-2*time.Hour))
		set("other", first)
		want("old", time.Time{})
		want("recent", recent)
		want("other", first)
	})
}
