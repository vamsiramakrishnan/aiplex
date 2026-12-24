package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// Exit codes. Scripts may rely on these; they are listed in `aiplex --help`
// (see exitCodesHelp).
const (
	exitOK          = 0
	exitError       = 1 // anything else, including server errors (5xx)
	exitUsage       = 2 // bad flags or arguments, or a specification the server rejected (400/422)
	exitAuth        = 3 // not signed in, token rejected (401), or not permitted (403)
	exitNotFound    = 4 // the named resource does not exist (404)
	exitConflict    = 5 // the resource changed or already exists (409/412/428)
	exitUnreachable = 6 // the API could not be reached or did not answer
)

const exitCodesHelp = `Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached`

// cliError is an error already phrased for a person: what happened, then
// hints (why, and the next command to run).
type cliError struct {
	msg   string
	hints []string
	code  int
	err   error // underlying cause, shown with --debug
}

func (e *cliError) Error() string { return e.msg }
func (e *cliError) Unwrap() error { return e.err }

func newCLIError(code int, msg string, hints ...string) *cliError {
	return &cliError{msg: msg, hints: hints, code: code}
}

// usageError is a problem with flags or arguments.
func usageError(msg string, hints ...string) error { return newCLIError(exitUsage, msg, hints...) }

// reportError prints err for a person and returns the exit code.
func reportError(w io.Writer, cmd *cobra.Command, args []string, err error) int {
	ce := explain(cmd, args, err)
	prefix := "Error:"
	if colorEnabled(os.Stderr) {
		prefix = "\x1b[1;31mError:\x1b[0m"
	}
	fmt.Fprintln(w, prefix, ce.msg)
	for _, h := range ce.hints {
		fmt.Fprintln(w, "  "+h)
	}
	if debug {
		fmt.Fprintf(w, "[DEBUG] %T: %v\n", rootCause(err), err)
		var apiErr *aiplex.Error
		if errors.As(err, &apiErr) {
			fmt.Fprintf(w, "[DEBUG] HTTP %d code=%s request_id=%s trace_id=%s details=%v\n", apiErr.StatusCode, apiErr.Code, apiErr.RequestID, apiErr.TraceID, apiErr.Details)
		}
	}
	return ce.code
}

func rootCause(err error) error {
	for {
		next := errors.Unwrap(err)
		if next == nil {
			return err
		}
		err = next
	}
}

var (
	cobraArgsRe     = regexp.MustCompile(`^(accepts|requires at least|requires at most|accepts between) .*arg\(s\), (only )?received \d+$`)
	cobraUnknownRe  = regexp.MustCompile(`^unknown command "([^"]*)" for "([^"]*)"`)
	cobraRequiredRe = regexp.MustCompile(`^required flag\(s\) (.*) not set$`)
)

