package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/internal/harness"
	"github.com/vamsiramakrishnan/aiplex/pkg/cliconfig"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// joinClients are the clients that `aiplex join` can set up completely: each
// gets its tokens, for models and for tools, by running aiplex itself.
var joinClients = []struct{ id, name, command, protocol string }{
	{"claude-code", "Claude Code", "claude", "anthropic-messages"},
	{"codex", "Codex", "codex", "openai-responses"},
}

// overridingEnv are the variables that a client, or the aiplex it runs, would
// use instead of the session of `aiplex join`.
var overridingEnv = []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL", "AIPLEX_TOKEN", "AIPLEX_URL"}

type joinFlags struct {
	yes, device bool
	clients     []string
}

func joinCmd() *cobra.Command {
	var f joinFlags
	cmd := &cobra.Command{
		Use:   "join <link>",
		Short: shortDescriptions["join"],
		Long: `Sets this machine up with the link an administrator sent you:

  1. signs you in with your company account, in the browser
  2. checks that the access point in the link admits you
  3. sets up Claude Code and Codex, whichever are installed

Nothing is left to do by hand. The clients ask aiplex for a token when they
need one, and aiplex renews your sign-in. No token is written to their files.

The link holds no secret: what you may use depends on who you are. It is the
address of the deployment followed by /join, and the access point if there is
one, for example https://aiplex.example.com/join/engineering.

It is safe to run again, for example after installing another client. The
originals of changed files are backed up under ~/.aiplex/connect-backups.`,
		Example: `  aiplex join https://aiplex.example.com/join/engineering
  aiplex join https://aiplex.example.com/join/engineering --client codex
  aiplex join https://aiplex.example.com/join/engineering --yes`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error { return runJoin(cmd, args[0], f) },
	}
	cmd.Flags().StringSliceVar(&f.clients, "client", nil, "Set up this client even if it is not detected: claude-code or codex (repeat for both)")
	cmd.Flags().BoolVar(&f.device, "device", false, "Sign in with a code, on a machine without a browser")
	cmd.Flags().BoolVarP(&f.yes, "yes", "y", false, "Do not ask before changing the clients' files (required without a terminal)")
	return cmd
}

func runJoin(cmd *cobra.Command, raw string, f joinFlags) error {
	if token != "" || apiURL != "" {
		return usageError("--token and --url do not apply: join uses the link and your own sign-in")
	}
	if machineOutput() {
		return usageError("join prints text only", "Drop -o.")
	}
	link, err := parseJoinLink(raw)
	if err != nil {
		return err
	}
	home, root, err := connectBackupRoot()
	if err != nil {
		return err
	}
	// Before anything else: without a client there is nothing to set up, and
	// without --yes nobody to ask.
	ids, err := joinClientIDs(f.clients)
	if err != nil {
		return err
	}
	if !f.yes && (!stdinIsTerminal() || !stderrIsTerminal()) {
		return usageError("join changes the files of your clients, and there is no terminal to ask you first", "Add --yes (-y) to run it non-interactively.")
	}
	name, err := joinContext(link.base)
	if err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "AIPlex at %s\n", link.base)
	prepare := func(renew bool) (ap string, plans []clientPlan, stored bool, err error) {
		api, who, stored, err := joinSession(cmd, name, link, f.device, renew)
		if err != nil {
			return "", nil, stored, err
		}
		fmt.Fprintf(out, "Signed in as %s\n", who)
		if ap = link.accessPoint; ap == "" {
			if ap, err = onlyAccessPoint(cmd.Context(), api, link.base); err != nil {
				return "", nil, stored, err
			}
		}
		plans, err = planJoin(cmd, api, ap, who, ids, harness.Options{
			Home: home, Scope: "user", TokenHelper: true, HelperContext: name, HelperCommand: helperProgram()})
		return ap, plans, stored, err
	}
	ap, plans, stored, err := prepare(false)
	if stored && errors.Is(err, errNoAccess) {
		// A token says which groups the person was in when it was issued, and
		// the stored one may be of another account.
		fmt.Fprint(out, "This sign-in has no access. Signing in again, in case that has changed.\n\n")
		refusal := err
		ap, plans, _, err = prepare(true)
		if err != nil && !errors.Is(err, errNoAccess) {
			fmt.Fprintf(cmd.ErrOrStderr(), "Signing in again did not work: %v\n", err)
			err = refusal
		}
	}
	if err != nil {
		return err
	}
	return applyJoin(cmd, ap, root, plans, f.yes)
}

