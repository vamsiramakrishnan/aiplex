package wait

import (
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type stubTB struct {
	testing.TB
	failed bool
	msg    string
}

func (s *stubTB) Helper() {}
func (s *stubTB) Fatalf(format string, args ...any) {
	s.failed = true
	s.msg = fmt.Sprintf(format, args...)
}

func TestUntilSucceedsBeforeDeadline(t *testing.T) {
	var ready atomic.Bool
	timer := time.AfterFunc(15*time.Millisecond, func() { ready.Store(true) })
	defer timer.Stop()

	Until(t, time.Second, "flag to flip", ready.Load)
}

func TestUntilFailsOnTimeout(t *testing.T) {
	stub := &stubTB{}
	Until(stub, 20*time.Millisecond, "never ready", func() bool { return false })
	if !stub.failed || !strings.Contains(stub.msg, "never ready") {
		t.Fatalf("expected timeout failure with description, got failed=%v msg=%q", stub.failed, stub.msg)
	}
}

func TestUntilErrReportsLastErrorOnTimeout(t *testing.T) {
	stub := &stubTB{}
	UntilErr(stub, 20*time.Millisecond, "probe ready", func() error {
		return errors.New("still starting")
	})
	if !stub.failed || !strings.Contains(stub.msg, "still starting") {
		t.Fatalf("expected last error in timeout message, got failed=%v msg=%q", stub.failed, stub.msg)
	}
}