// explain turns any error into a cliError.
func explain(cmd *cobra.Command, args []string, err error) (ce *cliError) {
	defer func() { addSupportIDs(ce, err) }()
	if errors.As(err, &ce) {
		return ce
	}
	msg := err.Error()
	path := "aiplex"
	if cmd != nil {
		path = cmd.CommandPath()
	}

	// Cobra's own argument and flag errors.
	switch {
	case cobraUnknownRe.MatchString(msg):
		first, _, _ := strings.Cut(msg, "\n")
		hints := []string{}
		if i := strings.Index(msg, "Did you mean this?"); i >= 0 {
			for _, s := range strings.Fields(msg[i+len("Did you mean this?"):]) {
				hints = append(hints, "Did you mean: "+path+" "+s)
				break
			}
		}
		hints = append(hints, "See the commands with: "+path+" --help")
		return &cliError{msg: first, hints: hints, code: exitUsage, err: err}
	case cobraRequiredRe.MatchString(msg):
		return &cliError{msg: path + ": " + msg, hints: usageHints(cmd), code: exitUsage, err: err}
	case cobraArgsRe.MatchString(msg):
		return &cliError{msg: path + ": " + argsProblem(cmd, args, msg), hints: usageHints(cmd), code: exitUsage, err: err}
	case strings.HasPrefix(msg, "unknown flag") || strings.HasPrefix(msg, "unknown shorthand flag") || strings.HasPrefix(msg, "invalid argument") || strings.Contains(msg, "flag needs an argument"):
		return &cliError{msg: msg, hints: usageHints(cmd), code: exitUsage, err: err}
	}

	t := resolveTarget()
	local := isLoopbackURL(t.URL)

	// Network.
	var opErr *net.OpError
	if errors.Is(err, syscall.ECONNREFUSED) || (errors.As(err, &opErr) && opErr.Op == "dial") || strings.Contains(msg, "connection refused") {
		if local {
			return &cliError{msg: "nothing is answering at " + t.URL + " (from " + t.URLSource + ")", code: exitUnreachable, err: err, hints: []string{
				"Start a local AIPlex with: aiplex dev   (or in the background: aiplex dev --detach)",
				"Or point the CLI elsewhere with --url, AIPLEX_URL or: aiplex config use-context <name>",
			}}
		}
		return &cliError{msg: "cannot reach " + t.URL + " (from " + t.URLSource + ")", code: exitUnreachable, err: err, hints: []string{
			"Check the URL with: aiplex config show",
			"Check the API is up with: aiplex health",
		}}
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		var urlErr *url.Error
		if errors.As(err, &urlErr) && !readOnlyMethod(urlErr.Op) {
			// The connection was made (a refused or timed-out dial is handled
			// above), so the API may have received the request and acted on it.
			return &cliError{msg: t.URL + " did not answer in time; the outcome of this request is unknown", code: exitUnreachable, err: err, hints: []string{
				"The request may have reached the API and been carried out: a change saved, or a model, tool or agent call run and charged. Giving up waiting does not stop it.",
				"Check what happened before running the command again, for example with: aiplex usage records --since 15m",
			}}
		}
		return &cliError{msg: t.URL + " did not answer in time", code: exitUnreachable, err: err, hints: []string{"Check the API is healthy with: aiplex health"}}
	}

	var apiErr *aiplex.Error
	var inputErr *aiplex.InputError
	if errors.As(err, &inputErr) {
		// The SDK refused before sending (docs/cli.md: invalid input is exit 2).
		return &cliError{msg: strings.TrimSuffix(msg, inputErr.Error()) + inputErr.Message, code: exitUsage, err: err}
	}
	if !errors.As(err, &apiErr) {
		return &cliError{msg: msg, code: exitError, err: err}
	}
	action := strings.TrimSuffix(strings.TrimSuffix(msg, apiErr.Error()), ": ")
	what := func(m string) string {
		if action != "" && action != msg {
			return action + ": " + m
		}
		return m
	}
	if apiErr.Code == aiplex.RedirectRefusedCode {
		return &cliError{msg: what(apiErr.Message), code: exitError, err: err, hints: []string{
			"The API is at " + t.URL + " (from " + t.URLSource + "). Check it with: aiplex config show",
			"If a proxy or load balancer sits in front of the API, make it forward requests instead of redirecting them.",
			"Nothing was sent to the redirect target.",
		}}
	}
	if ce := explainFleet(cmd, args, apiErr, what); ce != nil {
		return ce
	}
	if apiErr.Code == "QUOTAPLEX_REQUIRED" {
		hints := []string{}
		if local {
			hints = append(hints, "Start local dev with QuotaPlex enabled: aiplex dev --quota-tariff  (or --quota for request counts)")
		} else {
			hints = append(hints, "Enable the quotaplex module in AIPLEX_MODULES on the API server.")
		}
		code := exitError
		if apiErr.StatusCode == 409 || apiErr.StatusCode == 412 || apiErr.StatusCode == 428 {
			code = exitConflict
		}
		return &cliError{msg: what(apiErr.Message), hints: hints, code: code, err: err}
	}
	if apiErr.Code == "DELEGATED_OAUTH_REQUIRED" {
		return &cliError{msg: what(apiErr.Message), code: exitAuth, err: err, hints: []string{
			"AIPlex accepted your own login. This connection calls its provider as you, which needs a sign-in there.",
		}}
	}
	switch apiErr.StatusCode {
	case 401:
		return explainUnauthenticated(t, local, apiErr, what)
	case 403:
		return explainForbidden(apiErr, local, what)
	case 404:
		return explainNotFound(cmd, args, apiErr, local, what)
	case 409, 412, 428:
		switch apiErr.Code {
		case "BUDGET_HAS_CHILDREN":
			return &cliError{
				msg:   what(apiErr.Message),
				hints: []string{"Delete or reparent child budgets first; inspect the tree with: aiplex budgets list"},
				code:  exitConflict,
				err:   err,
			}
		case "QUOTA_ATTEMPT_CONFLICT":
			return &cliError{msg: what(apiErr.Message), code: exitConflict, err: err, hints: []string{
				"The attempt key refers to earlier work or a different admission. Check the original attempt before submitting another request.",
				checkEarlierWork(apiErr.RequestID),
			}}
		case "TENANT_CHANGED":
			// Not a stale revision of a resource you wrote: the tenant's
			// directory record changed after admission (docs/tenant-authority.md).
			// The conflict says nothing about earlier provider work.
			m := "the tenant directory changed after this request was admitted"
			if apiErr.Message != "" {
				m += ": " + apiErr.Message
			}
			return &cliError{msg: what(m), code: exitConflict, err: err, hints: []string{
				"Admission pinned your tenant's directory revision, and it no longer matches: any edit to the tenant's directory record, a suspension and reactivation included, requires a fresh admission. This is not a conflict on a resource you changed.",
				checkEarlierWork(apiErr.RequestID) + " This conflict does not show that earlier provider work did not happen.",
				"Then start a new request: running the command again asks for a fresh admission under the current directory state.",
			}}
		}
		if aiplex.IsRevisionConflict(apiErr) || aiplex.IsRevisionRequired(apiErr) || apiErr.Code == "ALREADY_EXISTS" ||
			apiErr.StatusCode == 412 || apiErr.StatusCode == 428 {
			return explainRevisionConflict(cmd, args, apiErr, what)
		}
		return &cliError{msg: what(apiErr.Message), code: exitConflict, err: err}
	case 400, 422:
		hints := []string{}
		if f := apiErr.Field(); f != "" {
			hints = append(hints, "Field: "+f)
			if choices := fieldChoices(f); choices != "" {
				hints = append(hints, choices)
			}
		}
		if strings.Contains(apiErr.Message, "origin not approved") {
			hints = append(hints, "The API only calls upstream origins its network policy approves.")
			if local {
				hints = append(hints, "With aiplex dev, restart it with: aiplex dev --allow-origin <scheme://host[:port]>")
			} else {
				hints = append(hints, "Ask the operator to add the origin to the API's network policy (network.allowed_origins).")
			}
		}
		if strings.Contains(path, " apply") || strings.Contains(path, " put") || strings.Contains(path, " set") {
			hints = append(hints, "Nothing was changed. Fix the specification and run the command again.")
		}
		return &cliError{msg: what(apiErr.Message), hints: hints, code: exitUsage, err: err}
	case 429:
		if apiErr.Code == "QUOTA_BUDGET_EXHAUSTED" {
			hints := []string{
				"Inspect the budget named above (spend, remaining balance and window reset) with: aiplex budgets status <id>",
				"See spend by budget with: aiplex usage summary --by budget",
			}
			if apiErr.RetryAfter > 0 {
				hints = append(hints, fmt.Sprintf("Recheck the budget in %s before sending another request.", apiErr.RetryAfter.Round(time.Second)))
			}
			return &cliError{msg: what("budget refusal: " + apiErr.Message), hints: hints, code: exitError, err: err}
		}
		hints := []string{"Wait a moment and try again."}
		if apiErr.RetryAfter > 0 {
			hints = []string{fmt.Sprintf("Retry after %s.", apiErr.RetryAfter.Round(time.Second))}
		}
		return &cliError{msg: what("rate limited: " + apiErr.Message), hints: hints, code: exitError, err: err}
	}
	if apiErr.StatusCode >= 500 {
		hints := []string{}
		if apiErr.RequestID != "" {
			hints = append(hints, "Request ID: "+apiErr.RequestID)
		}
		if apiErr.TraceID != "" {
			hints = append(hints, "Trace ID: "+apiErr.TraceID)
		}
		switch apiErr.Code {
		case "AGENT_CREDENTIAL_REJECTED":
			// The runtime refused the gateway's credential for the connection,
			// not the caller's token.
			hints = append(hints, "Your token was accepted; the agent runtime refused the credential the API holds for this connection. Check its identity profile with: aiplex a2a connections get <id>")
			if local {
				hints = append(hints, "With aiplex dev, that credential is the mock agent's token in the API's environment; restart aiplex dev to get a matching pair.")
			}
		case "QUOTA_MEMBERSHIP_UNAVAILABLE", "QUOTA_ACTOR_MEMBERSHIP_UNAVAILABLE":
			hints = append(hints,
				"QuotaPlex failed closed because authoritative group or actor membership could not be verified for this token.",
				"Inspect your verified identity and groups with: aiplex whoami --server",
			)
		case "QUOTA_BUDGETS_UNAVAILABLE":
			hints = append(hints,
				"QuotaPlex failed closed because budget evaluation or the quota store is unavailable.",
				"A saved budget that this release cannot read has the same effect. Look for one with: aiplex doctor",
			)
		case "TENANT_UNAVAILABLE":
			// docs/tenant-authority.md: unknown directory state is refused, and
			// is neither a lifecycle decision nor an empty answer.
			hints = append(hints,
				"The API could not establish the tenant's current directory state, so it refused rather than assume one. This is not a suspension, a revoked permission or empty data.",
				authorityOutageWork(apiErr.RequestID),
				"Try again shortly; if it persists, ask the operator to check the tenant directory and quote the request ID.",
			)
		case "AUTHORIZATION_UNAVAILABLE":
			hints = append(hints,
				"The API could not look up your current access to confirm the authority this request was admitted with, so it refused rather than assume it. This is not a revoked permission or empty data.",
				authorityOutageWork(apiErr.RequestID),
				"Try again shortly; if it persists, ask the operator to check the API's current-access lookup and quote the request ID.",
			)
		case "ACCESS_POLICY_UNAVAILABLE", "POLICY_STORE_UNAVAILABLE":
			hints = append(hints,
				"Access-policy evaluation failed closed because stored policies could not be verified or authoritative group membership is unavailable.",
				"Inspect your verified identity and groups with: aiplex whoami --server",
				"Operators can check saved access policies with: aiplex policies list",
			)
		case "TENANT_VIEW_UNAVAILABLE":
			// The tenant write committed; only its read-back failed.
			hints = append(hints,
				"The tenant directory write committed; only reading back its detail view failed. The change was not undone.",
				"Reload the tenant (GET /api/v1/tenants/<id>) and send its current ETag with any further change; do not retry the write blindly.",
			)
		}
		if local {
			if p, e := devLogPath(); e == nil {
				hints = append(hints, "The API log is at "+p)
			}
		}
		m := apiErr.Message
		if m == "" || strings.HasPrefix(m, fmt.Sprint(apiErr.StatusCode)) {
			m = "the API failed (" + fmt.Sprint(apiErr.StatusCode) + ")"
		}
		return &cliError{msg: what(m), hints: hints, code: exitError, err: err}
	}
	return &cliError{msg: what(apiErr.Message), code: exitError, err: err}
}

