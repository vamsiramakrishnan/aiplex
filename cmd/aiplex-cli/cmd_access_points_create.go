package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

type apCreateFlags struct {
	name                              string
	models, tools, callers            []string
	backends, strategies              []string
	retries, caches                   []string
	users, groups, agents             []string
	clients                           []string
	groupProvider                     string
	update                            bool
	expectedRevision                  uint64
	inputTokenLimit, outputTokenLimit int64
	thinkingSupported                 bool
	defaultTier                       string
}

func spAPCreateCmd() *cobra.Command {
	var f apCreateFlags
	cmd := &cobra.Command{
		Use:     "create <id> --model <name=surface[:native]> --tool <connection> [--allow-users ...]",
		Aliases: []string{"add"},
		Short:   "Create an access point from flags (or apply -f for a full spec)",
		Long: `Creates an access point: one URL (/ap/<id>/...) that serves the models and
tools you list to the callers you allow.

--model name=surface[:native] exposes a model of a model surface under a
client-facing name (native defaults to name). --tool exposes every permitted
tool of a tool connection (named <connection>__<tool> to callers).

Who may call: with no --allow-* flag every verified caller of the allowed
kinds (--callers, default user,agent,client) is admitted. Otherwise a caller
must match one of:
  --allow-users   a subject at your identity provider (as in the token's sub),
                  a known user's email (from the usage ledger), or a
                  principal-... ID (see: aiplex who --kind user)
  --allow-groups  a group of your identity provider (e.g. eng)
  --allow-agents  an agent ID (see: aiplex agents identity list <agent>)
--allow-clients additionally requires a registered client ID.

Groups and user subjects are qualified with the identity provider you are
signed in with, and the output names it. To admit the groups or users of
another configured user identity provider, name it with --group-provider
<user-provider-id> (see: aiplex identity user-providers list); its issuer and
principal pool are read from the API, and a provider that does not exist is
refused before anything is written.

Routing (see docs/reliability-and-routing.md): --backend name=surface[:native]
adds a backend to model <name>; repeat it to list backends in priority order
(the first is tried first; the others are fallbacks). --strategy
name=priority|weighted|lowest_cost picks the order, --retry name turns on
retries on the same backend with the defaults, and --cache name=ttl[:scope]
turns on the exact-match response cache (scope principal by default;
access_point shares cached answers between callers: only for prompts that
hold no personal data).

The access point is created new. --update replaces the whole specification of
an existing one at its current revision (the CLI reads it for you): models,
tools, allowed callers and settings you do not give again, including those set
with apply -f, are removed. --callers returns to its default (user, agent,
client), and with no --allow-* flag every verified caller of those kinds is
admitted. The output says Replaced and which revision the write expected.
--expected-revision with --update pins that revision instead of reading it, so
the write is refused (exit 5) if the access point has changed since; 0 requires
that it does not exist. For QoS classes, expose lists, weights and the other
routing settings use apply -f.`,
		Example: `  aiplex access-points create team --model mock-gpt=local-models --tool local-tools
  aiplex access-points create ide --model gpt-4o-mini=openai --model claude=claude:claude-sonnet-4-5 --allow-groups eng
  aiplex access-points create ci --model gpt-4o-mini=openai --callers agent --allow-agents ci-bot
  aiplex access-points create bob-only --model mock-gpt=local-models --allow-users bob --update
  aiplex access-points create entra-eng --model gpt-4o-mini=openai --allow-groups eng --group-provider entra
  aiplex access-points create ha --backend gpt=openai:gpt-4o-mini --backend gpt=azure:gpt-4o-mini --retry gpt --cache gpt=10m`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runAPCreate(cmd, args[0], f)
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&f.name, "name", "", "Display name")
	fl.StringArrayVar(&f.models, "model", nil, "Model to expose: name=surface[:native-model] (repeatable)")
	fl.StringArrayVar(&f.tools, "tool", nil, "Tool connection to expose (repeatable)")
	fl.StringSliceVar(&f.callers, "callers", []string{"user", "agent", "client"}, "Caller kinds admitted: user, agent, client")
	fl.StringSliceVar(&f.users, "allow-users", nil, "Users admitted (subject, email or principal ID; comma separated)")
	fl.StringSliceVar(&f.groups, "allow-groups", nil, "Groups admitted (comma separated)")
	fl.StringSliceVar(&f.agents, "allow-agents", nil, "Agent IDs admitted (comma separated)")
	fl.StringSliceVar(&f.clients, "allow-clients", nil, "Registered client IDs required (comma separated)")
	fl.StringVar(&f.groupProvider, "group-provider", "", groupProviderHelp)
	fl.StringArrayVar(&f.backends, "backend", nil, "Backend of a routed model: name=surface[:native-model] (repeatable, in priority order)")
	fl.StringArrayVar(&f.strategies, "strategy", nil, "Routing strategy of a model: name=priority|weighted|lowest_cost (repeatable)")
	fl.StringArrayVar(&f.retries, "retry", nil, "Turn on same-backend retries (defaults) for a model name (repeatable)")
	fl.StringArrayVar(&f.caches, "cache", nil, "Exact-match response cache for a model: name=ttl[:principal|access_point] (repeatable)")
	fl.BoolVar(&f.update, "update", false, "If the access point exists, replace its whole specification at the current revision (fields you omit are removed)")
	fl.Uint64Var(&f.expectedRevision, "expected-revision", 0, "With --update: revision the access point must be at (pinned, not read for you; 0 requires that it does not exist)")
	fl.Int64Var(&f.inputTokenLimit, "input-token-limit", 0, "Optional model input token limit capability")
	fl.Int64Var(&f.outputTokenLimit, "output-token-limit", 0, "Optional model output token limit capability")
	fl.BoolVar(&f.thinkingSupported, "thinking-supported", false, "Optional model extended thinking capability")
	fl.StringVar(&f.defaultTier, "default-tier", "", "Optional model default billing tier capability")
	return cmd
}

