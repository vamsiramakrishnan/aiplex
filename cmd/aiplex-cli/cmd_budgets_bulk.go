package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

type bulkAdjustFlags struct {
	file             string
	dryRun           bool
	idempotencyKey   string
	mode             string
	unit             string
	currency         string
	window           string
	model            string
	expiresAt        string
	expiresInSeconds int64
	reason           string
}

func budgetsBulkAdjustCmd() *cobra.Command {
	var bf bulkAdjustFlags
	cmd := &cobra.Command{
		Use:   "bulk-adjust <budget-id>",
		Short: "Validate or apply up to 20,000 per-principal budget adjustments",
		Long: `Submit a batch of up to 20,000 per-principal or per-scope budget adjustments
from a JSON or YAML file. Accepts either a full bulk adjustment object or a raw
list of items combined with flags. Use --dry-run to validate every row without
changing counters.`,
		Example: `  aiplex budgets bulk-adjust seat-default --file adjustments.yaml --mode top_up --unit cost --currency USD --dry-run
  aiplex budgets bulk-adjust seat-default -f adjustments.json --mode override_limit --unit cost --currency USD --idempotency-key batch-2026-12`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runBudgetsBulkAdjust(cmd, args[0], bf)
		},
	}
	fl := cmd.Flags()
	fl.StringVarP(&bf.file, "file", "f", "", "JSON or YAML bulk adjustments file, or - for stdin")
	fl.BoolVar(&bf.dryRun, "dry-run", false, "Validate all rows without applying changes")
	fl.StringVar(&bf.idempotencyKey, "idempotency-key", "", "Idempotency key (auto-generated if omitted)")
	fl.StringVar(&bf.mode, "mode", "", "Adjustment mode: top_up or override_limit")
	fl.StringVar(&bf.unit, "unit", "", "Budget unit: cost, tokens, or requests")
	fl.StringVar(&bf.currency, "currency", "", "ISO currency code for cost adjustments (e.g. USD)")
	fl.StringVar(&bf.window, "window", "", "Target window ID for multi-window budgets")
	fl.StringVar(&bf.model, "model", "", "Optional model selector")
	fl.StringVar(&bf.expiresAt, "expires-at", "", "RFC3339 expiration timestamp for top-ups")
	fl.Int64Var(&bf.expiresInSeconds, "expires-in-seconds", 0, "Top-up lifetime in seconds")
	fl.StringVar(&bf.reason, "reason", "", "Optional audit reason")
	return cmd
}

func runBudgetsBulkAdjust(cmd *cobra.Command, budgetID string, bf bulkAdjustFlags) error {
	if strings.TrimSpace(bf.file) == "" {
		return usageError("--file is required (JSON or YAML bulk adjustments file, or - for stdin)")
	}
	raw, err := spReadSpecMax(bf.file, cmd.InOrStdin(), 16<<20)
	if err != nil {
		return usageError(err.Error())
	}
	req, err := decodeBulkAdjustPayload(raw)
	if err != nil {
		return err
	}
	if err := applyBulkAdjustFlagOverrides(cmd, &req, bf); err != nil {
		return err
	}
	if strings.TrimSpace(req.IdempotencyKey) == "" {
		req.IdempotencyKey = randomBulkIdempotencyKey()
	}
	if strings.TrimSpace(req.Mode) == "" {
		return usageError("--mode is required (top_up or override_limit)")
	}
	if strings.TrimSpace(req.Unit) == "" {
		return usageError("--unit is required (cost, tokens, or requests)")
	}
	if len(req.Items) == 0 {
		return usageError("bulk adjustment items must not be empty")
	}

	resp, err := newClient().BulkBudgetAdjustments(cmd.Context(), budgetID, req)
	if err != nil {
		return spExplain("bulk adjust budget", err)
	}
	if spStructured(cmd, resp) {
		return nil
	}
	renderBulkAdjustmentResponse(cmd, resp)
	return nil
}