// joinLink is what a join link says: the deployment, and optionally the access
// point and the identity provider to sign in with.
type joinLink struct{ base, accessPoint, provider string }

// joinName is the form of an access point ID and of a provider ID.
var joinName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

func parseJoinLink(raw string) (joinLink, error) {
	bad := func(why string) (joinLink, error) {
		return joinLink{}, usageError("this is not a join link: "+why, "It looks like https://aiplex.example.com/join/engineering. Copy it again from the message you were sent.")
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return bad("it cannot be read")
	}
	if u.Fragment != "" {
		return bad("unexpected text after #")
	}
	var link joinLink
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return bad("unexpected text after ?")
	}
	for key, values := range query {
		if key != "provider" || len(values) != 1 || !joinName.MatchString(values[0]) {
			return bad("unexpected text after ?")
		}
		link.provider = values[0]
	}
	path := strings.TrimRight(u.Path, "/")
	if i := strings.LastIndex(path, "/join/"); i >= 0 {
		path, link.accessPoint = path[:i], path[i+len("/join/"):]
		if !joinName.MatchString(link.accessPoint) {
			return bad("the access point has an invalid name")
		}
	} else {
		path = strings.TrimSuffix(path, "/join")
	}
	u.Path, u.RawPath, u.RawQuery = path, "", ""
	if link.base = u.String(); !validAPIBase(link.base) {
		return bad("it needs an https address")
	}
	return link, nil
}

func joinClientIDs(named []string) ([]string, error) {
	if len(named) == 0 {
		found, err := localClients("user")
		if err != nil {
			return nil, err
		}
		detected := detectedClientIDs(found)
		for _, c := range joinClients {
			if slices.Contains(detected, c.id) {
				named = append(named, c.id)
			}
		}
		if len(named) == 0 {
			return nil, newCLIError(exitNotFound, "neither Claude Code nor Codex is installed on this machine",
				"Install one of them, then run the same command again.",
				"Installed already, but not found? Name it: --client claude-code or --client codex.")
		}
		return named, nil
	}
	var ids []string
	for _, c := range joinClients {
		if slices.Contains(named, c.id) {
			ids = append(ids, c.id)
		}
	}
	if len(ids) != len(named) {
		return nil, usageError("--client must be claude-code or codex", "For another client, run: aiplex connect")
	}
	return ids, nil
}

// joinContext returns the name of the context for the deployment, and saves
// one if there is none. A context that is in use stays the current one.
func joinContext(base string) (string, error) {
	cfg, err := cliconfig.Load()
	if err != nil {
		return "", usageError("cannot read CLI settings", "Run aiplex config check.")
	}
	name := contextFlag
	if name != "" {
		if ctx := cfg.Contexts[name]; ctx != nil && !matchesContextURL(ctx, base) {
			return "", usageError(fmt.Sprintf("context %q is for another deployment", name), "Drop --context, or choose another name.")
		} else if ctx != nil {
			return name, nil
		}
	} else {
		if ctx, err := cfg.Current(); err == nil && matchesContextURL(ctx, base) {
			return cfg.CurrentContext, nil
		}
		for _, known := range contextNames(cfg) {
			if matchesContextURL(cfg.Contexts[known], base) {
				return known, nil
			}
		}
		u, err := url.Parse(base)
		if err != nil {
			return "", err
		}
		host := strings.NewReplacer(":", "-", "[", "", "]", "").Replace(u.Host)
		name = host
		for n := 2; cfg.Contexts[name] != nil; n++ {
			name = fmt.Sprintf("%s-%d", host, n)
		}
	}
	if cfg.CurrentContext == "" {
		cfg.SetContext(name, base, "", "", "")
	} else {
		cfg.Contexts[name] = &cliconfig.Context{Name: name, URL: base}
	}
	if err := cfg.Save(); err != nil {
		return "", fmt.Errorf("save CLI settings: %w", err)
	}
	return name, nil
}

