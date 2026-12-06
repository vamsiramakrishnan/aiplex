// Package wait provides deadline-bounded polling helpers so tests do not rely
// on fixed time.Sleep waits.
package wait

import (
	"testing"
	"time"
)

const (
	initialPollInterval = 5 * time.Millisecond
	maxPollInterval     = 50 * time.Millisecond
)

// Until polls cond until it returns true or timeout elapses. It fails t with
// desc when the deadline expires.
func Until(t testing.TB, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	if cond() {
		return
	}
	if timeout <= 0 {
		t.Fatalf("condition not met immediately: %s", desc)
		return
	}
	deadline := time.Now().Add(timeout)
	interval := initialPollInterval
	timer := time.NewTimer(interval)
	defer timer.Stop()

	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			t.Fatalf("timed out after %s waiting for %s", timeout, desc)
			return
		}
		waitFor := interval
		if waitFor > remaining {
			waitFor = remaining
		}
		timer.Reset(waitFor)
		<-timer.C
		if cond() {
			return
		}
		if interval < maxPollInterval {
			interval *= 2
			if interval > maxPollInterval {
				interval = maxPollInterval
			}
		}
	}
}

// UntilErr polls cond until it returns a nil error or timeout elapses. It fails
// t with desc and the last returned error when the deadline expires.
func UntilErr(t testing.TB, timeout time.Duration, desc string, cond func() error) {
	t.Helper()
	lastErr := cond()
	if lastErr == nil {
		return
	}
	if timeout <= 0 {
		t.Fatalf("condition not met immediately (%s): %v", desc, lastErr)
		return
	}
	deadline := time.Now().Add(timeout)
	interval := initialPollInterval
	timer := time.NewTimer(interval)
	defer timer.Stop()

	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			t.Fatalf("timed out after %s waiting for %s (last error: %v)", timeout, desc, lastErr)
			return
		}
		waitFor := interval
		if waitFor > remaining {
			waitFor = remaining
		}
		timer.Reset(waitFor)
		<-timer.C
		lastErr = cond()
		if lastErr == nil {
			return
		}
		if interval < maxPollInterval {
			interval *= 2
			if interval > maxPollInterval {
				interval = maxPollInterval
			}
		}
	}
}
