package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/retry"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

const (
	// bulkAdjustPartRows is how many rows one request carries. Their results
	// take about 300 bytes each, so they fit the 512 KiB of results the API keeps
	// and a repeated request still names the rows that failed.
	bulkAdjustPartRows = 1000
	maxBulkKeyBytes    = 128 // the API's limit on idempotency_key

	bulkKeyTaken   = "IDEMPOTENCY_CONFLICT"    // another request used the key
	bulkRunPending = "BULK_ADJUSTMENT_PENDING" // this one did, and has no result yet
)

// bulkAdjustRetry outlasts a rolling restart of the API, which drains
// requests for up to 25 s. Repeating a request is safe: the API applies a key
// once and answers a repeat with the first result.
var bulkAdjustRetry = retry.Policy{
	Backoff:     retry.Backoff{Base: 500 * time.Millisecond, Max: 5 * time.Second},
	MaxAttempts: math.MaxInt,
	MaxElapsed:  time.Minute,
}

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
		Short: "Validate or apply per-principal budget adjustments from a file",
		Long: `Apply per-principal or per-scope budget adjustments from a JSON or YAML file of
up to 16 MiB. The file is either a full bulk adjustment object or a plain list
of items combined with flags. Use --dry-run to validate every row without
changing anything.

The command sends 1,000 rows per request, in file order, and stops at the first
request without a definite answer. To continue, run the same command with the
same --idempotency-key: rows that were applied are not applied again. The key is
printed before the first request. Never reuse a key for other rows. If the API's
rate limit is reached, the command says how long it waits and goes on.

A file with two rows for one scope is refused. Only top-ups can repeat a scope,
if every row for it has its own entry_id.

Rows count from 0. The command exits with 1 if any row was not applied or, in a
dry run, is not valid.`,
		Example: `  aiplex budgets bulk-adjust seat-default --file adjustments.yaml --mode top_up --unit cost --currency USD --expires-in-seconds 86400 --dry-run
  aiplex budgets bulk-adjust seat-default -f adjustments.json --mode override_limit --unit cost --currency USD --idempotency-key batch-2026-12`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runBudgetsBulkAdjust(cmd, args[0], bf)
		},
	}
	fl := cmd.Flags()
	fl.StringVarP(&bf.file, "file", "f", "", "JSON or YAML bulk adjustments file, or - for stdin")
	fl.BoolVar(&bf.dryRun, "dry-run", false, "Validate all rows without applying changes")
	fl.StringVar(&bf.idempotencyKey, "idempotency-key", "", "Names this set of rows, so that a repeat applies nothing twice (generated and printed if omitted)")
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
	req, err := readBulkAdjustRequest(cmd, bf)
	if err != nil {
		return err
	}
	parts := splitBulkAdjust(req)
	if last := parts[len(parts)-1].IdempotencyKey; len(last) > maxBulkKeyBytes {
		return usageError(fmt.Sprintf("the idempotency key is too long: %d rows need one of at most %d bytes",
			len(req.Items), maxBulkKeyBytes-(len(last)-len(req.IdempotencyKey))))
	}
	if err := refuseRepeatedBulkRows(req); err != nil {
		return err
	}
	if !req.DryRun {
		cmd.PrintErrf("Idempotency key: %s\n", req.IdempotencyKey)
	}
	if req.Mode == budgets.AdjustmentModeTopUp && req.ExpiresAt == nil && req.ExpiresInSeconds == 0 {
		cmd.PrintErrln("These top-ups have no expiry. They count in every window until they are removed.")
	}

	run := bulkAdjustRun{cmd: cmd, client: pacedClient(cmd), budgetID: budgetID, file: req}
	sum, stop := run.sendAll(parts)
	if sum.BudgetID != "" {
		sum.IdempotencyKey, sum.Total = req.IdempotencyKey, len(req.Items)
		if !spStructured(cmd, sum) {
			renderBulkAdjustmentResponse(cmd, &sum)
		}
	}
	if stop != nil || sum.Failed == 0 {
		return stop
	}
	outcome, hints := "were not applied", []string{"Correct those rows and run only them, under a new --idempotency-key."}
	if sum.DryRun {
		outcome = "are not valid"
		if sum.Applied == 0 {
			hints = nil // once corrected, the whole file can run
		}
	}
	return newCLIError(exitError, fmt.Sprintf("%d of %d rows %s", sum.Failed, sum.Total, outcome), hints...)
}