// joinSession returns a client that is signed in, and who it is signed in as.
// It uses the stored session, and says so, if the deployment still accepts it;
// renew asks for a new one in any case.
func joinSession(cmd *cobra.Command, name string, link joinLink, device, renew bool) (api *aiplex.Client, who string, stored bool, err error) {
	ctx := cmd.Context()
	signedIn := func() (*aiplex.Client, string, error) {
		renewCtx, cancel := context.WithTimeout(ctx, renewalTimeout)
		defer cancel()
		entry, err := currentSession(renewCtx, authHTTPClient(10*time.Second), name, link.base, time.Now, "")
		if err != nil {
			return nil, "", err
		}
		api := withoutRedirects(clientForTarget(target{URL: link.base, Token: entry.AccessToken, Context: name}))
		who, err := api.GetIdentity(ctx)
		if err != nil {
			return nil, "", err
		}
		return api, firstNonEmpty(who.Identity.Email, who.Identity.Subject), nil
	}
	var refused *aiplex.Error
	if !renew && lastingSession(name, link.provider) {
		api, who, err = signedIn()
		if err == nil || errors.As(err, &refused) && refused.StatusCode != http.StatusUnauthorized {
			return api, who, true, err
		}
	}
	// Not signed in, ended, or refused: a new sign-in settles each of these,
	// and reports a deployment that cannot be reached.
	choose := func(disc identityplex.LoginDiscovery) (*identityplex.LoginProviderMethod, error) {
		return chooseJoinProvider(cmd, disc, link)
	}
	if err := signIn(cmd, name, link.base, signInOptions{device: device, provider: link.provider, choose: choose}); err != nil {
		return nil, "", false, err
	}
	api, who, err = signedIn()
	if errors.As(err, &refused) && refused.StatusCode == http.StatusUnauthorized {
		err = newCLIError(exitAuth, "you signed in, but the deployment does not accept that account",
			"Sign in with your company account. If you did, send this message to whoever sent you the link.")
	}
	return api, who, false, err
}

// lastingSession says whether the stored session can be renewed, and was
// signed in at the provider, if one is named.
func lastingSession(name, provider string) bool {
	entry, err := storedSession(name)
	return err == nil && entry.RefreshToken != "" &&
		(provider == "" || entry.Renewal != nil && entry.Renewal.ProviderID == provider)
}

// chooseJoinProvider never picks a provider on its own when there are several:
// the wrong one signs the person in as somebody without access.
func chooseJoinProvider(cmd *cobra.Command, disc identityplex.LoginDiscovery, link joinLink) (*identityplex.LoginProviderMethod, error) {
	if link.provider != "" {
		return selectInteractiveLoginProvider(disc, link.provider)
	}
	var ways []identityplex.LoginProviderMethod
	for _, p := range disc.Providers {
		if isInteractiveLoginProvider(p) {
			ways = append(ways, p)
		}
	}
	switch len(ways) {
	case 0:
		return nil, nil
	case 1:
		return &ways[0], nil
	}
	hints := make([]string, len(ways))
	for i, p := range ways {
		hints[i] = fmt.Sprintf("%d  %s (%s)", i+1, firstNonEmpty(p.DisplayName, p.ProviderID), p.ProviderID)
	}
	if !stdinIsTerminal() || !stderrIsTerminal() {
		return nil, usageError("there are several ways to sign in, and there is no terminal to ask you", append(hints, "Name one in the link, for example: ?provider="+ways[0].ProviderID)...)
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "\nWhich account do you use at work?\n  %s\nNumber: ", strings.Join(hints, "\n  "))
	answer, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	n, err := strconv.Atoi(strings.TrimSpace(answer))
	if err != nil || n < 1 || n > len(ways) {
		return nil, usageError("no account chosen", "Run the same command again.")
	}
	return &ways[n-1], nil
}