// authorityOutageWork is what a tenant lifecycle or current-access refusal says
// about execution. The refusal authorizes no provider dispatch of its own, but
// work already under way or an earlier attempt (an aggregate tool listing, a
// retry) may have run, so it never claims that nothing did.
func authorityOutageWork(requestID string) string {
	return "If this was a model, tool or agent call, this refusal authorizes no provider dispatch, but it does not show whether work already under way or an earlier attempt ran. " + checkEarlierWork(requestID)
}

// checkEarlierWork names the usage records that show what a refused request
// and its earlier attempts did: the request's own record and the calls it made
// when the refusal carries a request ID, and recent records for earlier
// attempts.
func checkEarlierWork(requestID string) string {
	if !safeCandidate(requestID) {
		return "Check before retrying, for example with: aiplex usage records --since 15m. An empty result leaves the outcome unknown."
	}
	return fmt.Sprintf("Check before retrying: aiplex usage records --request-id %s (and --parent-request-id %s for the calls it made), or aiplex usage records --since 15m for earlier attempts. An empty result leaves the outcome unknown.", requestID, requestID)
}

// explainRevisionConflict explains a refused precondition. What to do next
// depends on the verb (docs/naming.md): create asserts absence (create
// --update is apply under a create spelling), replace, an explicit
// --expected-revision and a revision taken from the user's file send the
// revision you gave, and only a command that reads the current revision
// itself, such as apply without a pinned revision, picks up a newer one when
// run again.
func explainRevisionConflict(cmd *cobra.Command, args []string, apiErr *aiplex.Error, what func(string) string) *cliError {
	hints := []string{"Nothing was changed."}
	if get := siblingCommand(cmd, "get"); get != "" && len(args) > 0 {
		hints = append(hints, "See the current version with: "+get+" "+strings.Join(getArgs(cmd, "get", args), " "))
	}
	m := "it was changed by someone else since it was read, or it already exists"
	switch {
	case aiplex.IsRevisionRequired(apiErr):
		m = "the server needs the current revision for this change"
		hints = append(hints, "Read the resource first and send its revision with the change.")
	case apiErr.Code == "ALREADY_EXISTS":
		m = "it already exists"
		hints = append(hints, "Nothing new was recorded under this id.")
	case cmd != nil && cmd.Name() == "create" && !flagOn(cmd, "update"):
		m = "it already exists"
		hints = append(hints, "create only creates. To change the existing one, use replace with its current revision, or apply.")
	default:
		if revisionPinned(cmd) {
			m = "its revision is no longer the one you gave"
			if f := cmd.Flags().Lookup("expected-revision"); f != nil && f.Changed && f.Value.String() == "0" {
				m = "it already exists, and --expected-revision 0 requires that it does not"
			}
		}
		hints = append(hints, rerunHint(cmd))
	}
	return &cliError{msg: what(m), hints: hints, code: exitConflict, err: apiErr}
}

