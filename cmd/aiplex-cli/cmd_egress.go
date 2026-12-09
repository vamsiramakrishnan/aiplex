package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

var egressWireFormats = []string{
	aiplex.EgressWireOpenAI,
	aiplex.EgressWireAnthropic,
	aiplex.EgressWireGenAI,
	aiplex.EgressWireBusinessAICode,
	aiplex.EgressWireCloudCodePA,
	aiplex.EgressWireAntigravityWeb,
}

func egressCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "egress",
		Short: "Evaluate and settle outbound proxy egress callouts",
		Long: `Test and inspect the outbound egress callout endpoints used by forward proxies
and browser companions:

  - evaluate: calls POST /api/v1/egress/evaluate (admission + reservation)
  - settle:   calls POST /api/v1/egress/settle (usage settlement + hooks)

Caller tenant and principal always come from the verified token. On settle,
omitted token flags remain unknown (nil) and are never sent as zero.`,
		Example: `  aiplex egress evaluate --proxy-id swp-1 --host api.openai.com --path /v1/chat/completions --method POST --wire-format openai
  aiplex egress evaluate -f evaluate.json -o json
  aiplex egress settle --reservation-id res-1 --status 200 --input-tokens 120 --output-tokens 45`,
	}
	cmd.AddCommand(egressEvaluateCmd(), egressSettleCmd())
	return cmd
}

type egressEvaluateFlags struct {
	file        string
	proxyID     string
	host        string
	path        string
	method      string
	wireFormat  string
	accessPoint string
	model       string
	body        string
	bodyFile    string
}

func readEgressJSONBody(cmd *cobra.Command, inline, file, inlineFlag, fileFlag string) (json.RawMessage, error) {
	inlineSet := cmd.Flags().Changed(inlineFlag)
	fileSet := cmd.Flags().Changed(fileFlag)
	switch {
	case inlineSet && fileSet:
		return nil, usageError(fmt.Sprintf("use --%s or --%s, not both", inlineFlag, fileFlag))
	case !inlineSet && !fileSet:
		return nil, nil
	}
	var raw []byte
	if inlineSet {
		raw = []byte(inline)
	} else {
		var err error
		raw, err = spReadSpec(file, cmd.InOrStdin())
		if err != nil {
			return nil, usageError(err.Error())
		}
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || !json.Valid(trimmed) {
		return nil, usageError(fmt.Sprintf("--%s must be valid JSON", inlineFlag))
	}
	return json.RawMessage(trimmed), nil
}

func buildEgressEvaluateRequest(cmd *cobra.Command, f egressEvaluateFlags) (aiplex.EgressEvaluateRequest, error) {
	if f.file != "" {
		for _, name := range []string{"proxy-id", "host", "path", "method", "wire-format", "access-point", "model", "body", "body-file"} {
			if cmd.Flags().Changed(name) {
				return aiplex.EgressEvaluateRequest{}, usageError("--" + name + " cannot be combined with -f; put it in the file")
			}
		}
		raw, err := spReadSpec(f.file, cmd.InOrStdin())
		if err != nil {
			return aiplex.EgressEvaluateRequest{}, err
		}
		var req aiplex.EgressEvaluateRequest
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			return aiplex.EgressEvaluateRequest{}, usageError("invalid egress evaluate request: " + err.Error())
		}
		return validateEgressEvaluateRequest(req)
	}
	body, err := readEgressJSONBody(cmd, f.body, f.bodyFile, "body", "body-file")
	if err != nil {
		return aiplex.EgressEvaluateRequest{}, err
	}
	req := aiplex.EgressEvaluateRequest{
		ProxyID:         strings.TrimSpace(f.proxyID),
		DestinationHost: strings.TrimSpace(f.host),
		DestinationPath: strings.TrimSpace(f.path),
		Method:          strings.ToUpper(strings.TrimSpace(f.method)),
		WireFormat:      strings.TrimSpace(f.wireFormat),
		AccessPointID:   strings.TrimSpace(f.accessPoint),
		Model:           strings.TrimSpace(f.model),
		Body:            body,
	}
	return validateEgressEvaluateRequest(req)
}

