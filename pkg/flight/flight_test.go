package flight

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/testutil/bubble"
)

const limit = 10 * time.Second

func nothing() (string, bool) { return "", false }

// answer is what one caller got, and when.
type answer struct {
	value string
	err   error
	after time.Duration
}

// call asks for the key in a goroutine of its own and returns once it waits for the fetch.
func call(ctx context.Context, group *Group[string], fetch func(context.Context) (string, error)) <-chan answer {
	got := make(chan answer, 1)
	go func() {
		value, err := group.Do(ctx, "key", limit, nothing, fetch)
		got <- answer{value, err, bubble.Elapsed()}
	}()
	synctest.Wait()
	return got
}

// after returns a fetch that takes d unless its context ends first.
func after(d time.Duration, value string) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(d):
			return value, nil
		}
	}
}

func TestFetchBelongsToAllItsCallers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var group Group[string]
		leaving, leave := context.WithCancel(t.Context())
		first := call(leaving, &group, after(3*time.Second, "value"))
		second := call(t.Context(), &group, after(0, "a fetch of its own"))
		bubble.Pass(time.Second)
		leave()
		if got := <-first; !errors.Is(got.err, context.Canceled) || got.after != time.Second {
			t.Errorf("the caller that left got %+v", got)
		}
		if got := <-second; got != (answer{"value", nil, 3 * time.Second}) {
			t.Errorf("the caller that stayed got %+v", got)
		}
	})
}

func TestFetchEndsAfterItsLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var group Group[string]
		got := <-call(t.Context(), &group, after(time.Hour, "value"))
		if !errors.Is(got.err, context.DeadlineExceeded) || got.after != limit {
			t.Errorf("got %+v", got)
		}
	})
}

func TestNothingIsFetchedThatArrivedMeanwhile(t *testing.T) {
	var group Group[string]
	looks := 0
	arrives := func() (string, bool) {
		looks++
		return "value", looks > 1
	}
	value, err := group.Do(t.Context(), "key", limit, arrives, func(context.Context) (string, error) {
		return "fetched again", nil
	})
	if value != "value" || err != nil {
		t.Errorf("got %q, %v", value, err)
	}
}

func TestPanicInAFetchIsAnError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var group Group[string]
		breaks := func(context.Context) (string, error) {
			bubble.Take(time.Second)
			panic("broken record")
		}
		first, second := call(t.Context(), &group, breaks), call(t.Context(), &group, breaks)
		for _, got := range []answer{<-first, <-second} {
			if got.err == nil || !strings.Contains(got.err.Error(), "broken record") || got.after != time.Second {
				t.Errorf("got %+v", got)
			}
		}
	})
}

func TestForget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var group Group[string]
		before := call(t.Context(), &group, after(2*time.Second, "before the change"))
		group.Forget("key")
		since := call(t.Context(), &group, after(time.Second, "after the change"))
		if got := <-since; got.value != "after the change" {
			t.Errorf("a caller after Forget got %+v", got)
		}
		if got := <-before; got.value != "before the change" {
			t.Errorf("a caller before Forget got %+v", got)
		}
	})
}