func decodeBulkAdjustPayload(raw []byte) (aiplex.BulkAdjustmentRequest, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		var items []aiplex.BulkAdjustmentItem
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&items); err != nil {
			return aiplex.BulkAdjustmentRequest{}, usageError("invalid bulk adjustments list: " + err.Error())
		}
		return aiplex.BulkAdjustmentRequest{Items: items}, nil
	}
	var req aiplex.BulkAdjustmentRequest
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return aiplex.BulkAdjustmentRequest{}, usageError("invalid bulk adjustments payload: " + err.Error())
	}
	return req, nil
}

func applyBulkAdjustFlagOverrides(cmd *cobra.Command, req *aiplex.BulkAdjustmentRequest, bf bulkAdjustFlags) error {
	fl := cmd.Flags()
	if fl.Changed("dry-run") {
		req.DryRun = bf.dryRun
	}
	if fl.Changed("idempotency-key") {
		req.IdempotencyKey = strings.TrimSpace(bf.idempotencyKey)
	}
	if fl.Changed("mode") {
		req.Mode = strings.TrimSpace(bf.mode)
	}
	if fl.Changed("unit") {
		req.Unit = strings.TrimSpace(bf.unit)
	}
	if fl.Changed("currency") {
		req.Currency = strings.TrimSpace(bf.currency)
	}
	if fl.Changed("window") {
		req.WindowID = strings.TrimSpace(bf.window)
	}
	if fl.Changed("model") {
		req.Model = strings.TrimSpace(bf.model)
	}
	if fl.Changed("reason") {
		req.Reason = strings.TrimSpace(bf.reason)
	}
	if fl.Changed("expires-at") && fl.Changed("expires-in-seconds") {
		return usageError("specify at most one of --expires-at or --expires-in-seconds")
	}
	if fl.Changed("expires-at") {
		t, err := time.Parse(time.RFC3339, strings.TrimSpace(bf.expiresAt))
		if err != nil {
			return usageError(fmt.Sprintf("invalid --expires-at: %v", err))
		}
		utc := t.UTC()
		req.ExpiresAt = &utc
		req.ExpiresInSeconds = 0
	}
	if fl.Changed("expires-in-seconds") {
		if bf.expiresInSeconds <= 0 {
			return usageError("--expires-in-seconds must be positive")
		}
		req.ExpiresInSeconds = bf.expiresInSeconds
		req.ExpiresAt = nil
	}
	return nil
}

func randomBulkIdempotencyKey() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err == nil {
		return "cli-" + hex.EncodeToString(b[:])
	}
	return fmt.Sprintf("cli-%d", time.Now().UTC().UnixNano())
}

func renderBulkAdjustmentResponse(cmd *cobra.Command, resp *aiplex.BulkAdjustmentResponse) {
	out := cmd.OutOrStdout()
	modeLabel := "Applied"
	if resp.DryRun {
		modeLabel = "Validated (dry-run)"
	}
	replayNote := ""
	if resp.Replayed {
		replayNote = " [replayed]"
	}
	_, _ = fmt.Fprintf(out, "%s bulk adjustments on %s (run %s%s): total=%d applied=%d failed=%d valid=%d invalid=%d\n",
		modeLabel, resp.BudgetID, resp.ID, replayNote, resp.Total, resp.Applied, resp.Failed, resp.Valid, resp.Invalid)
	if resp.ResultsTruncated {
		_, _ = fmt.Fprintln(out, "NOTE: per-row results truncated at server preview bound; use -o json or smaller batches if needed.")
	}
	if len(resp.Results) > 0 && (wideOutput() || resp.Failed > 0 || resp.Invalid > 0) {
		rows := make([][]string, 0, len(resp.Results))
		for _, r := range resp.Results {
			rows = append(rows, []string{
				fmt.Sprintf("%d", r.Row),
				spDash(r.ScopeKey),
				spDash(r.Mode),
				spDash(r.Amount),
				r.Status,
				spDash(r.Error),
			})
		}
		spTable(out, []string{"ROW", "SCOPE", "MODE", "AMOUNT", "STATUS", "ERROR"}, rows)
	}
}
