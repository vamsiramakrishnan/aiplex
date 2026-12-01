package quotaplex

import (
	"errors"
	"fmt"
	"math/big"
	"sync"
	"sync/atomic"
	"time"
)

var ErrOutsidePeriod = errors.New("time is outside allocation period")
var ErrUnsupportedPeriod = errors.New("unsupported allocation period")

const maxRollingBuckets = 32

var (
	calendarLocationCache sync.Map
	calendarLocationCount atomic.Int64
)

func loadCalendarLocation(zone string) (*time.Location, error) {
	if cached, ok := calendarLocationCache.Load(zone); ok {
		return cached.(*time.Location), nil
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return nil, err
	}
	if calendarLocationCount.Load() < 1024 {
		if _, loaded := calendarLocationCache.LoadOrStore(zone, loc); !loaded {
			calendarLocationCount.Add(1)
		}
	}
	return loc, nil
}

// Validate accepts only period shapes with a single, explicit interpretation.
func (period Period) Validate() error {
	switch period.Kind {
	case "fixed":
		if !validAccountingTime(period.Start) || !validAccountingTime(period.End) || !period.Start.Before(period.End) || !period.Anchor.IsZero() || period.Duration != 0 || period.Granularity != 0 || period.CalendarUnit != "" || period.TimeZone != "" {
			return fmt.Errorf("fixed period needs only ordered start/end boundaries")
		}
	case "anchored":
		if !validAccountingTime(period.Anchor) || period.Duration <= 0 || !period.Start.IsZero() || !period.End.IsZero() || period.Granularity != 0 || period.CalendarUnit != "" || period.TimeZone != "" {
			return fmt.Errorf("anchored period needs only anchor and positive duration")
		}
		if _, _, err := elapsedWindow(period.Anchor, period.Duration, period.Anchor); err != nil {
			return err
		}
	case "calendar":
		if !period.Start.IsZero() || !period.End.IsZero() || period.Duration != 0 || period.Granularity != 0 {
			return fmt.Errorf("calendar period cannot also declare fixed or elapsed boundaries")
		}
		if _, _, err := calendarWindow(period.Anchor, period.TimeZone, period.CalendarUnit, period.Anchor); err != nil {
			return err
		}
	case "rolling":
		if period.Duration < time.Minute || !period.Start.IsZero() || !period.End.IsZero() || !period.Anchor.IsZero() || period.CalendarUnit != "" || period.TimeZone != "" {
			return fmt.Errorf("rolling period requires duration >= 1m and no fixed, anchor, or calendar fields")
		}
		if _, _, err := rollingGranularity(period); err != nil {
			return err
		}
	default:
		return fmt.Errorf("period %q: %w", period.Kind, ErrUnsupportedPeriod)
	}
	return nil
}

func rollingGranularity(p Period) (time.Duration, int, error) {
	if p.Duration < time.Minute {
		return 0, 0, fmt.Errorf("rolling period duration must be at least 1 minute")
	}
	if p.Granularity == 0 {
		if p.Duration%30 == 0 && p.Duration/30 >= time.Second {
			return p.Duration / 30, 30, nil
		}
		for n := maxRollingBuckets; n >= 1; n-- {
			if p.Duration%time.Duration(n) == 0 && p.Duration/time.Duration(n) >= time.Second {
				return p.Duration / time.Duration(n), n, nil
			}
		}
		return 0, 0, fmt.Errorf("rolling period duration %s cannot be divided into 1..%d buckets of >= 1s", p.Duration, maxRollingBuckets)
	}
	if p.Granularity < time.Second || p.Duration < p.Granularity || p.Duration%p.Granularity != 0 {
		return 0, 0, fmt.Errorf("rolling granularity must be >= 1s and evenly divide duration")
	}
	n := int(p.Duration / p.Granularity)
	if n < 1 || n > maxRollingBuckets {
		return 0, 0, fmt.Errorf("rolling bucket count %d must be between 1 and %d", n, maxRollingBuckets)
	}
	return p.Granularity, n, nil
}

func rollingWindow(p Period, at time.Time) (time.Time, time.Time, error) {
	gran, _, err := rollingGranularity(p)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	utc := at.UTC()
	nanos := new(big.Int).Add(
		new(big.Int).Mul(big.NewInt(utc.Unix()), big.NewInt(int64(time.Second))),
		big.NewInt(int64(utc.Nanosecond())),
	)
	g := big.NewInt(int64(gran))
	rem := new(big.Int)
	_, _ = new(big.Int).QuoRem(nanos, g, rem)
	if rem.Sign() < 0 {
		rem.Add(rem, g)
	}
	endNanos := new(big.Int).Add(new(big.Int).Sub(nanos, rem), g)
	seconds, remainder := new(big.Int), new(big.Int)
	seconds.QuoRem(endNanos, big.NewInt(int64(time.Second)), remainder)
	if !seconds.IsInt64() {
		return time.Time{}, time.Time{}, fmt.Errorf("rolling boundary overflow")
	}
	bucketEnd := time.Unix(seconds.Int64(), remainder.Int64()).UTC()
	if !validAccountingTime(bucketEnd) {
		return time.Time{}, time.Time{}, fmt.Errorf("rolling boundary is not representable")
	}
	start := bucketEnd.Add(-p.Duration).UTC()
	if !validAccountingTime(start) {
		return time.Time{}, time.Time{}, fmt.Errorf("rolling boundary is not representable")
	}
	return start, bucketEnd, nil
}

