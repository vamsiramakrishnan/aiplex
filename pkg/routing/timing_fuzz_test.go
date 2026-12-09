package routing

import (
	"net/http"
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