func validateEgressEvaluateRequest(req aiplex.EgressEvaluateRequest) (aiplex.EgressEvaluateRequest, error) {
	if strings.TrimSpace(req.ProxyID) == "" || strings.TrimSpace(req.DestinationHost) == "" ||
		strings.TrimSpace(req.DestinationPath) == "" || strings.TrimSpace(req.Method) == "" ||
		strings.TrimSpace(req.WireFormat) == "" {
		return aiplex.EgressEvaluateRequest{}, usageError("--proxy-id, --host, --path, --method and --wire-format are required (or pass -f <file>)")
	}
	return req, nil
}

func egressEvaluateCmd() *cobra.Command {
	var f egressEvaluateFlags
	cmd := &cobra.Command{
		Use:   "evaluate",
		Short: "Evaluate an outbound proxy request against policies and budgets",
		Long: `Calls POST /api/v1/egress/evaluate to check access-point admission, access
policies, request hooks and QuotaPlex reservations for an outbound proxy request.`,
		Example: `  aiplex egress evaluate --proxy-id swp-1 --host api.openai.com --path /v1/chat/completions --method POST --wire-format openai --model gpt-4o
  aiplex egress evaluate -f evaluate.yaml -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			req, err := buildEgressEvaluateRequest(cmd, f)
			if err != nil {
				return err
			}
			resp, err := newClient().EvaluateEgress(cmd.Context(), req)
			if err != nil {
				return fmt.Errorf("evaluate egress: %w", err)
			}
			if spStructured(cmd, resp) {
				return nil
			}
			renderEgressEvaluate(cmd.OutOrStdout(), resp)
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVarP(&f.file, "file", "f", "", "Full evaluate request (JSON or YAML; '-' for stdin) instead of flags")
	fl.StringVar(&f.proxyID, "proxy-id", "", "Proxy or companion identifier")
	fl.StringVar(&f.host, "host", "", "Destination host (e.g. api.openai.com)")
	fl.StringVar(&f.path, "path", "", "Destination path (e.g. /v1/chat/completions)")
	fl.StringVar(&f.method, "method", "POST", "HTTP method")
	fl.StringVar(&f.wireFormat, "wire-format", "", "Wire format: openai, anthropic, genai, businessaicode, cloudcode-pa or antigravity-web")
	fl.StringVar(&f.accessPoint, "access-point", "", "Access point ID to evaluate against")
	fl.StringVar(&f.model, "model", "", "Explicit model ID hint")
	fl.StringVar(&f.body, "body", "", "Request JSON body")
	fl.StringVar(&f.bodyFile, "body-file", "", "Read request JSON body from a file ('-' for stdin)")
	_ = cmd.RegisterFlagCompletionFunc("wire-format", cobra.FixedCompletions(egressWireFormats, cobra.ShellCompDirectiveNoFileComp))
	return cmd
}

func renderEgressEvaluate(out io.Writer, resp *aiplex.EgressEvaluateResponse) {
	_, _ = fmt.Fprintf(out, "Decision:         %s\n", orUnknown(resp.Decision))
	if resp.ReservationID != "" {
		_, _ = fmt.Fprintf(out, "Reservation ID:   %s\n", resp.ReservationID)
	}
	if resp.ObservedProvider != "" || resp.ObservedModel != "" {
		_, _ = fmt.Fprintf(out, "Observed target:  %s / %s\n", orUnknown(resp.ObservedProvider), orUnknown(resp.ObservedModel))
	}
	if resp.PolicyID != "" || resp.PolicyRule != "" {
		_, _ = fmt.Fprintf(out, "Policy:           %s (rule: %s)\n", spDash(resp.PolicyID), spDash(resp.PolicyRule))
	}
	if len(resp.AuditPolicyRules) > 0 {
		_, _ = fmt.Fprintf(out, "Audit rules:      %s\n", spJoin(resp.AuditPolicyRules))
	}
	if resp.HookDecision != "" {
		_, _ = fmt.Fprintf(out, "Hook decision:    %s\n", resp.HookDecision)
	}
	if len(resp.BudgetIDs) > 0 {
		_, _ = fmt.Fprintf(out, "Budgets:          %s\n", spJoin(resp.BudgetIDs))
	}
	if resp.UsageUnknownHint {
		_, _ = fmt.Fprintln(out, "Usage hint:       unknown (downstream may omit token counters)")
	}
	if resp.Code != "" {
		_, _ = fmt.Fprintf(out, "Code:             %s\n", resp.Code)
	}
	if resp.Message != "" {
		_, _ = fmt.Fprintf(out, "Message:          %s\n", resp.Message)
	}
	if resp.RetryAfterSeconds > 0 {
		_, _ = fmt.Fprintf(out, "Retry after:      %ds\n", resp.RetryAfterSeconds)
	}
}

type egressSettleFlags struct {
	file                string
	reservationID       string
	status              int
	aborted             bool
	latencyMS           int64
	responseContentType string
	responseBody        string
	responseBodyFile    string
	inputTokens         int64
	outputTokens        int64
	cachedTokens        int64
	cacheWriteTokens    int64
	thoughtTokens       int64
	totalTokens         int64
	usageUnknown        bool
}

func buildEgressSettleRequest(cmd *cobra.Command, f egressSettleFlags) (aiplex.EgressSettleRequest, error) {
	if f.file != "" {
		for _, name := range []string{
			"reservation-id", "status", "aborted", "latency-ms", "response-content-type",
			"response-body", "response-body-file", "input-tokens", "output-tokens",
			"cached-tokens", "cache-write-tokens", "thought-tokens", "total-tokens", "usage-unknown",
		} {
			if cmd.Flags().Changed(name) {
				return aiplex.EgressSettleRequest{}, usageError("--" + name + " cannot be combined with -f; put it in the file")
			}
		}
		raw, err := spReadSpec(f.file, cmd.InOrStdin())
		if err != nil {
			return aiplex.EgressSettleRequest{}, err
		}
		var req aiplex.EgressSettleRequest
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			return aiplex.EgressSettleRequest{}, usageError("invalid egress settle request: " + err.Error())
		}
		if err := req.Validate(); err != nil {
			return aiplex.EgressSettleRequest{}, usageError(err.Error())
		}
		return req, nil
	}
	respBody, err := readEgressJSONBody(cmd, f.responseBody, f.responseBodyFile, "response-body", "response-body-file")
	if err != nil {
		return aiplex.EgressSettleRequest{}, err
	}
	req := aiplex.EgressSettleRequest{
		ReservationID:       strings.TrimSpace(f.reservationID),
		HTTPStatus:          f.status,
		Aborted:             f.aborted,
		LatencyMS:           f.latencyMS,
		ResponseContentType: strings.TrimSpace(f.responseContentType),
		ResponseBody:        respBody,
		ObservedUsage:       buildObservedUsage(cmd, f),
	}
	if err := req.Validate(); err != nil {
		return aiplex.EgressSettleRequest{}, usageError(err.Error())
	}
	return req, nil
}

// buildObservedUsage preserves unknown-vs-zero semantics: only counters whose
// flags were explicitly passed are populated as non-nil pointers.
func buildObservedUsage(cmd *cobra.Command, f egressSettleFlags) *aiplex.EgressObservedUsage {
	u := &aiplex.EgressObservedUsage{UsageUnknown: f.usageUnknown}
	anySet := f.usageUnknown
	setInt64 := func(flag string, val int64, dst **int64) {
		if cmd.Flags().Changed(flag) {
			v := val
			*dst = &v
			anySet = true
		}
	}
	setInt64("input-tokens", f.inputTokens, &u.InputTokens)
	setInt64("output-tokens", f.outputTokens, &u.OutputTokens)
	setInt64("cached-tokens", f.cachedTokens, &u.CachedTokens)
	setInt64("cache-write-tokens", f.cacheWriteTokens, &u.CacheWriteTokens)
	setInt64("thought-tokens", f.thoughtTokens, &u.ThoughtTokens)
	setInt64("total-tokens", f.totalTokens, &u.TotalTokens)
	if !anySet {
		return nil
	}
	return u
}

func egressSettleCmd() *cobra.Command {
	var f egressSettleFlags
	cmd := &cobra.Command{
		Use:   "settle",
		Short: "Settle an evaluated egress reservation and record usage",
		Long: `Calls POST /api/v1/egress/settle to settle a previously evaluated reservation,
record usage ledger entries and run response hooks.

Token flags that are omitted remain unknown (nil) rather than zero; pass an
explicit 0 only when the upstream reported zero tokens.`,
		Example: `  aiplex egress settle --reservation-id res-1 --status 200 --input-tokens 120 --output-tokens 45
  aiplex egress settle --reservation-id res-1 --aborted --usage-unknown
  aiplex egress settle -f settle.json -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			req, err := buildEgressSettleRequest(cmd, f)
			if err != nil {
				return err
			}
			resp, err := newClient().SettleEgress(cmd.Context(), req)
			if err != nil {
				return fmt.Errorf("settle egress: %w", err)
			}
			if spStructured(cmd, resp) {
				return nil
			}
			out := cmd.OutOrStdout()
			_, _ = fmt.Fprintf(out, "Settled:          %t\n", resp.Settled)
			if resp.LedgerRecordID != "" {
				_, _ = fmt.Fprintf(out, "Ledger record:    %s\n", resp.LedgerRecordID)
			}
			if resp.HookDecision != "" {
				_, _ = fmt.Fprintf(out, "Hook decision:    %s\n", resp.HookDecision)
			}
			if resp.UnknownExposure {
				_, _ = fmt.Fprintln(out, "Unknown exposure: true (usage or cost was unknown at settlement)")
			}
			if resp.Code != "" {
				_, _ = fmt.Fprintf(out, "Code:             %s\n", resp.Code)
			}
			if resp.Message != "" {
				_, _ = fmt.Fprintf(out, "Message:          %s\n", resp.Message)
			}
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVarP(&f.file, "file", "f", "", "Full settle request (JSON or YAML; '-' for stdin) instead of flags")
	fl.StringVar(&f.reservationID, "reservation-id", "", "Reservation ID returned by 'aiplex egress evaluate'")
	fl.IntVar(&f.status, "status", 0, "Upstream HTTP status code (100-599, or 0 with --aborted)")
	fl.BoolVar(&f.aborted, "aborted", false, "Mark the upstream exchange as aborted before completion")
	fl.Int64Var(&f.latencyMS, "latency-ms", 0, "Observed upstream latency in milliseconds")
	fl.StringVar(&f.responseContentType, "response-content-type", "", "Upstream response Content-Type header")
	fl.StringVar(&f.responseBody, "response-body", "", "Upstream response JSON body")
	fl.StringVar(&f.responseBodyFile, "response-body-file", "", "Read upstream response JSON body from a file ('-' for stdin)")
	fl.Int64Var(&f.inputTokens, "input-tokens", 0, "Observed input tokens (omitted means unknown)")
	fl.Int64Var(&f.outputTokens, "output-tokens", 0, "Observed output tokens (omitted means unknown)")
	fl.Int64Var(&f.cachedTokens, "cached-tokens", 0, "Observed cached input tokens (omitted means unknown)")
	fl.Int64Var(&f.cacheWriteTokens, "cache-write-tokens", 0, "Observed cache-write tokens (omitted means unknown)")
	fl.Int64Var(&f.thoughtTokens, "thought-tokens", 0, "Observed reasoning/thought tokens (omitted means unknown)")
	fl.Int64Var(&f.totalTokens, "total-tokens", 0, "Observed total tokens (omitted means unknown)")
	fl.BoolVar(&f.usageUnknown, "usage-unknown", false, "Explicitly flag observed usage as unknown")
	return cmd
}
