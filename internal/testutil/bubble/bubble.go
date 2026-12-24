// Package bubble is the clock of tests that run in a synctest bubble. Hours
// pass at once there, and "nothing more happens" is certain instead of likely.
// Its functions panic outside a bubble, where a test would wait for real and
// depend on the day it runs.
package bubble

import "time"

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

// Pass lets d go by.
func Pass(d time.Duration) {
	_ = Now()
	time.Sleep(d)
}
