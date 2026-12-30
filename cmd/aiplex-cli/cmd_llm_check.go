package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

const (
	llmCheckSendFlag     = "send-billable-requests"
	llmCheckProbeTimeout = 60 * time.Second
	llmCheckMaxRequests  = 500
)

type llmCheckOptions struct {
	send         bool
	accessPoints []string
	surfaces     []string
	maxRequests  int
}

// llmCheckResult is the reported outcome for one model surface.
type llmCheckResult struct {
	Surface     string `json:"surface"`
	AccessPoint string `json:"access_point,omitempty"`
	Model       string `json:"model,omitempty"`
	Status      string `json:"status"`
	RequestID   string `json:"request_id,omitempty"`
	Detail      string `json:"detail,omitempty"`
}

func llmCheckUsageCmd() *cobra.Command {
	var opts llmCheckOptions
	// The flag has no environment variable, config key or shorthand, so that
	// nothing but the command line can turn billable requests on.
	requireSend := func() error {
		if opts.send {
			return nil
		}
		return newCLIError(exitUsage, "this command sends one real, billable request per model surface; nothing was sent",
			"Add --"+llmCheckSendFlag+" to send them.")
	}
	cmd := &cobra.Command{
		Use:   "check-usage",
		Short: "Check that each model surface still reports token usage (sends billable requests)",
		Long: `Send one small request to each model surface through an access point and read
its usage record, to see that token usage is still recorded.

These are real, billable provider requests, one per surface, and they draw on
quota. Nothing is sent without --send-billable-requests. A surface reached only
by routed, cached or bridged models, or with an unchecked protocol, is reported
as not_checked. The exit code is 0 only when every selected surface is ok.

The token needs an operator role (admin or deployer) and must be admitted by the access point.`,
		Example: "  aiplex llm check-usage --send-billable-requests --access-point team\n" +
			"  aiplex llm check-usage --send-billable-requests --access-point team --surface openai --max-requests 5",
		// Args runs before every pre-run hook, including the module check that
		// calls the server, so a refusal here makes no network call.
		Args: func(cmd *cobra.Command, args []string) error {
			if err := cobra.NoArgs(cmd, args); err != nil {
				return err
			}
			return requireSend()
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := requireSend(); err != nil {
				return err
			}
			return runLLMCheckUsage(cmd, opts)
		},
	}
	cmd.Flags().BoolVar(&opts.send, llmCheckSendFlag, false, "Send real, billable requests (required)")
	cmd.Flags().StringSliceVar(&opts.accessPoints, "access-point", nil, "Access point to send through (required, repeatable)")
	cmd.Flags().StringSliceVar(&opts.surfaces, "surface", nil, "Check only this model surface (repeatable; default all saved surfaces)")
	cmd.Flags().IntVar(&opts.maxRequests, "max-requests", 25, "Send nothing if more requests than this are planned (1-500)")
	_ = cmd.MarkFlagRequired("access-point")
	return cmd
}

func runLLMCheckUsage(cmd *cobra.Command, opts llmCheckOptions) error {
	if opts.maxRequests < 1 || opts.maxRequests > llmCheckMaxRequests {
		return usageError(fmt.Sprintf("--max-requests must be 1 to %d", llmCheckMaxRequests))
	}
	t := resolveTarget()
	c := clientForTarget(t)
	probes, err := llmCheckProbes(cmd.Context(), c, opts)
	if err != nil {
		return err
	}
	planned := 0
	for _, p := range probes {
		if p.Skip == "" {
			planned++
		}
	}
	if planned > opts.maxRequests {
		return newCLIError(exitUsage, fmt.Sprintf("%d requests are planned, more than --max-requests %d; nothing was sent", planned, opts.maxRequests),
			"Raise --max-requests or select surfaces with --surface.")
	}

	results := make([]llmCheckResult, 0, len(probes))
	notOK := 0
	for _, p := range probes {
		r := llmCheckResult{Surface: p.Surface, AccessPoint: p.AccessPoint, Model: p.Model, Status: llmCheckNotChecked, Detail: p.Skip}
		if p.Skip == "" {
			r.Status, r.RequestID, r.Detail = llmSendProbe(cmd.Context(), c, t.Token, p)
		}
		if r.Status != llmCheckOK {
			notOK++
		}
		results = append(results, r)
	}
	printLLMCheck(cmd, results)
	if notOK > 0 {
		return newCLIError(exitError, fmt.Sprintf("%d of %d surfaces did not report usage", notOK, len(results)),
			"The token must be admitted by the access point and able to read its usage records.",
			"To leave out surfaces that cannot be checked, name the others with --surface.")
	}
	return nil
}

