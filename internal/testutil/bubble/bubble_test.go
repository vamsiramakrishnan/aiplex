package bubble

import (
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

func TestRealTimeIsRefused(t *testing.T) {
	for name, f := range map[string]func(){"Now": func() { Now() }, "Elapsed": func() { Elapsed() }, "Pass": func() { Pass(0) }} {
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