func buildAPModelCapabilities(cmd *cobra.Command, f apCreateFlags) (*modelapi.ModelCapabilities, error) {
	fl := cmd.Flags()
	if !fl.Changed("input-token-limit") && !fl.Changed("output-token-limit") && !fl.Changed("thinking-supported") && !fl.Changed("default-tier") {
		return nil, nil
	}
	caps := &modelapi.ModelCapabilities{}
	if fl.Changed("input-token-limit") {
		if f.inputTokenLimit <= 0 {
			return nil, usageError("--input-token-limit must be positive")
		}
		v := f.inputTokenLimit
		caps.InputTokenLimit = &v
	}
	if fl.Changed("output-token-limit") {
		if f.outputTokenLimit <= 0 {
			return nil, usageError("--output-token-limit must be positive")
		}
		v := f.outputTokenLimit
		caps.OutputTokenLimit = &v
	}
	if fl.Changed("thinking-supported") {
		v := f.thinkingSupported
		caps.ThinkingSupported = &v
	}
	if fl.Changed("default-tier") {
		caps.DefaultTier = strings.TrimSpace(f.defaultTier)
	}
	return caps, nil
}

func runAPCreate(cmd *cobra.Command, id string, f apCreateFlags) error {
	spec := aiplex.AccessPoint{ID: id, DisplayName: f.name, CallerKinds: nonEmpty(f.callers)}
	for _, k := range spec.CallerKinds {
		if k != "user" && k != "agent" && k != "client" {
			return usageError(fmt.Sprintf("--callers: %q is not a caller kind", k), "Use user, agent and/or client")
		}
	}
	caps, err := buildAPModelCapabilities(cmd, f)
	if err != nil {
		return err
	}
	for _, m := range f.models {
		name, rest, ok := strings.Cut(m, "=")
		if !ok || name == "" || rest == "" {
			return usageError(fmt.Sprintf("--model %q: write name=surface or name=surface:native-model", m), "Example: --model gpt-4o-mini=openai")
		}
		surface, native, _ := strings.Cut(rest, ":")
		if native == "" {
			native = name
		}
		spec.Models = append(spec.Models, aiplex.AccessPointModel{Name: name, SurfaceRef: surface, NativeModel: native, Capabilities: caps})
	}
	if err := applyRoutingFlags(&spec, f); err != nil {
		return err
	}
	if caps != nil {
		for i := range spec.Models {
			if spec.Models[i].Capabilities == nil {
				spec.Models[i].Capabilities = caps
			}
		}
	}
	for _, t := range f.tools {
		if t = strings.TrimSpace(t); t != "" {
			spec.Tools = append(spec.Tools, aiplex.AccessPointTool{ConnectionRef: t})
		}
	}
	if len(spec.Models)+len(spec.Tools) == 0 {
		return usageError("an access point needs at least one --model or --tool",
			"List surfaces with: aiplex llm surfaces list", "List tool connections with: aiplex mcp connections list")
	}
	rev, err := spPinRevision(cmd, f.expectedRevision, nil)
	if err != nil {
		return err
	}
	if rev.pinned && rev.value > 0 && !f.update {
		return usageError(fmt.Sprintf("--expected-revision %d names an existing access point, and create only creates", rev.value),
			"Add --update to replace its whole specification at that revision (fields you omit are removed)")
	}
	c := newClient()
	ctx := cmd.Context()
	var src *memberSource
	if len(nonEmpty(f.users))+len(nonEmpty(f.groups)) > 0 {
		resolved, err := resolveMemberSource(ctx, c, f.groupProvider, "--allow-users/--allow-groups")
		if err != nil {
			return err
		}
		used := false
		for _, u := range nonEmpty(f.users) {
			p, derived, err := resolveUserPrincipal(ctx, c, u, "--allow-users", resolved)
			if err != nil {
				return err
			}
			used = used || derived
			spec.Subjects.Principals = append(spec.Subjects.Principals, p)
		}
		if len(nonEmpty(f.groups)) > 0 {
			if resolved.issuer == "" {
				return usageError("--allow-groups needs a signed-in identity to know which identity provider the groups belong to", "Sign in (aiplex login, or eval \"$(aiplex dev env)\"), name the provider with --group-provider, or use apply -f with subjects.groups")
			}
			for _, g := range nonEmpty(f.groups) {
				spec.Subjects.Groups = append(spec.Subjects.Groups, resolved.group(g))
			}
			used = true
		}
		if used {
			src = &resolved
		}
	} else if f.groupProvider != "" {
		return usageError("--group-provider applies to --allow-groups and --allow-users; neither was given")
	}
	spec.Subjects.Agents = nonEmpty(f.agents)
	spec.Subjects.ClientRegistrations = nonEmpty(f.clients)

	if !rev.pinned {
		existing, err := c.GetAccessPoint(ctx, id)
		switch {
		case err == nil:
			if !f.update {
				return newCLIError(exitConflict, fmt.Sprintf("access point %q already exists (revision %d)", id, existing.Revision),
					"Replace its whole specification with the same command and --update (fields you omit are removed)",
					"Or edit it: aiplex access-points get "+id+" -o yaml > ap.yaml; aiplex access-points apply -f ap.yaml")
			}
			rev.read(existing.Revision)
		case spIsNotFound(err):
		default:
			return fmt.Errorf("read access point: %w", err)
		}
	}
	saved, err := c.PutAccessPoint(ctx, spec, rev.value)
	if err != nil {
		return fmt.Errorf("create access point %s: %w", id, err)
	}
	if spStructured(cmd, saved) {
		return nil
	}
	out := cmd.OutOrStdout()
	// A write at a positive revision replaced the whole specification.
	verb := "Created"
	if rev.value > 0 {
		verb = "Replaced"
	}
	fmt.Fprintf(out, "%s access point %s (revision %d): %s\n", verb, saved.ID, saved.Revision, resolveAPIURL()+"/ap/"+saved.ID)
	rev.print(out)
	if src != nil {
		fmt.Fprintln(out, src.note("Allowed groups and users were"))
	}
	fmt.Fprintf(out, "\nNext:\n  aiplex connect %s                 # client configuration\n  aiplex access-points get %s\n", saved.ID, saved.ID)
	return nil
}

