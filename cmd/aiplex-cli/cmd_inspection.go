package main

import (
	"fmt"
	"github.com/spf13/cobra"
	sdk "github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
	"strings"
)

func inspectionCmd() *cobra.Command {
	root := &cobra.Command{Use: "inspection", Example: "  aiplex inspection coverage", Short: "Inspect managed content inspection capabilities"}
	root.AddCommand(&cobra.Command{Use: "coverage", Example: "  aiplex inspection coverage -o json", Short: "List Model Armor wire, phase and stream support", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := newClient().InspectionCoverage(cmd.Context())
			if err != nil {
				return err
			}
			if printStructured(cmd, c) {
				return nil
			}
			t := newTable(keyCol("WIRE"), col("REQUEST"), col("RESPONSE"), col("STREAM"))
			for _, w := range c.Wires {
				t.add(w.Wire, w.Request, w.Response, w.Stream)
			}
			t.render(cmd.OutOrStdout())
			return nil
		}})
	var target sdk.InspectionTarget
	preview := &cobra.Command{Use: "preview", Short: "Show effective hooks for a stored route", Example: "  aiplex inspection preview --access-point ide --model gemini", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		v, err := newClient().PreviewInspection(cmd.Context(), target)
		if err != nil {
			return err
		}
		if printStructured(cmd, v) {
			return nil
		}
		w := cmd.OutOrStdout()
		fmt.Fprintf(w, "Stream policy %s, non-text policy %s\n", v.Streaming, v.NonText)
		if len(v.Hooks) == 0 {
			fmt.Fprintln(w, "No configured hook matches this route.")
			return nil
		}
		t := newTable(keyCol("HOOK"), col("REVISION"), col("TYPE"), col("PHASES"), col("UNINSPECTABLE"), col("FAIL OPEN"))
		for _, h := range v.Hooks {
			t.add(h.Name, fmt.Sprint(h.Revision), h.Type, strings.Join(h.Phases, ","), h.OnUninspectable, fmt.Sprint(h.FailOpen))
		}
		t.render(w)
		return nil
	}}
	preview.Flags().StringVar(&target.AccessPoint, "access-point", "", "Access point serving the model or connection")
	preview.Flags().StringVar(&target.Model, "model", "", "Client-facing model on the access point")
	preview.Flags().StringVar(&target.Surface, "surface", "", "Direct model surface")
	preview.Flags().StringVar(&target.Connection, "connection", "", "Tool connection")
	root.AddCommand(preview)
	return root
}