// rerunHint says whether running the command again can succeed after a stale
// revision: only when the command reads the current revision itself.
func rerunHint(cmd *cobra.Command) string {
	if revisionPinned(cmd) {
		return "This command sends the revision you gave and does not read a newer one. Check what changed, then run it again with the current revision."
	}
	return "Run the command again to apply your change on top of the latest revision."
}

// revisionPinned reports whether the command sent a revision the user gave
// rather than one it read: replace, an explicit --expected-revision or
// --revision flag, or the revision of a record in the user's file, which the
// command marks with markRevisionPinned before it writes.
func revisionPinned(cmd *cobra.Command) bool {
	if cmd == nil {
		return false
	}
	if cmd.Name() == "replace" || cmd.Annotations[revisionPinnedAnnotation] == "true" {
		return true
	}
	for _, name := range []string{"expected-revision", "revision"} {
		if f := cmd.Flags().Lookup(name); f != nil && f.Changed {
			return true
		}
	}
	return false
}

// revisionPinnedAnnotation marks a command run that sends a revision it took
// from the user's file rather than one it read.
const revisionPinnedAnnotation = "aiplex.revision-pinned"

func markRevisionPinned(cmd *cobra.Command) {
	if cmd.Annotations == nil {
		cmd.Annotations = map[string]string{}
	}
	cmd.Annotations[revisionPinnedAnnotation] = "true"
}

// flagOn reports whether a boolean flag was given and is true.
func flagOn(cmd *cobra.Command, name string) bool {
	f := cmd.Flags().Lookup(name)
	return f != nil && f.Changed && f.Value.String() == "true"
}

// getArgs returns as many leading args as the sibling verb takes positionally
// (for example kind and id for "resources get <kind> <id>"), so the hint names
// the same resource.
func getArgs(cmd *cobra.Command, verb string, args []string) []string {
	n := 1
	for _, c := range cmd.Parent().Commands() {
		if c.Name() == verb {
			if k := strings.Count(c.Use, "<"); k > 0 {
				n = k
			}
			break
		}
	}
	if n > len(args) {
		n = len(args)
	}
	return args[:n]
}

