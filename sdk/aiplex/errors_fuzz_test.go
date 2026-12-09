package aiplex

import (
	"testing"
	"time"
)

func TestParseRetryAfterOverflowAndNegative(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	if d, ok := parseRetryAfterAt("45", now); !ok || d != 45*time.Second {
		t.Fatalf("45s: got (%v, %v), want (45s, true)", d, ok)
	}
	if d, ok := parseRetryAfterAt("9999999999", now); !ok || d != maxRetryAfter {
		t.Fatalf("9999999999: got (%v, %v), want (%v, true)", d, ok, maxRetryAfter)
	}
	if d, ok := parseRetryAfterAt("999999999999999999999999", now); !ok || d != maxRetryAfter {
		t.Fatalf("huge int: got (%v, %v), want (%v, true)", d, ok, maxRetryAfter)
	}
	if d, ok := parseRetryAfterAt("-5", now); ok || d != 0 {
		t.Fatalf("-5: got (%v, %v), want (0, false)", d, ok)
	}
	if d, ok := parseRetryAfterAt("-999999999999999999999999", now); ok || d != 0 {
		t.Fatalf("huge negative int: got (%v, %v), want (0, false)", d, ok)
	}
	if d, ok := parseRetryAfterAt("Wed, 01 Jan 2999 00:00:00 GMT", now); !ok || d != maxRetryAfter {
		t.Fatalf("far-future date: got (%v, %v), want (%v, true)", d, ok, maxRetryAfter)
	}
	if d, ok := parseRetryAfterAt("Thu, 01 Jan 1970 00:00:00 GMT", now); !ok || d != 0 {
		t.Fatalf("past date: got (%v, %v), want (0, true)", d, ok)
	}
}

func FuzzParseRetryAfter(f *testing.F) {
	seeds := []string{
		"", "0", "45", "-1", "9999999999", "999999999999999999999999",
		"-999999999999999999999999", "soon",
		"Tue, 08 Dec 2026 12:01:00 GMT",
		"Wed, 01 Jan 2999 00:00:00 GMT",
		"Thu, 01 Jan 1970 00:00:00 GMT",
	}
	for _, s := range seeds {
		f.Add(s)
	}
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	f.Fuzz(func(t *testing.T, raw string) {
		if len(raw) > 4096 {
			return
		}
		d, ok := parseRetryAfterAt(raw, now)
		if !ok {
			if d != 0 {
				t.Fatalf("parseRetryAfterAt(%q) returned non-zero duration %v with ok=false", raw, d)
			}
			return
		}
		if d < 0 || d > maxRetryAfter {
			t.Fatalf("parseRetryAfterAt(%q) returned out-of-range duration %v", raw, d)
		}
	})
}
