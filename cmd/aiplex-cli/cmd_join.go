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
	if f.device && link.provider != "" {
		return usageError("--device cannot be used with a link that names a provider", "Run it without --device, or take ?provider="+link.provider+" out of the link.")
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
	_, _ = fmt.Fprintf(out, "AIPlex at %s\n", link.base)
	j := &joiner{cmd: cmd, link: link, context: name, device: f.device, ids: ids, options: harness.Options{
		Home: home, Scope: "user", TokenHelper: true, HelperContext: name, HelperCommand: helperProgram()}}
	plan, err := j.prepare()
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "Access point %s\n", plan.accessPoint)
	for _, s := range plan.notes {
		_, _ = fmt.Fprintln(out, s)
	}
	return applyJoin(cmd, plan.accessPoint, root, plan.clients, f.yes)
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

// joiner is one run of aiplex join, for the context of the deployment.
type joiner struct {
	cmd     *cobra.Command
	link    joinLink
	context string
	device  bool
	ids     []string
	options harness.Options
	who     string // who the person was last told to be signed in as
}

// joinPlan is what a sign-in gets set up. limited says that a client was left
// alone for a reason that other access could remove.
type joinPlan struct {
	accessPoint string
	clients     []clientPlan
	notes       []string
	limited     bool
}

var (
	errNotSignedIn    = errors.New("not signed in")
	errNoAccess       = errors.New("no access")
	errNothingToSetUp = errors.New("nothing could be set up")
)

func nothingToSetUp(why []string) error {
	return &cliError{code: exitError, err: errNothingToSetUp, msg: errNothingToSetUp.Error(), hints: why}
}

// prepare finds a sign-in that has access, and plans the clients with it. It
// asks as little of the person as it can: first it uses the stored session,
// then it renews that one, and only then it opens the browser. A token says
// which groups the person was in when it was issued, so each step can find
// access that the one before did not have.
func (j *joiner) prepare() (joinPlan, error) {
	moreAccess := "Were you given more access? Sign in again with: aiplex login --context " + shellQuoteArg(j.context) + ", and run this command again."
	stored, err := storedSession(j.context)
	if err != nil {
		stored = nil
	}
	var plan joinPlan
	err = errNotSignedIn
	if stored != nil && j.lasts(stored) {
		if plan, err = j.planStored(); err == nil {
			if plan.limited {
				plan.notes = append(plan.notes, moreAccess)
			}
			return plan, nil
		}
		if errors.Is(err, errNothingToSetUp) {
			return joinPlan{}, nothingToSetUp(append(plan.notes, moreAccess))
		}
		if !errors.Is(err, errNotSignedIn) && !errors.Is(err, errNoAccess) {
			return joinPlan{}, err
		}
	}
	refusal := err
	if errors.Is(refusal, errNoAccess) {
		_, _ = fmt.Fprint(j.cmd.OutOrStdout(), "This sign-in has no access. Signing in again, in case that has changed.\n\n")
	}
	entry, err := signIn(j.cmd, j.context, j.link.base, signInOptions{device: j.device, provider: j.link.provider,
		choose: func(disc identityplex.LoginDiscovery) (*identityplex.LoginProviderMethod, error) {
			return chooseJoinProvider(j.cmd, disc, j.link)
		}})
	switch {
	case errors.Is(err, errNoSignIn) && stored != nil && stored.RefreshToken == "" && usable(stored, time.Now(), ""):
		return j.planUnrenewable(stored, err)
	case err != nil && errors.Is(refusal, errNoAccess):
		_, _ = fmt.Fprintf(j.cmd.ErrOrStderr(), "Signing in again did not work: %v\n", err)
		return joinPlan{}, refusal
	case err != nil:
		return joinPlan{}, err
	}
	plan, err = j.plan(entry)
	if errors.Is(err, errNotSignedIn) {
		return joinPlan{}, newCLIError(exitAuth, "you signed in, but the deployment does not accept that account",
			"Sign in with your company account. If you did, send this message to whoever sent you the link.")
	}
	// The clients of this machine may be using the stored session: one without
	// access does not take its place.
	if err == nil || stored == nil {
		if saveErr := storeSession(j.context, entry); saveErr != nil {
			return joinPlan{}, saveErr
		}
	}
	return plan, err
}

