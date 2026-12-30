package main

import (
	"context"
	"fmt"
	"github.com/spf13/cobra"
	"github.com/vamsiramakrishnan/aiplex/pkg/hooks"
	sdk "github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
	"strings"
)

// Paging bounds for `inspection coverage --routes`: the server's largest page,
// and a stop so that a server that never ends is an error, not a hang.
const (
	routesPageLimit = 500
	routesMaxPages  = 200
)

func inspectionCmd() *cobra.Command {
	root := &cobra.Command{Use: "inspection", Example: "  aiplex inspection coverage", Short: "Inspect managed content inspection capabilities"}
	var routes bool
	coverage := &cobra.Command{Use: "coverage", Example: "  aiplex inspection coverage -o json\n  aiplex inspection coverage --routes", Short: "List Model Armor wire, phase and stream support", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if routes {
				return runRouteCoverage(cmd)
			}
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
		}}
	coverage.Flags().BoolVar(&routes, "routes", false, "List the hooks configured on every stored route instead (operator only)")
	root.AddCommand(coverage)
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

func runRouteCoverage(cmd *cobra.Command) error {
	page, err := allInspectionRoutes(cmd.Context(), newClient())
	if err != nil {
		return err
	}
	if spStructured(cmd, page) {
		return nil
	}
	printRouteCoverage(cmd, page)
	return nil
}

// allInspectionRoutes follows the cursor to the end and merges the pages. Any
// failure returns no routes, so a partial map is never shown as the whole one.
func allInspectionRoutes(ctx context.Context, client *sdk.Client) (*hooks.RoutesPage, error) {
	all := &hooks.RoutesPage{Routes: []hooks.RouteCoverage{}}
	seen := map[string]bool{}
	cursor := ""
	for range routesMaxPages {
		page, err := client.InspectionRoutes(ctx, routesPageLimit, cursor)
		if err != nil {
			return nil, fmt.Errorf("list inspection routes: %w", err)
		}
		all.Routes = append(all.Routes, page.Routes...)
		all.TotalRoutes, all.NotCovered = page.TotalRoutes, page.NotCovered
		if page.NextCursor == "" {
			return all, nil
		}
		if seen[page.NextCursor] {
			return nil, fmt.Errorf("list inspection routes: the server repeated a page cursor; the list is incomplete")
		}
		seen[page.NextCursor] = true
		cursor = page.NextCursor
	}
	return nil, fmt.Errorf("list inspection routes: more than %d pages; the list is incomplete", routesMaxPages)
}

func printRouteCoverage(cmd *cobra.Command, page *hooks.RoutesPage) {
	w := cmd.OutOrStdout()
	t := newTable(keyCol("ROUTE"), keyCol("STATUS"), col("HOOKS"), col("STREAM"), keyCol("FLAGS"))
	uncovered := 0
	for _, r := range page.Routes {
		if r.Status != hooks.RouteStatusRequestAndResponse {
			uncovered++
		}
		names := make([]string, 0, len(r.Hooks)+1)
		for _, h := range r.Hooks {
			names = append(names, h.Name)
		}
		if r.OmittedHooks > 0 {
			names = append(names, fmt.Sprintf("+%d more", r.OmittedHooks))
		}
		t.add(r.Key, r.Status, strings.Join(names, ", "), r.Streaming, strings.Join(r.Flags, ","))
	}
	t.render(w)
	_, _ = fmt.Fprintf(w, "%d of %d routes have no mandatory request and response hook\n", uncovered, len(page.Routes))
	if page.TotalRoutes != len(page.Routes) {
		_, _ = fmt.Fprintf(w, "The server last reported %d routes: the configuration changed while listing. Run the command again.\n", page.TotalRoutes)
	}
	_, _ = fmt.Fprintf(w, "Not listed here: %s\n", strings.Join(page.NotCovered, ", "))
}
