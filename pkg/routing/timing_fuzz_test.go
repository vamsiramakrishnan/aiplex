package routing

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func FuzzRetryAfter(f *testing.F) {
	seeds := [][2]string{
		{"", ""},
		{"0", ""},
		{"45", ""},
		{"-5", ""},
		{"9999999999", ""},
		{strings.Repeat("9", 320), ""},
		{"1", strings.Repeat("9", 320)},
		{"NaN", ""},
		{"+Inf", ""},
		{"", "2500"},
		{"", "-1"},
		{"", "9999999999999999"},
		{"Wed, 01 Jan 2999 00:00:00 GMT", ""},
		{"Thu, 01 Jan 1970 00:00:00 GMT", ""},
	}
	for _, s := range seeds {
		f.Add(s[0], s[1])
	}
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	f.Fuzz(func(t *testing.T, retryAfter, retryAfterMs string) {
		if len(retryAfter) > 4096 || len(retryAfterMs) > 4096 {
			return
		}
		h := http.Header{}
		if retryAfter != "" {
			h.Set("Retry-After", retryAfter)
		}
		if retryAfterMs != "" {
			h.Set("Retry-After-Ms", retryAfterMs)
		}
		d, ok, capped := RetryAfter(h, now)
		// Every all-digit value with at least nine significant digits
		// exceeds the day cap even in milliseconds, including values that
		// are too large to represent as a float.
		value := strings.TrimSpace(retryAfterMs)
		if value == "" {
			value = strings.TrimSpace(retryAfter)
		}
		if len(strings.TrimLeft(value, "0")) >= 9 && strings.Trim(value, "0123456789") == "" && (!ok || !capped) {
			t.Fatalf("oversized retry delay %q was ignored or shortened", value)
		}
		if !ok {
			if d != 0 || capped {
				t.Fatalf("RetryAfter(%q, %q) returned (%v, false, %v)", retryAfter, retryAfterMs, d, capped)
			}
			return
		}
		if d < 0 || d > MaxRetryAfterHint {
			t.Fatalf("RetryAfter(%q, %q) returned out-of-range duration %v", retryAfter, retryAfterMs, d)
		}
		if capped && d != MaxRetryAfterHint {
			t.Fatalf("RetryAfter(%q, %q) marked capped=true with duration %v != %v", retryAfter, retryAfterMs, d, MaxRetryAfterHint)
		}
	})
}