// lasts says whether the session can be renewed, and is from the provider that
// the link names, if it names one.
func (j *joiner) lasts(entry *cliconfig.TokenEntry) bool {
	return entry.RefreshToken != "" &&
		(j.link.provider == "" || entry.Renewal != nil && entry.Renewal.ProviderID == j.link.provider)
}

// planStored plans with the stored session, and with a renewed one if the first
// has less access than it could have.
func (j *joiner) planStored() (joinPlan, error) {
	current := func(refused string) (*cliconfig.TokenEntry, error) {
		ctx, cancel := context.WithTimeout(j.cmd.Context(), renewalTimeout)
		defer cancel()
		return currentSession(ctx, authHTTPClient(10*time.Second), j.context, j.link.base, time.Now, refused)
	}
	entry, err := current("")
	if err != nil {
		// A new sign-in settles this, and reports a deployment that is down.
		return joinPlan{}, errNotSignedIn
	}
	plan, err := j.plan(entry)
	if !plan.limited && !errors.Is(err, errNoAccess) && !errors.Is(err, errNotSignedIn) {
		return plan, err
	}
	renewed, renewErr := current(entry.AccessToken)
	if renewErr != nil {
		return plan, err
	}
	return j.plan(renewed) // the clients use this one from now on
}

// planUnrenewable plans with a stored token where there is no way to sign in.
func (j *joiner) planUnrenewable(stored *cliconfig.TokenEntry, noSignIn error) (joinPlan, error) {
	plan, err := j.plan(stored)
	if errors.Is(err, errNotSignedIn) {
		return joinPlan{}, noSignIn
	}
	end := "at some point"
	if exp := storedEntryExpiry(stored); !exp.IsZero() {
		end = "at " + exp.Local().Format("2006-01-02 15:04")
	}
	plan.notes = append(plan.notes, fmt.Sprintf("Warning: your token ends %s and cannot be renewed. Your clients stop working then, until you store a new one with: aiplex login --context %s --token-stdin", end, shellQuoteArg(j.context)))
	return plan, err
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
	_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "\nWhich account do you use at work?\n  %s\nNumber: ", strings.Join(hints, "\n  "))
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

func noAccessError(what string) error {
	return &cliError{code: exitAuth, err: errNoAccess, msg: "you have no access to " + what + " yet; your clients were not changed", hints: []string{
		"Ask whoever sent you the link to add you, then run the same command again.",
		"Not your work account? Sign out of it in your browser first."}}
}

