package deployment

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

func TestDeploymentHelperProcess(t *testing.T) {
	if os.Getenv("AIPLEX_DEPLOYMENT_HELPER") != "1" {
		return
	}
	if os.Getenv("HELPER_MODE") == "wait" {
		<-make(chan struct{})
	}
	if os.Getenv("HELPER_MODE") == "stdin" {
		if _, err := io.Copy(os.Stdout, os.Stdin); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	fmt.Print(strings.Repeat("x", 10000))
	os.Exit(0)
}

func TestExecRunnerWithInput(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := Command{
		Executable: exe, Args: []string{"-test.run=^TestDeploymentHelperProcess$"},
		Env: []string{"AIPLEX_DEPLOYMENT_HELPER=1", "HELPER_MODE=stdin"}, Directory: t.TempDir(), OutputLimit: 4096,
	}
	result, err := (ExecRunner{}).RunWithInput(t.Context(), cmd, []byte("hello world"))
	if err != nil || !result.Started || result.Interrupted || string(result.Stdout) != "hello world" {
		t.Fatalf("stdin round-trip: %v %#v", err, result)
	}
}

func TestExecRunnerBoundsOutputAndCancellation(t *testing.T) {
	exe, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	for _, mode := range []string{"output", "wait"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			result, e := (ExecRunner{}).Run(ctx, Command{Executable: exe, Args: []string{"-test.run=^TestDeploymentHelperProcess$"}, Env: []string{"AIPLEX_DEPLOYMENT_HELPER=1", "HELPER_MODE=" + mode}, Directory: t.TempDir(), OutputLimit: 32})
			if e == nil || !result.Started || !result.Interrupted {
				t.Fatal(e, result)
			}
			if len(result.Stdout)+len(result.Stderr) > 32 {
				t.Fatal("unbounded output")
			}
		})
	}
}