func usageHints(cmd *cobra.Command) []string {
	if cmd == nil {
		return nil
	}
	hints := []string{"Usage: " + cmd.UseLine()}
	if ex := firstExample(cmd); ex != "" {
		hints = append(hints, "Example: "+ex)
	}
	return append(hints, "More: "+cmd.CommandPath()+" --help")
}

func firstExample(cmd *cobra.Command) string {
	for _, line := range strings.Split(cmd.Example, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "aiplex ") {
			return line
		}
	}
	return ""
}

func explainUnauthenticated(t target, local bool, apiErr *aiplex.Error, what func(string) string) *cliError {
	where := t.URL
	if t.Context != "" && strings.HasPrefix(t.URLSource, "context") {
		where = "context " + t.Context + " (" + t.URL + ")"
	}
	var msg string
	switch {
	case t.Token == "":
		msg = "not signed in to " + where
	case !t.ExpiresAt.IsZero() && time.Now().After(t.ExpiresAt):
		msg = "your token for " + where + " expired " + relTimeFrom(t.ExpiresAt, time.Now())
	default:
		if exp, ok := jwtExpiry(t.Token); ok && time.Now().After(exp) {
			msg = "your token (from " + t.TokenSource + ") expired " + relTimeFrom(exp, time.Now())
		} else {
			msg = "the API did not accept your token (from " + t.TokenSource + ")"
		}
	}
	hints := []string{}
	if local {
		hints = append(hints, "For a local API started with `aiplex dev`, run: eval \"$(aiplex dev env)\"",
			"A token from an earlier `aiplex dev` run is not valid after it restarts.")
	} else {
		login := "aiplex login"
		if t.Context != "" {
			login += " --context " + t.Context
		}
		hints = append(hints, "Sign in with: "+login)
	}
	if t.TokenSource == "AIPLEX_TOKEN" || t.TokenSource == "--token" {
		hints = append(hints, "The token came from "+t.TokenSource+"; unset it to use the stored context token.")
	}
	return &cliError{msg: what(msg), hints: hints, code: exitAuth, err: apiErr}
}

var requiredRolesRe = regexp.MustCompile(`required one of: ([a-z, ]+)`)

func explainForbidden(apiErr *aiplex.Error, local bool, what func(string) string) *cliError {
	switch apiErr.Code {
	case "QUOTA_BUDGET_COST_UNKNOWN":
		hints := []string{
			"The cost budget refused this call because no price book entry covers this model or tool (on_unknown_cost is deny).",
		}
		if local {
			hints = append(hints, "Start local dev with mock USD tariffs: aiplex dev --quota-tariff")
		} else {
			hints = append(hints, "Configure prices in the quota policy, or set `--on-unknown-cost allow_and_flag` on the budget.")
		}
		return &cliError{msg: what("cost unknown for budget: " + apiErr.Message), hints: hints, code: exitAuth, err: apiErr}
	case "QUOTA_BUDGET_UNSUPPORTED_OPERATION":
		return &cliError{
			msg: what("budget does not support this operation: " + apiErr.Message),
			hints: []string{
				"Check budget unit and options (such as --include-tool-calls) with: aiplex budgets list",
			},
			code: exitAuth,
			err:  apiErr,
		}
	case "QUOTA_BUDGET_TOO_MANY":
		return &cliError{
			msg: what("too many budgets matched this request: " + apiErr.Message),
			hints: []string{
				"Simplify overlapping budgets or tree depth; inspect budgets with: aiplex budgets list",
			},
			code: exitAuth,
			err:  apiErr,
		}
	}
	if ce := explainNonRoleForbidden(apiErr, local, what); ce != nil {
		return ce
	}
	msg := "permission denied"
	if m := requiredRolesRe.FindStringSubmatch(apiErr.Message); m != nil {
		roles := strings.Split(strings.ReplaceAll(m[1], " ", ""), ",")
		msg += ": this needs the " + joinOr(roles) + " role"
	} else if apiErr.Message != "" {
		msg += ": " + apiErr.Message
	}
	hints := []string{}
	if who := describeCaller(); who != "" {
		hints = append(hints, "You are "+who+".")
	}
	hints = append(hints, "See your roles and grants with: aiplex whoami --server",
		"An administrator grants roles through role bindings for your group, and model or tool access with: aiplex agents user-scopes set")
	return &cliError{msg: what(msg), hints: hints, code: exitAuth, err: apiErr}
}

