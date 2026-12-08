package usageledger

import (
	"testing"
	"time"
)

func TestParseSinceRejectsOverflowAndWraps(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	for _, bad := range []string{
		"106752d",
		"213504d",
		"999999999999d",
		"0d",
		"-7d",
	} {
		if _, err := ParseSince(bad, now, ParseSinceOptions{MaxWindow: DefaultRetention}); err == nil {
			t.Errorf("ParseSince(%q, day-only) succeeded unexpectedly", bad)
		}
		if _, err := ParseSince(bad, now, ParseSinceOptions{AllowAllUnits: true}); err == nil {
			t.Errorf("ParseSince(%q, all-units) succeeded unexpectedly", bad)
		}
	}

	for _, badUnit := range []string{"15251w", "2562048h", "153722868m", "9223372037s"} {
		if _, err := ParseSince(badUnit, now, ParseSinceOptions{AllowAllUnits: true}); err == nil {
			t.Errorf("ParseSince(%q, all-units) succeeded unexpectedly", badUnit)
		}
	}

	if got, err := ParseSince("7d", now, ParseSinceOptions{MaxWindow: DefaultRetention}); err != nil || !got.Equal(now.Add(-7*24*time.Hour)) {
		t.Fatalf("ParseSince(7d) = %v, %v", got, err)
	}
}