func onlyAccessPoint(ctx context.Context, api *aiplex.Client, base string) (string, error) {
	var d connectDiscovery
	if err := d.scan(ctx, api); err != nil {
		return "", err
	}
	if len(d.AccessPoints) < 2 && !d.More {
		ap, err := d.oneAP()
		if err != nil {
			return "", noAccessError("this deployment")
		}
		return ap, nil
	}
	hints := make([]string, 0, len(d.AccessPoints)+1)
	for _, ap := range d.AccessPoints {
		hints = append(hints, "aiplex join "+shellQuoteArg(base+"/join/"+ap))
	}
	if d.More {
		hints = append(hints, "For the others, run: aiplex access-points list")
	}
	return "", usageError("you have access to more than one access point; choose one", hints...)
}

var errNoAccess = errors.New("no access")

func noAccessError(what string) error {
	return &cliError{code: exitAuth, err: errNoAccess, msg: "you have no access to " + what + " yet; your clients were not changed", hints: []string{
		"Ask whoever sent you the link to add you, then run the same command again.",
		"Not your work account? Sign out of it in your browser first."}}
}

// planJoin checks that the access point serves this person, and plans the
// files. Nothing is written for somebody whose calls would be refused.
func planJoin(cmd *cobra.Command, api *aiplex.Client, ap, who string, ids []string, o harness.Options) ([]clientPlan, error) {
	out := cmd.OutOrStdout()
	var plans []clientPlan
	var skipped []string
	var offered []aiplex.OfferedModel
	asked, denied := false, false
	for _, id := range ids {
		target, _ := harness.FindTarget(id)
		c, err := api.ConnectAccessPoint(cmd.Context(), ap, target.ConnectClient)
		var refused *aiplex.Error
		if errors.As(err, &refused) && (refused.StatusCode == http.StatusNotFound || refused.StatusCode == http.StatusForbidden) {
			return nil, noAccessError(fmt.Sprintf("access point %s as %s", ap, who))
		}
		if errors.As(err, &refused) && refused.StatusCode == http.StatusUnprocessableEntity {
			// The access point does not speak this client's protocol.
			skipped = append(skipped, joinClientName(id)+" was left alone: "+refused.Message)
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read access point %s: %w", ap, err)
		}
		if c.AccessPointID != ap {
			return nil, newCLIError(exitError, "the deployment answered for another access point")
		}
		if !asked {
			asked = true
			if offered, err = offeredModels(cmd.Context(), api, c); err != nil {
				return nil, err
			}
		}
		if !keepCallable(c, offered, joinClientProtocol(id)) {
			denied = true
			skipped = append(skipped, fmt.Sprintf("%s was left alone: you have no access yet to a model that it can use", joinClientName(id)))
			continue
		}
		plan, err := target.Plan(c, o)
		if err != nil {
			skipped = append(skipped, joinClientName(id)+" was left alone: "+err.Error())
			continue
		}
		plans = append(plans, clientPlan{ID: id, Plan: plan})
	}
	if len(plans) == 0 && denied {
		return nil, noAccessError("a model of access point " + ap + " that your clients can use")
	}
	if len(plans) == 0 {
		return nil, newCLIError(exitError, "nothing could be set up", skipped...)
	}
	fmt.Fprintf(out, "Access point %s\n", ap)
	for _, s := range skipped {
		fmt.Fprintf(out, "%s\n", s)
	}
	return plans, nil
}

// offeredModels asks the access point itself, on the path and with the token
// that the clients will use.
func offeredModels(ctx context.Context, api *aiplex.Client, c *aiplex.AccessPointConnect) ([]aiplex.OfferedModel, error) {
	models, err := api.ListAccessPointModels(ctx, c.AccessPointID)
	var refused *aiplex.Error
	switch {
	case errors.As(err, &refused) && (refused.StatusCode == http.StatusForbidden || refused.StatusCode == http.StatusNotFound):
		return nil, noAccessError("access point " + c.AccessPointID)
	case err != nil:
		return nil, fmt.Errorf("access point %s does not answer: %w", c.AccessPointID, err)
	case len(models) == 0 && len(c.BaseURLs) > 0:
		return nil, noAccessError("any model of access point " + c.AccessPointID)
	}
	return models, nil
}