// Resolve pins a half-open allocation window at admission. Settlement retains
// that window even when it occurs after another period has begun.
func (period Period) Resolve(at time.Time) (Window, error) {
	if err := period.Validate(); err != nil {
		return Window{}, err
	}
	if !validAccountingTime(at) {
		return Window{}, fmt.Errorf("valid accounting time required")
	}
	var start, end time.Time
	var err error
	switch period.Kind {
	case "fixed":
		start, end = period.Start, period.End
		if at.Before(start) || !at.Before(end) {
			return Window{}, ErrOutsidePeriod
		}
	case "anchored":
		start, end, err = elapsedWindow(period.Anchor, period.Duration, at)
	case "calendar":
		start, end, err = calendarWindow(period.Anchor, period.TimeZone, period.CalendarUnit, at)
	case "rolling":
		start, end, err = rollingWindow(period, at)
	}
	if err != nil {
		return Window{}, err
	}
	return Window{Start: start.UTC(), End: end.UTC()}, nil
}

func ResolveWindow(period Period, at time.Time) (Window, error) { return period.Resolve(at) }

func validAccountingTime(at time.Time) bool {
	return !at.IsZero() && at.Year() >= 1 && at.Year() <= 9999
}

func elapsedWindow(anchor time.Time, duration time.Duration, at time.Time) (time.Time, time.Time, error) {
	if !validAccountingTime(anchor) || !validAccountingTime(at) || duration <= 0 {
		return time.Time{}, time.Time{}, fmt.Errorf("valid anchor, time and positive elapsed duration required")
	}
	if at.Before(anchor) {
		return time.Time{}, time.Time{}, ErrOutsidePeriod
	}
	// time.Sub saturates outside time.Duration's approximately 292-year range.
	// Use exact elapsed nanoseconds so long-lived allocation anchors remain valid.
	nanos := func(value time.Time) *big.Int {
		return new(big.Int).Add(new(big.Int).Mul(big.NewInt(value.Unix()), big.NewInt(int64(time.Second))), big.NewInt(int64(value.Nanosecond())))
	}
	a := nanos(anchor)
	d := big.NewInt(int64(duration))
	index := new(big.Int).Quo(new(big.Int).Sub(nanos(at), a), d)
	startNanos := new(big.Int).Add(a, new(big.Int).Mul(index, d))
	endNanos := new(big.Int).Add(startNanos, d)
	fromNanos := func(value *big.Int) (time.Time, error) {
		seconds, remainder := new(big.Int), new(big.Int)
		seconds.QuoRem(value, big.NewInt(int64(time.Second)), remainder)
		if !seconds.IsInt64() {
			return time.Time{}, fmt.Errorf("allocation boundary overflow")
		}
		resolved := time.Unix(seconds.Int64(), remainder.Int64()).UTC()
		if !validAccountingTime(resolved) {
			return time.Time{}, fmt.Errorf("allocation boundary is not representable")
		}
		return resolved, nil
	}
	start, err := fromNanos(startNanos)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	end, err := fromNanos(endNanos)
	return start, end, err
}

// localBoundary refuses civil-time gaps and folds instead of silently choosing
// an offset. They are not supported without an explicit boundary-resolution policy.
func localBoundary(year int, month time.Month, day, hour, minute int, location *time.Location) (time.Time, error) {
	resolved := time.Date(year, month, day, hour, minute, 0, 0, location)
	matches := func(value time.Time) bool {
		local := value.In(location)
		return local.Year() == year && local.Month() == month && local.Day() == day && local.Hour() == hour && local.Minute() == minute && local.Second() == 0 && local.Nanosecond() == 0
	}
	if !validAccountingTime(resolved) || !matches(resolved) {
		return time.Time{}, fmt.Errorf("calendar boundary is an invalid local boundary")
	}
	_, currentOffset := resolved.Zone()
	seen := map[int]bool{currentOffset: true}
	for offHour := -48; offHour <= 48; offHour += 6 {
		_, offset := resolved.Add(time.Duration(offHour) * time.Hour).Zone()
		if seen[offset] {
			continue
		}
		seen[offset] = true
		candidate := resolved.Add(time.Duration(currentOffset-offset) * time.Second)
		if !candidate.Equal(resolved) && matches(candidate) {
			return time.Time{}, fmt.Errorf("calendar boundary is an ambiguous local boundary")
		}
	}
	return resolved, nil
}

