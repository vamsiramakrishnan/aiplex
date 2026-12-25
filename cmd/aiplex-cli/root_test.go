package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/pkg/cliconfig"
)

// newTestRootCmd is the root command for a test. Its flags are package variables, and so is
// the selected context. The test puts them back when it ends, because the tests run in a
// random order in CI, and many of them run a subcommand without the root command.
func newTestRootCmd(t *testing.T) *cobra.Command {
	t.Helper()
	oldURL, oldToken, oldOutput, oldContext := apiURL, token, output, contextFlag
	oldNoColor, oldDebug, oldOverride := noColorFlag, debug, cliconfig.ContextOverride()
	t.Cleanup(func() {
		apiURL, token, output, contextFlag = oldURL, oldToken, oldOutput, oldContext
		noColorFlag, debug = oldNoColor, oldDebug
		cliconfig.SetContextOverride(oldOverride)
	})
	return newRootCmd()
}

func TestTestsPutGlobalFlagsBack(t *testing.T) {
	files, err := filepath.Glob("*_test.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no test files: %v", err)
	}
	for _, file := range files {
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if file != "root_test.go" && strings.Contains(string(source), "newRootCmd(") {
			t.Errorf("%s calls newRootCmd: use newTestRootCmd(t)", file)
		}
	}
}
