// Package bubble is the clock of tests that run in a synctest bubble. Hours
// pass at once there, and "nothing more happens" is certain instead of likely.
// Its functions panic outside a bubble, where a test would wait for real and
// depend on the day it runs.
package bubble

import (
	"testing/synctest"
	"time"
)

// Start is when every bubble starts.
var Start = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

// Now returns the time in the bubble.
func Now() time.Time {
	now := time.Now()
	if now.Year() > 2020 {
		panic("bubble: this test does not run in a synctest bubble")
	}
	return now
}

// Elapsed returns how much time has passed in the bubble.
func Elapsed() time.Duration { return Now().Sub(Start) }

// Take is for fakes and for goroutines beside the test: their work takes d.
func Take(d time.Duration) {
	_ = Now()
	time.Sleep(d)
}

// Pass is for the test itself. It lets d go by and then lets everything finish
// that was due by now. Timers that fire at the same moment as the test wakes up
// would run beside it otherwise, and the scheduler would decide what the test
// sees.
func Pass(d time.Duration) {
	Take(d)
	synctest.Wait()
}