func readBulkAdjustRequest(cmd *cobra.Command, bf bulkAdjustFlags) (aiplex.BulkAdjustmentRequest, error) {
	var req aiplex.BulkAdjustmentRequest
	if strings.TrimSpace(bf.file) == "" {
		return req, usageError("--file is required (JSON or YAML bulk adjustments file, or - for stdin)")
	}
	raw, err := spReadSpecMax(bf.file, cmd.InOrStdin(), 16<<20)
	if err != nil {
		return req, usageError(err.Error())
	}
	if req, err = decodeBulkAdjustPayload(raw); err != nil {
		return req, err
	}
	if err := applyBulkAdjustFlagOverrides(cmd, &req, bf); err != nil {
		return req, err
	}
	if strings.TrimSpace(req.IdempotencyKey) == "" {
		req.IdempotencyKey = randomBulkIdempotencyKey()
	}
	if strings.TrimSpace(req.Mode) == "" {
		return req, usageError("--mode is required (top_up or override_limit)")
	}
	if strings.TrimSpace(req.Unit) == "" {
		return req, usageError("--unit is required (cost, tokens, or requests)")
	}
	if len(req.Items) == 0 {
		return req, usageError("bulk adjustment items must not be empty")
	}
	return req, nil
}

// refuseRepeatedBulkRows applies the API's rule about repeated scopes to the
// whole file. The API sees only one part of it at a time.
func refuseRepeatedBulkRows(req aiplex.BulkAdjustmentRequest) error {
	rows := make([]budgets.BulkRow, len(req.Items))
	for i, it := range req.Items {
		rows[i] = budgets.BulkRow{Scope: bulkRowScope(it), EntryID: strings.TrimSpace(it.EntryID)}
	}
	repeated := budgets.RepeatedBulkRows(req.Mode, rows)
	if len(repeated) == 0 {
		return nil
	}
	const shown = 10
	var hints []string
	for _, i := range slices.Sorted(maps.Keys(repeated)) {
		if len(hints) == shown {
			hints = append(hints, fmt.Sprintf("And %d more.", len(repeated)-shown))
			break
		}
		hints = append(hints, fmt.Sprintf("Rows %d and %d are both for %q.", repeated[i], i, rows[i].Scope))
	}
	if req.Mode == budgets.AdjustmentModeTopUp {
		hints = append(hints, "To give someone two top-ups, set a different entry_id in each row.")
	}
	return usageError("the file has more than one row for a scope; nothing was sent", hints...)
}

// bulkRowScope is the scope of a row without its prefix, which a file can leave
// out.
func bulkRowScope(it aiplex.BulkAdjustmentItem) string {
	scope := strings.TrimSpace(it.ScopeKey)
	if scope == "" {
		scope = strings.TrimSpace(it.PrincipalID)
	}
	if id, ok := strings.CutPrefix(scope, "principal:"); ok {
		return id
	}
	return strings.TrimPrefix(scope, "actor:")
}

// splitBulkAdjust cuts a request into parts of bulkAdjustPartRows. A part's
// key must not depend on how many parts there are: a longer file under the
// same key would then be granted again instead of refused.
func splitBulkAdjust(req aiplex.BulkAdjustmentRequest) []aiplex.BulkAdjustmentRequest {
	var parts []aiplex.BulkAdjustmentRequest
	for first := 0; first < len(req.Items); first += bulkAdjustPartRows {
		part := req
		part.Items = req.Items[first:min(first+bulkAdjustPartRows, len(req.Items))]
		if n := len(parts) + 1; n > 1 {
			part.IdempotencyKey += "/" + strconv.Itoa(n)
		}
		parts = append(parts, part)
	}
	return parts
}