// keepCallable takes out of c the models that this person may not call on the
// protocol. It returns false if that leaves none of them.
func keepCallable(c *aiplex.AccessPointConnect, offered []aiplex.OfferedModel, protocol string) bool {
	speaks := func(m aiplex.ConnectModel) bool { return slices.Contains(m.Protocols, protocol) }
	before := slices.ContainsFunc(c.Models, speaks)
	c.Models = slices.DeleteFunc(c.Models, func(m aiplex.ConnectModel) bool {
		return speaks(m) && !slices.ContainsFunc(offered, func(o aiplex.OfferedModel) bool {
			return o.Name == m.Name && (o.Granted == nil || slices.Contains(o.Granted, protocol))
		})
	})
	return !before || slices.ContainsFunc(c.Models, speaks)
}

func joinClientProtocol(id string) string {
	for _, c := range joinClients {
		if c.id == id {
			return c.protocol
		}
	}
	return ""
}

func joinClientName(id string) string {
	for _, c := range joinClients {
		if c.id == id {
			return c.name
		}
	}
	return id
}

func applyJoin(cmd *cobra.Command, ap, root string, plans []clientPlan, yes bool) error {
	out := cmd.OutOrStdout()
	changed := 0
	for _, p := range plans {
		for _, c := range p.Plan.Changes {
			if c.Changed() {
				if changed++; changed == 1 {
					fmt.Fprintln(out, "\nFiles to change (your other settings stay as they are):")
				}
				fmt.Fprintf(out, "  %-12s %s\n", joinClientName(p.ID), c.Path)
			}
		}
	}
	var written []writtenClient
	if changed > 0 {
		question := fmt.Sprintf("Change %d file(s)? The originals are backed up under %s.", changed, root)
		if err := confirmWith(cmd, yes, question, "this edits your clients' configuration files", "cancelled; nothing was written"); err != nil {
			return err
		}
		var err error
		if written, err = applyAll(root, ap, plans); err != nil {
			return err
		}
	}
	fmt.Fprintln(out)
	for _, p := range plans {
		state := "was already connected"
		if slices.ContainsFunc(written, func(w writtenClient) bool { return w.id == p.ID }) {
			state = "is connected"
		}
		for _, c := range joinClients {
			if c.id == p.ID {
				fmt.Fprintf(out, "%s %s. Start it with: %s\n", c.name, state, c.command)
			}
		}
	}
	if len(written) > 0 {
		fmt.Fprintln(out, "Restart a client that is open now.")
	}
	for _, p := range plans {
		for _, w := range p.Plan.Conflicts {
			fmt.Fprintf(out, "Warning: %s\n", w)
		}
	}
	for _, name := range overridingEnv {
		if os.Getenv(name) != "" {
			fmt.Fprintf(out, "Warning: %s is set in this shell. Remove it: a client that you start here would use it instead of your sign-in.\n", name)
		}
	}
	for _, w := range written {
		fmt.Fprintf(out, "To undo: aiplex connect --undo --client %s\n", w.id)
	}
	return nil
}

// helperProgram is the path of this program for a client's configuration. A
// client started from an IDE or the Dock often has no PATH that leads to it.
// The path on the PATH is preferred to the file it points to, which a package
// manager replaces with each release.
func helperProgram() string {
	self, err := os.Executable()
	if err != nil || runtime.GOOS == "windows" {
		return "" // the configuration quotes paths for a POSIX shell
	}
	found, err := commandPath("aiplex")
	if err != nil {
		return self
	}
	a, errA := os.Stat(found)
	b, errB := os.Stat(self)
	abs, errAbs := filepath.Abs(found)
	if errA != nil || errB != nil || errAbs != nil || !os.SameFile(a, b) {
		return self
	}
	return abs
}