// explainNonRoleForbidden explains a 403 whose cause is not a missing role:
// the tenant of the verified identity or its directory state, a trust or
// share decision, a pinned
// digest, an access point's admission, or a route that requires one. Role
// hints would send the reader to the wrong fix. It returns nil for the codes it
// does not know, which the role explanation then handles.
func explainNonRoleForbidden(apiErr *aiplex.Error, local bool, what func(string) string) *cliError {
	refuse := func(msg string, hints ...string) *cliError {
		if apiErr.Message != "" {
			msg += ": " + apiErr.Message
		}
		return &cliError{msg: what(msg), hints: hints, code: exitAuth, err: apiErr}
	}
	whoami := "See the identity the API verified with: aiplex whoami --server"
	switch apiErr.Code {
	case "TENANT_REQUIRED":
		return refuse("valid tenant authority is required",
			"The tenant comes from one explicit tenant grant (aiplex:tenant:<id>), otherwise an operator-configured workforce domain mapping, otherwise the configured home tenant; never from a header, flag or request body.",
			"This code also refuses a missing or mismatched internal admission proof. Reauthenticate and start a new request; if it persists, ask the operator to inspect the request ID and tenant policy.", whoami)
	case "TENANT_SUSPENDED":
		return refuse("new managed execution is refused for your tenant",
			"The tenant directory marks your tenant suspended, which denies new managed model, tool and agent calls. Suspension is not a blanket block on reading configuration, audit or usage.",
			"Reactivation is an administrative action: an authorized deployment administrator runs `aiplex tenants activate <id>`, or reads the tenant (GET /api/v1/tenants/<id>) and writes its full specification back with status: active (PUT /api/v1/tenants/<id>, If-Match set to the ETag it read). PUT replaces the whole specification; it is not a status-only patch. Granting you a role does not lift a suspension.",
			authorityOutageWork(apiErr.RequestID), whoami)
	case "TENANT_NOT_REGISTERED":
		return refuse("the tenant selected for you has no directory record, and this deployment requires one",
			"Registration is an administrative action: an authorized deployment administrator runs `aiplex tenants create <id>`, or writes the tenant's full specification with status: active (PUT /api/v1/tenants/<id>). Granting you a role does not register it.",
			"If you expected a different tenant: it comes from one explicit tenant grant, otherwise an operator-configured workforce domain mapping, otherwise a verified federation binding, otherwise the configured home tenant.",
			authorityOutageWork(apiErr.RequestID), whoami)
	case "AUTHORIZATION_CHANGED":
		return refuse("execution authority changed after admission",
			"The credential, principal, actor, tenant or captured grants no longer satisfy admission. Reauthenticate and submit a new request under current authority.",
			"Preserve any original attempt receipt and check its outcome before retrying a model, tool or agent call; this refusal does not establish whether earlier work ran.", whoami)
	case "TENANT_AMBIGUOUS":
		return refuse("your verified identity names more than one tenant",
			"The API accepts exactly one aiplex:tenant:<id> grant per identity, and does not let a request choose among several.", whoami)
	case "TENANT_MISMATCH":
		return refuse("the tenant in this request is not your verified tenant",
			"The tenant comes from your verified identity; a tenant named in the request must match it.", whoami)
	case "TRUST_POLICY_DENIED":
		return refuse("the trust policy refused this",
			"A minimum trust tier or trust rule (on the access point you called through, or the calling agent) refused this skill or agent version. Nothing ran.",
			"See its earned trust tier with: aiplex skills trust <id>  or  aiplex a2a shared trust <id>")
	case "SHARE_ACCESS_DENIED":
		return refuse("this was not shared with you",
			"Its owner shares it with: aiplex skills share <id> --grant ...  or  aiplex a2a shared share <id> --grant ...")
	case "DIGEST_MISMATCH":
		return refuse("the version's digest is not the one you pinned",
			"Nothing ran. A pinned digest stops a changed artifact from running under the same version; check which digest you expect.")
	case "CALLER_NOT_ALLOWED":
		return refuse("this access point does not admit you",
			"List the access points that admit you with: aiplex access-points list")
	case "MODEL_NOT_ALLOWED":
		return refuse("this access point does not allow this model",
			"See the models of the access points that admit you with: aiplex connect <access-point>")
	case "ACCESS_POLICY_DENIED":
		return refuse("an access policy refused this request",
			"Your verified identity, group, or request context is blocked by a tenant, access-point, or resource access policy. Nothing ran.",
			"Inspect your verified identity and groups with: aiplex whoami --server",
			"Operators can diagnose with: aiplex policies explain --access-point <ap> ... or inspect recent denials with: aiplex usage records --error-class access_policy_denied")
	case "ACCESS_POINT_REQUIRED":
		return refuse("this call must go through an access point",
			"This deployment runs managed model, tool and agent calls only on an admitted access-point route (/ap/<id>/...). List yours with: aiplex access-points list")
	case "OAUTH_AGENT_DENIED":
		return refuse("the OAuth client is not a registered, active agent",
			"Check the agent's registration with: aiplex agents list")
	case "PROXIED_DEVELOPMENT_REQUEST":
		return refuse("development mode answers only direct loopback requests",
			"aiplex dev is unauthenticated by design, so it refuses requests forwarded by a proxy. Call it directly on 127.0.0.1.")
	case "DEV_HOST_REFUSED":
		return refuse("development mode refuses unauthenticated requests for non-loopback Host headers",
			"Connect to aiplex dev with a loopback Host header (localhost, 127.0.0.1, or [::1]), or authenticate with a bearer token.")
	case "DEV_ORIGIN_REFUSED":
		return refuse("development mode refuses unauthenticated browser requests from disallowed Origin headers",
			"Call aiplex dev from a loopback HTTP origin, list the origin in CONSOLE_ORIGINS, or send a bearer token.")
	}
	if strings.HasPrefix(apiErr.Code, "TENANT_") {
		// Another tenant refusal: about the tenant, not a role.
		return refuse("the API refused your tenant", whoami)
	}
	return nil
}