// bulkAdjustRun sends one file.
type bulkAdjustRun struct {
	cmd      *cobra.Command
	client   *aiplex.Client
	budgetID string
	file     aiplex.BulkAdjustmentRequest
	answered bool // the API has answered one of the requests
}

// sendAll sends the parts in order, up to the first one without a definite
// answer, and adds up their results.
func (r *bulkAdjustRun) sendAll(parts []aiplex.BulkAdjustmentRequest) (sum aiplex.BulkAdjustmentResponse, stop error) {
	for i := 0; i < len(parts); i++ {
		first := i * bulkAdjustPartRows
		resp, state, err := r.send(parts[i], first)
		if i == 0 && len(parts) > 1 && bulkErrorCode(err) == bulkKeyTaken {
			// 2.2.0 sent a file as one request. Ask whether it was this file. A key
			// that is taken cannot start a new run.
			if whole, wholeState, wholeErr := r.send(r.file, 0); wholeState != bulkPartRefused {
				parts = []aiplex.BulkAdjustmentRequest{r.file}
				resp, state, err = whole, wholeState, wholeErr
			}
		}
		if err != nil {
			return sum, r.stopped(err, state, first, len(parts[i].Items))
		}
		addBulkAdjustPart(&sum, resp, first)
		if len(parts) > 1 {
			r.cmd.PrintErrf("%s: %s\n", r.rows(first, len(parts[i].Items)), bulkAdjustCounts(resp))
		}
	}
	return sum, nil
}

func (r *bulkAdjustRun) rows(first, n int) string {
	return fmt.Sprintf("Rows %d-%d of %d", first, first+n-1, len(r.file.Items))
}

// What is known about the rows of a part that got no result.
type bulkPartState int

const (
	bulkPartNotSent bulkPartState = iota
	bulkPartRefused
	bulkPartUnconfirmed // one of the attempts may have applied rows
)

// send repeats a part until the API gives a definite answer or bulkAdjustRetry
// ends. Before the API has answered at all, a transport error is most likely a
// wrong address and is returned at once.
func (r *bulkAdjustRun) send(part aiplex.BulkAdjustmentRequest, first int) (resp *aiplex.BulkAdjustmentResponse, state bulkPartState, err error) {
	err = retry.Do(r.cmd.Context(), bulkAdjustRetry, func(ctx context.Context, attempt int) error {
		var err error
		resp, err = r.client.BulkBudgetAdjustments(ctx, r.budgetID, part)
		var apiErr *aiplex.Error
		if err == nil || errors.As(err, &apiErr) {
			r.answered = true
		}
		if err == nil {
			return nil
		}
		result := bulkPartAfter(err)
		state = max(state, result)
		if !r.answered || result == bulkPartRefused {
			return retry.Permanent(err)
		}
		if attempt == 1 {
			r.cmd.PrintErrf("%s: no result yet, asking again: %v\n", r.rows(first, len(part.Items)), err)
		}
		// A pending run names the time from which it can be finished. Its result
		// can be there long before.
		if apiErr != nil && apiErr.Code != bulkRunPending {
			return retry.After(err, apiErr.RetryAfter)
		}
		return err
	})
	return resp, state, err
}

// bulkPartAfter tells what one failed attempt did.
func bulkPartAfter(err error) bulkPartState {
	var connect *net.OpError
	var apiErr *aiplex.Error
	switch {
	case errors.As(err, &connect) && connect.Op == "dial":
		return bulkPartNotSent
	case !errors.As(err, &apiErr): // no answer, or one that was cut off
		return bulkPartUnconfirmed
	case apiErr.StatusCode >= http.StatusInternalServerError || apiErr.Code == bulkRunPending:
		return bulkPartUnconfirmed
	}
	return bulkPartRefused
}