// resolveUserPrincipal turns a subject, a known email or a principal ID into
// the canonical principal ID the access point matches on. derived reports
// whether the ID was derived from src (a subject at src's issuer and pool),
// rather than given or looked up. flag names the flag for error messages.
func resolveUserPrincipal(ctx context.Context, c *aiplex.Client, value, flag string, src memberSource) (principal string, derived bool, err error) {
	if strings.HasPrefix(value, "principal-") {
		return value, false, nil
	}
	if strings.Contains(value, "@") {
		if src.providerID != "" {
			// A known email comes from the usage ledger, whose principal IDs do
			// not reveal their issuer, so it cannot be tied to the named
			// provider. The provider identifies users by its subject claim.
			claim := src.subjectClaim
			if claim == "" {
				claim = "subject"
			}
			return "", false, usageError(fmt.Sprintf("%s %q: user identity provider %s identifies a user by their %q claim, not their email", flag, value, src.providerID, claim),
				"Pass the user's subject (the value of that claim in their token), for example "+flag+" 00u1abcdEXAMPLE",
				"Or pass their principal-... ID, which `aiplex who --kind user` shows after their first request")
		}
		page, err := c.ListOverviewSubjects(ctx, aiplex.OverviewSubjectsQuery{Kind: "user", Since: "30d"})
		if err == nil {
			for _, s := range page.Subjects {
				if strings.EqualFold(s.DisplayName, value) {
					return s.ID, false, nil
				}
			}
		}
		// Local mode: the dev issuer names a user "name" with the email
		// "name@localhost", so the subject is the part before the @.
		if name, domain, _ := strings.Cut(value, "@"); localDevAPI() && strings.EqualFold(domain, "localhost") && name != "" && src.issuer != "" {
			return src.principal(name), true, nil
		}
		// A configured user identity provider identifies users by the sub or oid
		// claim, never the email, so no principal can be derived from an email
		// without a directory lookup. Say what to pass instead.
		if providers, err := c.ListUserIdentityProviders(ctx); err == nil && len(providers) > 0 {
			var described []string
			for _, p := range providers {
				described = append(described, fmt.Sprintf("%s (issuer %s, subject claim %q)", p.ID, p.Issuer, p.SubjectClaim))
			}
			return "", false, usageError(fmt.Sprintf("%s %q: this deployment's user identity providers identify a user by their subject claim, not their email: %s", flag, value, strings.Join(described, "; ")),
				"Pass the user's subject (the value of that claim in their token) with --group-provider <id>, for example "+flag+" 00u1abcdEXAMPLE --group-provider "+providers[0].ID,
				"Or pass their principal-... ID, which `aiplex who --kind user` shows after their first request")
		}
		return "", false, usageError(fmt.Sprintf("%s %q: no known user has this email", flag, value),
			"Users become known after their first request; give their subject (the token's sub) or principal ID instead",
			"Under aiplex dev, a user from `aiplex dev token --user <name>` has the email <name>@localhost, so "+flag+" <name>@localhost works",
			"See known users with: aiplex who --kind user")
	}
	if src.issuer == "" {
		return "", false, usageError(fmt.Sprintf("%s %q: sign in first so the subject can be resolved at your identity provider, name the provider with --group-provider, or pass a principal-... ID", flag, value))
	}
	return src.principal(value), true, nil
}