func localMidnight(year int, month time.Month, day int, location *time.Location) (time.Time, error) {
	return localBoundary(year, month, day, 0, 0, location)
}

func calendarWindow(anchor time.Time, zone, unit string, at time.Time) (time.Time, time.Time, error) {
	if zone == "" || zone == "Local" {
		return time.Time{}, time.Time{}, fmt.Errorf("explicit stable timezone required")
	}
	location, err := loadCalendarLocation(zone)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("load calendar timezone: %w", err)
	}
	if !validAccountingTime(anchor) || !validAccountingTime(at) {
		return time.Time{}, time.Time{}, fmt.Errorf("valid calendar anchor and time required")
	}
	localAnchor := anchor.In(location)
	if localAnchor.Second() != 0 || localAnchor.Nanosecond() != 0 {
		return time.Time{}, time.Time{}, fmt.Errorf("calendar anchor cannot specify seconds or nanoseconds")
	}
	anchorBoundary, err := localBoundary(localAnchor.Year(), localAnchor.Month(), localAnchor.Day(), localAnchor.Hour(), localAnchor.Minute(), location)
	if err != nil || !anchorBoundary.Equal(anchor) {
		return time.Time{}, time.Time{}, fmt.Errorf("calendar anchor must be an unambiguous local boundary")
	}
	if at.Before(anchor) {
		return time.Time{}, time.Time{}, ErrOutsidePeriod
	}
	local := at.In(location)
	year, month, day := local.Date()
	resetHour, resetMinute := localAnchor.Hour(), localAnchor.Minute()
	var nextYear int
	var nextMonth time.Month
	var nextDay int
	var nextHour, nextMinute int
	switch unit {
	case "hour":
		if localAnchor.Minute() != 0 {
			return time.Time{}, time.Time{}, fmt.Errorf("hourly calendar anchor must align to minute 0")
		}
		resetHour, resetMinute = local.Hour(), 0
		nextYear, nextMonth, nextDay = year, month, day
		nextHour, nextMinute = resetHour+1, 0
		if nextHour >= 24 {
			nextYear, nextMonth, nextDay = time.Date(year, month, day+1, 12, 0, 0, 0, time.UTC).Date()
			nextHour = 0
		}
	case "day":
		candidate, err := localBoundary(year, month, day, resetHour, resetMinute, location)
		if err != nil {
			return time.Time{}, time.Time{}, err
		}
		if at.Before(candidate) {
			year, month, day = time.Date(year, month, day-1, 12, 0, 0, 0, time.UTC).Date()
		}
		nextYear, nextMonth, nextDay = time.Date(year, month, day+1, 12, 0, 0, 0, time.UTC).Date()
		nextHour, nextMinute = resetHour, resetMinute
	case "week":
		delta := (int(local.Weekday()) - int(localAnchor.Weekday()) + 7) % 7
		year, month, day = time.Date(year, month, day-delta, 12, 0, 0, 0, time.UTC).Date()
		candidate, err := localBoundary(year, month, day, resetHour, resetMinute, location)
		if err != nil {
			return time.Time{}, time.Time{}, err
		}
		if at.Before(candidate) {
			year, month, day = time.Date(year, month, day-7, 12, 0, 0, 0, time.UTC).Date()
		}
		nextYear, nextMonth, nextDay = time.Date(year, month, day+7, 12, 0, 0, 0, time.UTC).Date()
		nextHour, nextMinute = resetHour, resetMinute
	case "month":
		anchorDay := localAnchor.Day()
		if anchorDay < 1 || anchorDay > 28 {
			return time.Time{}, time.Time{}, fmt.Errorf("monthly calendar anchor day must be between 1 and 28")
		}
		day = anchorDay
		candidate, err := localBoundary(year, month, day, resetHour, resetMinute, location)
		if err != nil {
			return time.Time{}, time.Time{}, err
		}
		if at.Before(candidate) {
			year, month, day = time.Date(year, month-1, anchorDay, 12, 0, 0, 0, time.UTC).Date()
		}
		nextYear, nextMonth, nextDay = time.Date(year, month+1, anchorDay, 12, 0, 0, 0, time.UTC).Date()
		nextHour, nextMinute = resetHour, resetMinute
	default:
		return time.Time{}, time.Time{}, fmt.Errorf("calendar unit %q: %w", unit, ErrUnsupportedPeriod)
	}
	start, err := localBoundary(year, month, day, resetHour, resetMinute, location)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	end, err := localBoundary(nextYear, nextMonth, nextDay, nextHour, nextMinute, location)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	if at.Before(start) || !at.Before(end) {
		return time.Time{}, time.Time{}, fmt.Errorf("calendar date normalization is unsupported")
	}
	return start.UTC(), end.UTC(), nil
}
