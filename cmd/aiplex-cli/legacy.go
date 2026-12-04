package main

import (
	"fmt"

	"github.com/spf13/cobra"
)

// legacyNote tells a person, on stderr, that the spelling they used is kept
// for compatibility and names the one to use instead. The command still runs
// exactly as before, and stdout (including -o json output) is unchanged, so
// scripts that use the old spelling keep working.
func legacyNote(cmd *cobra.Command, used, canonical, meaning string) {
	fmt.Fprintf(cmd.ErrOrStderr(), "Note: %s is an older spelling of %s. %s\n", used, canonical, meaning)
}
