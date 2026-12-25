package bubble

import (
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestBubble(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		if Elapsed() != 0 {
			t.Fatalf("a bubble starts at %s", Now())
		}
		Pass(36 * time.Hour)
		if Elapsed() != 36*time.Hour {
			t.Fatal(Elapsed())
		}
	})
}

// What is due when the test wakes up has happened, and so has what follows from it.
func TestPassLetsWhatIsDueFinish(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var finished atomic.Int32
		for range 100 {
			go func() {
				Take(time.Minute)
				go finished.Add(1)
			}()
		}
		Pass(time.Minute)
		if n := finished.Load(); n != 100 || Elapsed() != time.Minute {
			t.Fatalf("%d of 100 have finished after %s", n, Elapsed())
		}
	})
}

func TestRealTimeIsRefused(t *testing.T) {
	for name, f := range map[string]func(){"Now": func() { Now() }, "Elapsed": func() { Elapsed() }, "Take": func() { Take(0) }, "Pass": func() { Pass(0) }} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s works in real time", name)
				}
			}()
			f()
		}()
	}
}
