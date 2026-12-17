package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"testing/synctest"
	"time"

	"github.com/spf13/cobra"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func TestListWatchStopsOnCancellation(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{})
	for _, name := range []string{"instances", "agents", "delegations", "denials"} {
		cmd := listCmd()
		cmd.SetArgs([]string{name, "--watch"})
		cmd.SilenceUsage, cmd.SilenceErrors = true, true
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := cmd.ExecuteContext(ctx); !errors.Is(err, context.Canceled) || len(calls) != 0 {
			t.Fatalf("%s requested data after cancellation: %v %v", name, calls, err)
		}
	}

	// Exercise two snapshots and an interrupted wait without real sleeps or
	// outside requests. A progress banner would break either data stream.
	for _, format := range []string{"json", "yaml"} {
		t.Run(format, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				output = format
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var out bytes.Buffer
				cmd := &cobra.Command{}
				cmd.SetContext(ctx)
				cmd.SetOut(&out)
				n := 0
				start := time.Now()
				time.AfterFunc(6*time.Second, cancel)
				err := listSnapshots(cmd, true, func(*aiplex.Client) ([]int, error) {
					n++
					return []int{n}, nil
				}, func(io.Writer, []int) { t.Fatal("rendered a table") })
				want := "[\n  1\n]\n[\n  2\n]\n"
				if format == "yaml" {
					want = "- 1\n---\n- 2\n"
				}
				if !errors.Is(err, context.Canceled) || n != 2 || time.Since(start) != 6*time.Second || out.String() != want {
					t.Fatalf("snapshots=%d elapsed=%s err=%v output=%q", n, time.Since(start), err, out.String())
				}
			})
		})
	}
}

func TestListWatchStopsOnClosedOutput(t *testing.T) {
	old := output
	t.Cleanup(func() { output = old })
	for _, format := range []string{"table", "json", "yaml"} {
		t.Run(format, func(t *testing.T) {
			output = format
			reader, writer := io.Pipe()
			_ = reader.Close()
			defer func() { _ = writer.Close() }()
			cmd := &cobra.Command{}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			cmd.SetContext(ctx)
			cmd.SetOut(writer)
			calls := 0
			err := listSnapshots(cmd, true, func(*aiplex.Client) ([]int, error) {
				calls++
				return []int{1}, nil
			}, func(w io.Writer, _ []int) { _, _ = io.WriteString(w, "one\n") })
			if calls != 1 || err == nil || errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("calls=%d, watch did not propagate a closed writer: %v", calls, err)
			}
		})
	}
}
