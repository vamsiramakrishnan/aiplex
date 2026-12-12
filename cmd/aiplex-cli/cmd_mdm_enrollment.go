package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/vamsiramakrishnan/aiplex/internal/cliconfig"
	"github.com/vamsiramakrishnan/aiplex/pkg/fleet"
	"github.com/vamsiramakrishnan/aiplex/pkg/mdm"
)

func readEnrollment(cmd *cobra.Command, path string) (mdm.Enrollment, *mdm.Enrollment, error) {
	var input io.Reader = cmd.InOrStdin()
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return mdm.Enrollment{}, nil, err
		}
		defer f.Close()
		input = f
	}
	return mdm.DecodeDevicePayload(input)
}

func mdmEnrollmentCmd(verb, description string) *cobra.Command {
	var bundle, previous, expected, priorDigest string
	cmd := &cobra.Command{Use: verb, Short: description, Example: "  aiplex mdm " + verb + " --bundle enrollment.json", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if bundle == "" || (bundle == "-" && previous == "-") {
			return usageError("give --bundle a file or stdin; only one bundle can use stdin")
		}
		desired, baseline, err := readEnrollment(cmd, bundle)
		if err != nil {
			return err
		}
		if previous != "" {
			if baseline != nil {
				return usageError("the transition already includes its approved previous enrollment")
			}
			v, prior, err := readEnrollment(cmd, previous)
			if err != nil {
				return err
			}
			if prior != nil {
				return usageError("--previous needs one enrollment, not a transition")
			}
			baseline = &v
		}
		// Use Changed so a missing environment variable cannot silently
		// disable the digest check. The baseline authorizes replacements
		// and removals, so a transition must pin both enrollments.
		if cmd.Flags().Changed("expect-digest") || cmd.Flags().Changed("expect-previous-digest") {
			if !fleet.ValidDigest(expected) {
				return usageError("--expect-digest needs the approved 64-character lowercase SHA-256")
			}
			if baseline == nil && cmd.Flags().Changed("expect-previous-digest") {
				return usageError("--expect-previous-digest requires a transition or --previous")
			}
			if baseline != nil && !fleet.ValidDigest(priorDigest) {
				return usageError("pin the approved baseline with --expect-previous-digest for this transition")
			}
			if mdm.Digest(desired) != expected || (baseline != nil && mdm.Digest(*baseline) != priorDigest) {
				return newCLIError(exitConflict, "enrollment digest differs from the approved rollout", "Nothing changed. Check the OS, rollout direction and approved files.")
			}
		}
		result, err := mdm.Reconcile(cmd.Context(), desired, baseline, verb == "apply")
		if err != nil {
			return err
		}
		if !printStructured(cmd, result) {
			fmt.Fprintln(cmd.OutOrStdout(), "Bundle SHA-256:", result.Digest)
			t := newTable(keyCol("FILE"), col("ACTION"))
			for _, f := range result.Files {
				t.add(f.Path, f.Action)
			}
			t.render(cmd.OutOrStdout())
		}
		if result.Has("conflict") {
			return newCLIError(exitConflict, "existing files differ from the approved baseline", "Review the conflicting files with their owner before rolling out this bundle.")
		}
		if verb == "verify" && (result.Has("install") || result.Has("replace") || result.Has("remove")) {
			return newCLIError(exitConflict, "managed files differ from the desired bundle")
		}
		return nil
	}}
	cmd.Flags().StringVar(&bundle, "bundle", "", "Enrollment JSON from mdm export, or - for stdin")
	cmd.Flags().StringVar(&previous, "previous", "", "Previously approved enrollment JSON for upgrades, removals or rollback")
	cmd.Flags().StringVar(&expected, "expect-digest", "", "Require the approved SHA-256 of the desired enrollment before inspecting or changing files")
	cmd.Flags().StringVar(&priorDigest, "expect-previous-digest", "", "Pin the previous SHA-256 as well when checking a transition")
	return cmd
}

// userContextCheck is the result of comparing a developer's effective CLI
// context and URL with an enrollment bundle.
type userContextCheck struct {
	Context string // the context name the bundle expects
	Named   bool   // the developer's context of that name has the bundle's URL
	Active  bool   // the active context and effective URL are the bundle's
	Source  string // where the effective URL came from, as targetURL names it
}

// checkUserContext compares the developer's effective endpoint with the
// bundle, without reading or refreshing credentials or sending a request.
func checkUserContext(spec mdm.Enrollment) (userContextCheck, error) {
	if err := spec.CheckWorkstationOS(); err != nil {
		return userContextCheck{}, err
	}
	name, endpoint, err := spec.ManagedContext()
	if err != nil {
		return userContextCheck{}, err
	}
	restore := cliconfig.SetReadOnly()
	defer restore()
	cfg, err := cliconfig.Load()
	if err != nil {
		return userContextCheck{}, err
	}
	named := cfg.Contexts[name]
	namedOK := named != nil && strings.TrimRight(named.URL, "/") == strings.TrimRight(endpoint, "/")
	selected, _ := cfg.Current()
	activeURL, source := targetURL(selected, cfg.CurrentContext)
	matches := strings.TrimRight(activeURL, "/") == strings.TrimRight(endpoint, "/") && cfg.CurrentContext == name
	return userContextCheck{Context: name, Named: namedOK, Active: matches, Source: source}, nil
}

// Run as the developer. URL and context selection are checked without reading or
// refreshing credentials or sending a request to either endpoint.
func mdmVerifyUserCmd() *cobra.Command {
	var bundle string
	cmd := &cobra.Command{Use: "verify-user", Example: "  aiplex mdm verify-user --bundle enrollment.json", Short: "Check this developer's effective CLI endpoint against enrollment", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if bundle == "" {
			return usageError("--bundle is required")
		}
		spec, _, err := readEnrollment(cmd, bundle)
		if err != nil {
			return err
		}
		check, err := checkUserContext(spec)
		if err != nil {
			return err
		}
		name, namedOK, matches, source := check.Context, check.Named, check.Active, check.Source
		report := struct {
			Context string `json:"expected_context"`
			Named   bool   `json:"named_context_matches"`
			Active  bool   `json:"active_context_matches"`
			Source  string `json:"url_source"`
		}{name, namedOK, matches, source}
		if !printStructured(cmd, report) {
			fmt.Fprintf(cmd.OutOrStdout(), "Enterprise context %s matches installed profile: %t\nActive context and URL match: %t (%s)\n", name, namedOK, matches, source)
		}
		if !namedOK || !matches {
			return newCLIError(exitConflict, "the developer's effective context differs from enrollment", "Inspect the local context and URL overrides before signing in.")
		}
		return nil
	}}
	cmd.Flags().StringVar(&bundle, "bundle", "", "Enrollment JSON from mdm export, or - for stdin")
	return cmd
}