// plan checks that the access point serves the person of this sign-in, and
// plans the files. It writes nothing. The error is errNotSignedIn if the
// deployment does not accept the token, and errNoAccess if calls would be
// refused.
func (j *joiner) plan(entry *cliconfig.TokenEntry) (joinPlan, error) {
	ctx := j.cmd.Context()
	api := withoutRedirects(clientForTarget(target{URL: j.link.base, Token: entry.AccessToken, Context: j.context}))
	var refused *aiplex.Error
	id, err := api.GetIdentity(ctx)
	if errors.As(err, &refused) && refused.StatusCode == http.StatusUnauthorized {
		return joinPlan{}, errNotSignedIn
	}
	if err != nil {
		return joinPlan{}, err
	}
	who := firstNonEmpty(id.Identity.Email, id.Identity.Subject)
	if who != j.who {
		j.who = who
		_, _ = fmt.Fprintf(j.cmd.OutOrStdout(), "Signed in as %s\n", who)
	}
	ap := j.link.accessPoint
	if ap == "" {
		if ap, err = onlyAccessPoint(ctx, api, j.link.base); err != nil {
			return joinPlan{}, err
		}
	}
	offered, err := offeredModels(ctx, api, ap, who)
	if err != nil {
		return joinPlan{}, err
	}
	plan := joinPlan{accessPoint: ap}
	denied := false
	for _, id := range j.ids {
		leave := func(why string) { plan.notes = append(plan.notes, joinClientName(id)+" was left alone: "+why) }
		target, _ := harness.FindTarget(id)
		c, err := api.ConnectAccessPoint(ctx, ap, target.ConnectClient)
		if errors.As(err, &refused) && refused.StatusCode == http.StatusUnprocessableEntity {
			// Nothing that this person may see speaks the client's protocol.
			plan.limited = true
			leave(refused.Message)
			continue
		}
		if noSuchAccessPoint(err) {
			return joinPlan{}, noAccessError(fmt.Sprintf("access point %s as %s", ap, who))
		}
		if err != nil {
			return joinPlan{}, fmt.Errorf("read access point %s: %w", ap, err)
		}
		if c.AccessPointID != ap {
			return joinPlan{}, newCLIError(exitError, "the deployment answered for another access point")
		}
		if !keepCallable(c, offered, joinClientProtocol(id)) {
			plan.limited, denied = true, true
			leave("you have no access yet to a model that it can use")
			continue
		}
		files, err := target.Plan(c, j.options)
		if err != nil {
			leave(err.Error())
			continue
		}
		plan.clients = append(plan.clients, clientPlan{ID: id, Plan: files})
	}
	if len(plan.clients) > 0 {
		return plan, nil
	}
	if denied {
		return plan, noAccessError("a model of access point " + ap + " that your clients can use")
	}
	return plan, nothingToSetUp(plan.notes)
}

func noSuchAccessPoint(err error) bool {
	var refused *aiplex.Error
	return errors.As(err, &refused) && (refused.StatusCode == http.StatusForbidden || refused.StatusCode == http.StatusNotFound)
}

// offeredModels asks the access point itself, on the path and with the token
// that the clients will use.
func offeredModels(ctx context.Context, api *aiplex.Client, ap, who string) ([]aiplex.OfferedModel, error) {
	models, err := api.ListAccessPointModels(ctx, ap)
	switch {
	case noSuchAccessPoint(err):
		return nil, noAccessError(fmt.Sprintf("access point %s as %s", ap, who))
	case err != nil:
		return nil, fmt.Errorf("access point %s does not answer: %w", ap, err)
	case len(models) == 0:
		return nil, noAccessError("any model of access point " + ap)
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
					_, _ = fmt.Fprintln(out, "\nFiles to change (your other settings stay as they are):")
				}
				_, _ = fmt.Fprintf(out, "  %-12s %s\n", joinClientName(p.ID), c.Path)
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
	_, _ = fmt.Fprintln(out)
	for _, p := range plans {
		state := "was already connected"
		if slices.ContainsFunc(written, func(w writtenClient) bool { return w.id == p.ID }) {
			state = "is connected"
		}
		for _, c := range joinClients {
			if c.id == p.ID {
				_, _ = fmt.Fprintf(out, "%s %s. Start it with: %s\n", c.name, state, c.command)
			}
		}
	}
	if len(written) > 0 {
		_, _ = fmt.Fprintln(out, "Restart a client that is open now.")
	}
	for _, p := range plans {
		for _, w := range p.Plan.Conflicts {
			_, _ = fmt.Fprintf(out, "Warning: %s\n", w)
		}
	}
	for _, name := range overridingEnv {
		if os.Getenv(name) != "" {
			_, _ = fmt.Fprintf(out, "Warning: %s is set in this shell. Remove it: a client that you start here would use it instead of your sign-in.\n", name)
		}
	}
	for _, w := range written {
		_, _ = fmt.Fprintf(out, "To undo: aiplex connect --undo --client %s\n", w.id)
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