// stopped explains which rows of the file have no result, and what to do about
// them.
func (r *bulkAdjustRun) stopped(err error, state bulkPartState, first, rows int) error {
	ce := explain(r.cmd, nil, spExplain("bulk adjust budget", err))
	keyTaken := bulkErrorCode(err) == bulkKeyTaken
	if keyTaken {
		ce.hints = append(ce.hints,
			"An earlier run used this key for other rows or other terms.",
			"A new key applies every row of this file, also the rows that the earlier run applied.")
	}
	if r.file.DryRun || first == 0 && state != bulkPartUnconfirmed {
		return ce // nothing was changed
	}
	var out []string
	next := first
	switch state {
	case bulkPartUnconfirmed:
		next += rows
		out = append(out, fmt.Sprintf("Rows %d-%d have no confirmed result.", first, next-1))
	case bulkPartRefused:
		next += rows
		out = append(out, fmt.Sprintf("Rows %d-%d were refused as a whole.", first, next-1))
	}
	if total := len(r.file.Items); next < total {
		out = append(out, fmt.Sprintf("Rows %d-%d were not sent.", next, total-1))
	}
	out = append(out, ce.hints...)
	if !keyTaken {
		out = append(out, "To continue, run the same command with --idempotency-key "+r.file.IdempotencyKey+". Rows that were applied are not applied again.")
	}
	var apiErr *aiplex.Error
	if errors.As(err, &apiErr) && apiErr.Code == bulkRunPending && apiErr.RetryAfter > 0 {
		out = append(out, fmt.Sprintf("If the run was interrupted, the same command finishes it from %s on (in %s).",
			time.Now().Add(apiErr.RetryAfter).UTC().Format(time.RFC3339), apiErr.RetryAfter))
	}
	return &cliError{msg: ce.msg, hints: out, code: ce.code, err: err}
}

func bulkErrorCode(err error) string {
	var apiErr *aiplex.Error
	if errors.As(err, &apiErr) {
		return apiErr.Code
	}
	return ""
}

// addBulkAdjustPart adds a part's result to the whole file's.
func addBulkAdjustPart(sum, part *aiplex.BulkAdjustmentResponse, first int) {
	if first == 0 {
		*sum = *part
		return
	}
	sum.Replayed = sum.Replayed && part.Replayed
	sum.ResultsTruncated = sum.ResultsTruncated || part.ResultsTruncated
	sum.Applied += part.Applied
	sum.Failed += part.Failed
	sum.Valid += part.Valid
	sum.Invalid += part.Invalid
	for _, r := range part.Results {
		r.Row += first
		sum.Results = append(sum.Results, r)
	}
}

func bulkAdjustCounts(resp *aiplex.BulkAdjustmentResponse) string {
	switch {
	case resp.Replayed:
		return fmt.Sprintf("%d applied, %d failed by an earlier run", resp.Applied, resp.Failed)
	case resp.DryRun && resp.Applied > 0:
		return fmt.Sprintf("%d valid, %d invalid, %d applied by an earlier run", resp.Valid, resp.Invalid, resp.Applied)
	case resp.DryRun:
		return fmt.Sprintf("%d valid, %d invalid", resp.Valid, resp.Invalid)
	}
	return fmt.Sprintf("%d applied, %d failed", resp.Applied, resp.Failed)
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
	_, _ = fmt.Fprintf(out, "%s bulk adjustments on %s (key %s%s): total=%d applied=%d failed=%d valid=%d invalid=%d\n",
		modeLabel, resp.BudgetID, resp.IdempotencyKey, replayNote, resp.Total, resp.Applied, resp.Failed, resp.Valid, resp.Invalid)
	if resp.ResultsTruncated {
		_, _ = fmt.Fprintln(out, "NOTE: the API kept only the counts for some of these rows, not the rows themselves.")
	}
	var rows [][]string
	for _, r := range resp.Results {
		if wideOutput() || r.Error != "" {
			rows = append(rows, []string{strconv.Itoa(r.Row), spDash(r.ScopeKey), spDash(r.Mode), spDash(r.Amount), r.Status, spDash(r.Error)})
		}
	}
	if len(rows) > 0 {
		spTable(out, []string{"ROW", "SCOPE", "MODE", "AMOUNT", "STATUS", "ERROR"}, rows)
	}
}
