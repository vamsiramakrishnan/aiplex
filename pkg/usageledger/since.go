package usageledger

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var durationUnitPattern = regexp.MustCompile(`^(\d+)([smhdw])$`)

var durationUnits = map[string]time.Duration{
	"s": time.Second,
	"m": time.Minute,
	"h": time.Hour,
	"d": 24 * time.Hour,
	"w": 7 * 24 * time.Hour,
}

// ParseSinceOptions configures shared relative duration / RFC3339 timestamp parsing.
type ParseSinceOptions struct {
	DefaultRaw      string
	DefaultDuration time.Duration
	AllowEmpty      bool
	AllowAllUnits   bool // Accept s/m/h/d/w integers in addition to Go durations (else d + Go durations).
	MaxWindow       time.Duration
	RejectFuture    bool
	RFC3339Layout   string // Defaults to time.RFC3339Nano when empty.
	UTC             bool
}

// ParseSince parses a relative duration (like "24h" or "7d") or an RFC3339
// timestamp measured against now, rejecting integer multiplication overflows
// before constructing time.Duration values.
func ParseSince(raw string, now time.Time, opts ParseSinceOptions) (time.Time, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		if opts.AllowEmpty {
			return time.Time{}, nil
		}
		if opts.DefaultDuration > 0 {
			d := opts.DefaultDuration
			if opts.MaxWindow > 0 && d > opts.MaxWindow {
				d = opts.MaxWindow
			}
			t := now.Add(-d)
			if opts.UTC {
				t = t.UTC()
			}
			return t, nil
		}
		v = opts.DefaultRaw
	}
	layout := opts.RFC3339Layout
	if layout == "" {
		layout = time.RFC3339Nano
	}

	if d, ok, err := parseBoundedRelativeDuration(v, opts.AllowAllUnits); ok {
		if err != nil {
			return time.Time{}, err
		}
		if opts.MaxWindow > 0 && d > opts.MaxWindow {
			return time.Time{}, fmt.Errorf("since is beyond the %d day ledger retention", int(opts.MaxWindow.Hours()/24))
		}
		t := now.Add(-d)
		if opts.UTC {
			t = t.UTC()
		}
		return t, nil
	}

	if d, err := time.ParseDuration(v); err == nil {
		if d <= 0 {
			return time.Time{}, fmt.Errorf("duration %q must be positive", v)
		}
		if opts.MaxWindow > 0 && d > opts.MaxWindow {
			return time.Time{}, fmt.Errorf("since is beyond the %d day ledger retention", int(opts.MaxWindow.Hours()/24))
		}
		t := now.Add(-d)
		if opts.UTC {
			t = t.UTC()
		}
		return t, nil
	}

	t, err := time.Parse(layout, v)
	if err != nil {
		return time.Time{}, fmt.Errorf("since %q must be a positive duration like 24h or 7d, or an RFC3339 timestamp", v)
	}
	if opts.UTC {
		t = t.UTC()
	}
	if opts.RejectFuture && t.After(now) {
		return time.Time{}, fmt.Errorf("since must not be in the future")
	}
	if opts.MaxWindow > 0 && now.Sub(t) > opts.MaxWindow {
		return time.Time{}, fmt.Errorf("since is beyond the %d day ledger retention", int(opts.MaxWindow.Hours()/24))
	}
	return t, nil
}

func parseBoundedRelativeDuration(v string, allowAllUnits bool) (time.Duration, bool, error) {
	if allowAllUnits {
		if m := durationUnitPattern.FindStringSubmatch(v); m != nil {
			n, err := strconv.ParseInt(m[1], 10, 64)
			unit := durationUnits[m[2]]
			if err != nil || n <= 0 || unit <= 0 || n > math.MaxInt64/int64(unit) {
				return 0, true, fmt.Errorf("duration %q must be positive and fit in range", v)
			}
			return time.Duration(n) * unit, true, nil
		}
		return 0, false, nil
	}
	if numStr, ok := strings.CutSuffix(v, "d"); ok {
		days, err := strconv.ParseInt(numStr, 10, 64)
		const dayNS = int64(24 * time.Hour)
		if err != nil || days <= 0 || days > math.MaxInt64/dayNS {
			return 0, true, fmt.Errorf("duration %q must be a positive day count within range", v)
		}
		return time.Duration(days) * 24 * time.Hour, true, nil
	}
	return 0, false, nil
}