// applyRoutingFlags turns --backend, --strategy, --retry and --cache into
// model entries.
func applyRoutingFlags(spec *aiplex.AccessPoint, f apCreateFlags) error {
	find := func(name string) *aiplex.AccessPointModel {
		for i := range spec.Models {
			if spec.Models[i].Name == name {
				return &spec.Models[i]
			}
		}
		return nil
	}
	for _, b := range f.backends {
		name, rest, ok := strings.Cut(b, "=")
		if !ok || name == "" || rest == "" {
			return usageError(fmt.Sprintf("--backend %q: write name=surface or name=surface:native-model", b), "Example: --backend gpt=openai:gpt-4o-mini --backend gpt=azure:gpt-4o-mini")
		}
		surface, native, _ := strings.Cut(rest, ":")
		if native == "" {
			native = name
		}
		m := find(name)
		if m == nil {
			spec.Models = append(spec.Models, aiplex.AccessPointModel{Name: name})
			m = &spec.Models[len(spec.Models)-1]
		} else if m.SurfaceRef != "" {
			return usageError(fmt.Sprintf("model %q is given with both --model and --backend", name), "List every backend with --backend name=surface[:native]")
		}
		m.Backends = append(m.Backends, aiplex.RoutingBackend{SurfaceRef: surface, NativeModel: native})
	}
	routingOf := func(flag, name string) (*aiplex.AccessPointModel, error) {
		m := find(name)
		if m == nil {
			return nil, usageError(fmt.Sprintf("%s %q: no model named %q (add it with --model or --backend)", flag, name, name))
		}
		if m.Routing == nil {
			m.Routing = &aiplex.RoutingPolicy{}
		}
		return m, nil
	}
	for _, v := range f.strategies {
		name, strategy, ok := strings.Cut(v, "=")
		if !ok || (strategy != "priority" && strategy != "weighted" && strategy != "lowest_cost") {
			return usageError(fmt.Sprintf("--strategy %q: write name=priority, name=weighted or name=lowest_cost", v))
		}
		m, err := routingOf("--strategy", name)
		if err != nil {
			return err
		}
		m.Routing.Strategy = strategy
	}
	for _, name := range f.retries {
		m, err := routingOf("--retry", name)
		if err != nil {
			return err
		}
		m.Routing.Retry = &aiplex.RoutingRetry{}
	}
	for _, v := range f.caches {
		name, rest, ok := strings.Cut(v, "=")
		ttl, scope, _ := strings.Cut(rest, ":")
		if !ok || ttl == "" || (scope != "" && scope != "principal" && scope != "access_point") {
			return usageError(fmt.Sprintf("--cache %q: write name=ttl or name=ttl:principal or name=ttl:access_point", v), "Example: --cache gpt=10m")
		}
		m := find(name)
		if m == nil {
			return usageError(fmt.Sprintf("--cache %q: no model named %q (add it with --model or --backend)", v, name))
		}
		m.Cache = &aiplex.ResponseCacheSet{TTL: ttl, Scope: scope}
	}
	return nil
}
