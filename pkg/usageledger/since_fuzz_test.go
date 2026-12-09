package usageledger

import (
	"testing"
	"time"
)

func FuzzParseSince(f *testing.F) {
	seeds := []string{
		"0d",
		"1d",
		"7d",
		"90d",
		"91d",
		"106752d",
		"213504d",
		"9999999999d",
		"-5d",
		"16000w",
		"3000000h",
		"24h",
		"-1h",
		"2026-12-08T00:00:00Z",
		"2999-01-01T00:00:00Z",
		"1000-01-01T00:00:00Z",
		"",
	}
	for _, s := range seeds {
		f.Add(s)
	}
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	const maxWindow = 90 * 24 * time.Hour

	f.Fuzz(func(t *testing.T, raw string) {
		if len(raw) > 4096 {
			return
		}
		for _, allowAll := range []bool{false, true} {
			start, err := ParseSince(raw, now, ParseSinceOptions{
				DefaultRaw:    "24h",
				AllowAllUnits: allowAll,
				MaxWindow:     maxWindow,
				RejectFuture:  true,
				UTC:           true,
			})
			if err != nil {
				continue
			}
			if start.After(now) {
				t.Fatalf("ParseSince(%q, allowAll=%v) landed in the future: %v > %v", raw, allowAll, start, now)
			}
			if now.Sub(start) > maxWindow {
				t.Fatalf("ParseSince(%q, allowAll=%v) exceeded maxWindow: %v > %v", raw, allowAll, now.Sub(start), maxWindow)
			}
		}
	})
}
