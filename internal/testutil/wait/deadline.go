package wait

import (
	"context"
	"sync"
)

// Deadline returns a context whose deadline passes when the test calls pass: a
// time limit that runs out at an exact point instead of after a wait. The parent
// gives it values, not its cancellation.
func Deadline(parent context.Context) (ctx context.Context, pass func()) {
	d := &deadline{Context: parent, passed: make(chan struct{})}
	return d, sync.OnceFunc(func() { close(d.passed) })
}

type deadline struct {
	context.Context
	passed chan struct{}
}

func (d *deadline) Done() <-chan struct{} { return d.passed }

func (d *deadline) Err() error {
	select {
	case <-d.passed:
		return context.DeadlineExceeded
	default:
		return nil
	}
}
