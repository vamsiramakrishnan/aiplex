package retry

import (
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// DefaultMaxRetryAfter is the cap used when a caller passes a non-positive
// maximum to the Retry-After parsers.
const DefaultMaxRetryAfter = 24 * time.Hour

// ParseRetryAfter reads one Retry-After value (RFC 9110 section 10.2.3):
// delay-seconds or an HTTP-date. Fractional seconds are accepted, because
// some providers send them.
//
// ok is false when there is no usable value: empty, negative, NaN, -Inf or
// unparseable. An invalid value is never reported as a zero wait. A date in
// the past is a valid zero wait. A value above max (or +Inf, or a number too
// large to represent) returns (max, true, true), so callers can tell "longer
// than I am willing to wait" from "absent". max <= 0 uses
// DefaultMaxRetryAfter. The result is never negative.
func ParseRetryAfter(value string, now time.Time, max time.Duration) (d time.Duration, ok, capped bool) {
	max = maxOrDefault(max)
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false, false
	}
	if d, ok, capped := parseNumeric(value, time.Second, max); ok {
		return d, true, capped
	}
	t, err := http.ParseTime(value)
	if err != nil {
		return 0, false, false
	}
	d = t.Sub(now)
	if d < 0 {
		d = 0
	}
	if d > max {
		return max, true, true
	}
	return d, true, false
}

// ParseRetryAfterMillis reads a Retry-After-Ms value (milliseconds, sent by
// some OpenAI-compatible providers) with the same rules as ParseRetryAfter.
// HTTP-dates are not accepted.
func ParseRetryAfterMillis(value string, max time.Duration) (d time.Duration, ok, capped bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false, false
	}
	return parseNumeric(value, time.Millisecond, maxOrDefault(max))
}

// FromHeader reads a response's backoff hint: a usable Retry-After-Ms wins,
// otherwise Retry-After. See ParseRetryAfter for ok and capped.
func FromHeader(h http.Header, now time.Time, max time.Duration) (d time.Duration, ok, capped bool) {
	if h == nil {
		return 0, false, false
	}
	if d, ok, capped := ParseRetryAfterMillis(h.Get("Retry-After-Ms"), max); ok {
		return d, true, capped
	}
	return ParseRetryAfter(h.Get("Retry-After"), now, max)
}

// FormatRetryAfter renders d as Retry-After delay-seconds, rounded up so a
// client never retries early. It returns "" for d <= 0: the header should
// then be omitted rather than tell the client to retry at once.
func FormatRetryAfter(d time.Duration) string {
	if d <= 0 {
		return ""
	}
	seconds := int64(d / time.Second)
	if d%time.Second != 0 {
		seconds++
	}
	return strconv.FormatInt(seconds, 10)
}

func maxOrDefault(max time.Duration) time.Duration {
	if max <= 0 {
		return DefaultMaxRetryAfter
	}
	return max
}

func parseNumeric(v string, unit, max time.Duration) (time.Duration, bool, bool) {
	n, err := strconv.ParseFloat(v, 64)
	// ParseFloat returns +Inf and ErrRange for a positive overflow. Treat it
	// as a long hint, never as permission to retry immediately.
	if math.IsInf(n, 1) {
		return max, true, true
	}
	if err != nil || math.IsNaN(n) || n < 0 {
		return 0, false, false
	}
	if n > float64(max)/float64(unit) {
		return max, true, true
	}
	d := time.Duration(math.Ceil(n * float64(unit)))
	if d > max {
		return max, true, true
	}
	return d, true, false
}
