package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/spf13/cobra"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
	"io"
	"os"
	"strings"
)

func clientsCmd() *cobra.Command {
	command := &cobra.Command{Use: "clients", Short: "Register developer clients and review connection plans"}
	command.AddCommand(&cobra.Command{Use: "profiles", Short: "List supported client profiles", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		result, e := newClient().ListClientProfiles(cmd.Context())
		if e != nil {
			return fmt.Errorf("list client profiles: %w", e)
		}
		if machineOutput() {
			spStructured(cmd, result)
			return nil
		}
		t := newTable(keyCol("PROFILE"), col("NAME"), col("MODES"), col("PROTOCOLS"), wideCol("SURFACE"), wideCol("SOURCES"))
		for _, p := range result {
			t.add(p.ID, p.Name, strings.Join(p.Modes, ","), strings.Join(p.Protocols, ","), p.Surface, strings.Join(p.Sources, " "))
		}
		t.render(cmd.OutOrStdout())
		fmt.Fprintln(cmd.OutOrStdout(), "\nConfiguration for one of them: aiplex connect <access-point> --client <profile>")
		return nil
	}}, &cobra.Command{Use: "list", Short: "List registered clients", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		result, e := newClient().ListClientRegistrations(cmd.Context())
		if e != nil {
			return fmt.Errorf("list client registrations: %w", e)
		}
		if machineOutput() {
			if result == nil {
				result = []aiplex.ClientRegistrationRecord{}
			}
			spStructured(cmd, result)
			return nil
		}
		if len(result) == 0 {
			fmt.Fprintln(cmd.OutOrStdout(), "No client registrations. Register one with: aiplex clients register --file <registration.json>")
			return nil
		}
		t := newTable(keyCol("ID"), col("PROFILE"), col("MODE"), col("PROTOCOL"), wideCol("REVISION"))
		for _, r := range result {
			var reg aiplex.ClientRegistration
			_ = json.Unmarshal(r.Spec, &reg)
			t.add(r.ID, reg.ProfileID, reg.Mode, reg.Protocol, fmt.Sprint(r.Revision))
		}
		t.render(cmd.OutOrStdout())
		return nil
	}}, &cobra.Command{Use: "get <id>", Short: "Show one registered client", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		result, e := newClient().GetClientRegistration(cmd.Context(), args[0])
		if e != nil {
			return e
		}
		if spStructured(cmd, result) {
			return nil
		}
		var reg aiplex.ClientRegistration
		if json.Unmarshal(result.Spec, &reg) != nil {
			printJSON(result)
			return nil
		}
		out := cmd.OutOrStdout()
		fmt.Fprintf(out, "Client registration %s (revision %d)\n", result.ID, result.Revision)
		fmt.Fprintf(out, "  Profile:     %s\n  Mode:        %s\n  Protocol:    %s\n", reg.ProfileID, reg.Mode, reg.Protocol)
		if reg.DestinationRef != "" {
			fmt.Fprintf(out, "  Destination: %s\n", reg.DestinationRef)
		}
		if reg.ModelID != "" {
			fmt.Fprintf(out, "  Model:       %s\n", reg.ModelID)
		}
		if len(reg.AllowedModels) > 0 {
			fmt.Fprintf(out, "  Allowed:     %s\n", strings.Join(reg.AllowedModels, ", "))
		}
		fmt.Fprintf(out, "  Auth:        %s\n  Binding:     %s\n", reg.AuthMode, reg.PrincipalBinding)
		fmt.Fprintf(out, "Full specification: aiplex clients get %s -o json   Configuration: aiplex clients plan %s\n", result.ID, result.ID)
		return nil
	}}, &cobra.Command{Use: "plan <id>", Short: "Render reviewed configuration fragments without applying them", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		result, e := newClient().PlanClientConnection(cmd.Context(), args[0])
		if e != nil {
			return e
		}
		printJSON(result)
		return nil
	}})
	var filename string
	var expected uint64
	put := &cobra.Command{Use: "register", Short: "Create or replace a full client registration", Long: "Creates when --expected-revision is zero; otherwise replaces the full specification at that revision. Omitted fields are removed. The current revision is never fetched automatically.", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if filename == "" {
			return fmt.Errorf("--file required")
		}
		data, e := os.ReadFile(filename)
		if e != nil {
			return e
		}
		var registration aiplex.ClientRegistration
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if e = decoder.Decode(&registration); e != nil {
			return e
		}
		if e = decoder.Decode(new(any)); e != io.EOF {
			return fmt.Errorf("registration file must contain one JSON object")
		}
		result, e := newClient().PutClientRegistration(cmd.Context(), registration, expected)
		if e != nil {
			return e
		}
		printJSON(result)
		return nil
	}}
	put.Flags().StringVarP(&filename, "file", "f", "", "Registration JSON file")
	put.Flags().Uint64Var(&expected, "expected-revision", 0, "Expected revision; zero creates a new registration")
	command.AddCommand(put)
	var deleteRevision uint64
	remove := &cobra.Command{Use: "delete <id>", Short: "Delete a client registration (needs its current revision)", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		return newClient().DeleteClientRegistration(cmd.Context(), args[0], deleteRevision)
	}}
	remove.Flags().Uint64Var(&deleteRevision, "expected-revision", 0, "Required current revision")
	command.AddCommand(remove)
	return command
}