// addSupportIDs ends the explanation of every API refusal with the request ID
// and trace ID the API reported, so a person can quote them without --debug,
// and with the attempt lookup when the gateway sent an attempt receipt. A tool
// server's own JSON-RPC error has no AIPlex request ID (its X-Request-ID is
// the tool server's), but it keeps the gateway's attempt receipt.
// It is idempotent: explain may run more than once on the same error.
func addSupportIDs(ce *cliError, err error) {
	if ce == nil || err == nil {
		return
	}
	var lines []string
	attempt := ""
	var apiErr *aiplex.Error
	if errors.As(err, &apiErr) {
		lines = append(lines, prefixed("Request ID: ", apiErr.RequestID), prefixed("Trace ID: ", apiErr.TraceID))
		attempt = apiErr.AttemptID
	}
	var rpc *aiplex.ToolCallError
	if attempt == "" && errors.As(err, &rpc) {
		attempt = rpc.AttemptID
	}
	if safeCandidate(attempt) {
		lines = append(lines, "Inspect attempt: aiplex quota attempt "+attempt)
	}
	for _, line := range lines {
		if line != "" && !slices.Contains(ce.hints, line) {
			ce.hints = append(ce.hints, line)
		}
	}
}

func prefixed(prefix, value string) string {
	if value == "" {
		return ""
	}
	return prefix + value
}

// readOnlyMethod reports whether a net/http url.Error operation ("Get",
// "Head", ...) cannot have changed anything on the server.
func readOnlyMethod(op string) bool {
	switch strings.ToUpper(op) {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	return false
}

// describeCaller asks the server who the caller is, briefly; "" on failure.
func describeCaller() string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	id, err := newClient().GetIdentity(ctx)
	if err != nil {
		return ""
	}
	return formatCallerDescription(id)
}

func formatCallerDescription(id aiplex.IdentityAccess) string {
	info := id.Identity
	name := firstNonEmpty(info.Email, info.Subject, info.PrincipalID)
	delegated := info.ActorID != "" || info.ActorSubject != ""
	var details []string
	if info.PrincipalID != "" && info.PrincipalID != name && (delegated || info.AuthorizedParty != "") {
		details = append(details, "principal_id: "+info.PrincipalID)
	}
	if delegated {
		actor := info.ActorID
		if actor == "" {
			actor = "unknown"
		}
		if info.ActorSubject != "" {
			details = append(details, "actor_id: "+actor+" [subject: "+info.ActorSubject+"]")
		} else {
			details = append(details, "actor_id: "+actor)
		}
	}
	if info.AuthorizedParty != "" {
		details = append(details, "oauth_client_id: "+info.AuthorizedParty)
	}
	if len(details) > 0 {
		name += " (" + strings.Join(details, ", ") + ")"
	}
	roles := "no role"
	if len(id.Roles) > 0 {
		roles = "role " + strings.Join(id.Roles, ", ")
	}
	return name + " with " + roles
}

func joinOr(items []string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	}
	return strings.Join(items[:len(items)-1], ", ") + " or " + items[len(items)-1]
}

// ---- not found -------------------------------------------------------------

// lister returns the ids of one kind of resource, for "did you mean".
type lister func(ctx context.Context, c *aiplex.Client) ([]string, error)

// listers maps a parent command path (without "aiplex ") to how its ids are
// listed. Commands under that parent that take an id get "did you mean".
var listers = map[string]lister{}

func registerLister(parent string, l lister) { listers[parent] = l }

func explainNotFound(cmd *cobra.Command, args []string, apiErr *aiplex.Error, local bool, what func(string) string) *cliError {
	kind, id := "", ""
	generic := strings.HasSuffix(apiErr.Message, "not found") && len(apiErr.Message) <= 40
	if cmd != nil && cmd.HasParent() && len(args) > 0 && generic {
		kind = kindName(cmd.Parent())
		id = args[0]
	}
	msg := what(apiErr.Message)
	hints := []string{}
	if kind != "" && id != "" {
		msg = fmt.Sprintf("%s %q not found", kind, id)
		parent := strings.TrimPrefix(cmd.Parent().CommandPath(), "aiplex ")
		if l, ok := listers[parent]; ok {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			ids, err := l(ctx, newClient())
			cancel()
			if err == nil {
				if near := nearest(id, ids); len(near) > 0 {
					hints = append(hints, "Did you mean: "+strings.Join(near, ", "))
				} else if len(ids) == 0 {
					hints = append(hints, "There are none yet.")
				}
			}
		}
		if list := siblingCommand(cmd, "list"); list != "" {
			hints = append(hints, "List them with: "+list)
		}
	}
	if kind == "" && apiErr.Code == "unknown" {
		// No JSON error body: the route itself is not mounted.
		return &cliError{msg: what("this API does not serve this command (the feature is not enabled on it, or the API is older than the CLI)"), code: exitNotFound, err: apiErr,
			hints: []string{"See what the API has enabled with: aiplex modules list"}}
	}
	if local && devRestartedSinceLastWrite(resolveTarget().URL) {
		hints = append(hints, "aiplex dev keeps state in memory and was restarted after you last created something here: anything created before that is gone.")
	}
	return &cliError{msg: msg, hints: hints, code: exitNotFound, err: apiErr}
}