// llmCheckProbes reads the saved access points and surfaces and plans the
// probes. It sends no model request.
func llmCheckProbes(ctx context.Context, c *aiplex.Client, opts llmCheckOptions) ([]llmProbe, error) {
	all, err := c.ListAccessPoints(ctx)
	if err != nil {
		return nil, fmt.Errorf("list access points: %w", err)
	}
	var points []aiplex.AccessPointRecord
	for _, id := range opts.accessPoints {
		if !slices.ContainsFunc(all, func(p aiplex.AccessPointRecord) bool { return p.ID == id }) {
			return nil, newCLIError(exitNotFound, fmt.Sprintf("access point %q is not saved; nothing was sent", id))
		}
	}
	for _, p := range all {
		if slices.Contains(opts.accessPoints, p.ID) {
			points = append(points, p)
		}
	}
	surfaces, err := c.ListModelSurfaces(ctx)
	if err != nil {
		return nil, fmt.Errorf("list model surfaces: %w", err)
	}
	probes, err := llmCheckPlan(points, surfaces, opts.surfaces)
	if err != nil {
		return nil, usageError(err.Error())
	}
	if len(probes) == 0 {
		return nil, newCLIError(exitError, "there are no model surfaces to check")
	}
	return probes, nil
}

// llmSendProbe sends the probe exactly once and classifies it from the ledger.
// The detail never holds the token, the body or a provider error body.
func llmSendProbe(parent context.Context, c *aiplex.Client, bearer string, p llmProbe) (status, requestID, detail string) {
	ctx, cancel := context.WithTimeout(parent, llmCheckProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+p.Path, strings.NewReader(string(p.Body)))
	if err != nil {
		return llmCheckFailed, "", "invalid request"
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Content-Type", "application/json")
	// The context bounds the probe; the client's shorter timeout would not.
	hc := *c.HTTPClient
	hc.Timeout = 0
	resp, err := hc.Do(req)
	if err != nil {
		return llmCheckFailed, "", "no response"
	}
	defer func() { _ = resp.Body.Close() }()
	requestID = resp.Header.Get("X-Aiplex-Request-Id")
	if err := aiplex.RefusedRedirect(req.URL, resp); err != nil {
		return llmCheckFailed, requestID, fmt.Sprintf("HTTP %d redirect refused", resp.StatusCode)
	}
	// A read error changes nothing: the ledger record decides.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))

	var record *usageledger.Record
	succeeded := resp.StatusCode >= 200 && resp.StatusCode <= 299
	if succeeded && requestID != "" {
		if found, err := devTryRecord(parent, c, requestID); err == nil {
			record = &found
		}
	}
	status, detail = llmCheckStatus(p.Protocol, resp.StatusCode, record)
	if code := resp.Header.Get(errorcode.Header); !succeeded && errorcode.Valid(code) {
		detail += " " + code
	}
	return status, requestID, detail
}

func printLLMCheck(cmd *cobra.Command, results []llmCheckResult) {
	if spStructured(cmd, results) {
		return
	}
	rows := make([][]string, 0, len(results))
	for _, r := range results {
		rows = append(rows, []string{r.Surface, r.AccessPoint, r.Model, r.Status, r.RequestID, r.Detail})
	}
	printTable([]string{"SURFACE", "ACCESS-POINT", "MODEL", "STATUS", "REQUEST-ID", "DETAIL"}, rows)
}