// kindName turns a command group into a resource name: "access-points" ->
// "access point", "surfaces" -> "model surface".
func kindName(parent *cobra.Command) string {
	if k, ok := parent.Annotations["kind"]; ok {
		return k
	}
	name := strings.TrimSuffix(parent.Name(), "s")
	return strings.ReplaceAll(name, "-", " ")
}

// siblingCommand returns "aiplex <parent> <verb>" when the parent has it.
func siblingCommand(cmd *cobra.Command, verb string) string {
	if cmd == nil || !cmd.HasParent() {
		return ""
	}
	for _, c := range cmd.Parent().Commands() {
		if c.Name() == verb {
			return c.CommandPath()
		}
	}
	return ""
}

// nearest returns up to three ids close to want (edit distance or prefix).
func nearest(want string, ids []string) []string {
	type cand struct {
		id string
		d  int
	}
	var cands []cand
	limit := len(want)/3 + 1
	if limit > 3 {
		limit = 3
	}
	for _, id := range ids {
		d := levenshtein(strings.ToLower(want), strings.ToLower(id))
		if d <= limit || (len(want) >= 3 && (strings.HasPrefix(id, want) || strings.HasPrefix(want, id))) {
			cands = append(cands, cand{id, d})
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		return cands[i].d < cands[j].d || (cands[i].d == cands[j].d && cands[i].id < cands[j].id)
	})
	out := []string{}
	for i := 0; i < len(cands) && i < 3; i++ {
		out = append(out, cands[i].id)
	}
	return out
}

func levenshtein(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(rb)]
}

func devLogPath() (string, error) {
	p, err := devStatePath()
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(p, "dev.json") + "dev-api.log", nil
}

// argsProblem rephrases cobra's "accepts 1 arg(s), received 0" using the
// argument names in the command's Use line.
func argsProblem(cmd *cobra.Command, args []string, msg string) string {
	if cmd == nil {
		return msg
	}
	var names []string
	for _, f := range strings.Fields(cmd.Use)[1:] {
		if strings.HasPrefix(f, "<") && strings.HasSuffix(f, ">") {
			names = append(names, f)
		}
	}
	if len(args) < len(names) {
		return "missing " + strings.Join(names[len(args):], " ")
	}
	if len(names) > 0 && len(args) > len(names) {
		return fmt.Sprintf("too many arguments: expected %s, got %q", strings.Join(names, " "), strings.Join(args, " "))
	}
	if len(names) == 0 && len(args) > 0 {
		return fmt.Sprintf("takes no arguments, got %q", strings.Join(args, " "))
	}
	return msg
}

// rejectUnknownSubcommands makes a command group fail (exit 2, with a
// suggestion) on an unknown subcommand instead of printing help and exiting 0.
func rejectUnknownSubcommands(c *cobra.Command) {
	for _, sub := range c.Commands() {
		rejectUnknownSubcommands(sub)
	}
	if !c.HasSubCommands() || c.Runnable() || !c.HasParent() {
		return
	}
	c.Args = cobra.ArbitraryArgs
	c.RunE = func(cmd *cobra.Command, args []string) error {
		if len(args) == 0 {
			return cmd.Help()
		}
		hints := []string{}
		var names []string
		for _, sub := range cmd.Commands() {
			if !sub.Hidden {
				names = append(names, sub.Name())
			}
		}
		if s := nearest(args[0], names); len(s) > 0 {
			hints = append(hints, "Did you mean: "+cmd.CommandPath()+" "+s[0])
		}
		hints = append(hints, "See the commands with: "+cmd.CommandPath()+" --help")
		return &cliError{msg: fmt.Sprintf("unknown command %q for %q", args[0], cmd.CommandPath()), hints: hints, code: exitUsage}
	}
}

// fieldChoices lists the valid values for a reference field the server
// rejected, when the CLI can list them.
func fieldChoices(field string) string {
	var parent, label string
	switch {
	case strings.HasSuffix(field, "surface_ref"):
		parent, label = "llm surfaces", "Model surfaces"
	case strings.HasSuffix(field, "connection_ref"):
		parent, label = "mcp connections", "Tool connections"
	default:
		return ""
	}
	l, ok := listers[parent]
	if !ok {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ids, err := l(ctx, newClient())
	if err != nil {
		return ""
	}
	if len(ids) == 0 {
		return label + ": none yet (create one with: aiplex " + parent + " add)"
	}
	sort.Strings(ids)
	return label + ": " + strings.Join(ids, ", ")
}
