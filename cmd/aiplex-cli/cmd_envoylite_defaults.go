package main

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/pkg/cliconfig"
	"github.com/vamsiramakrishnan/aiplex/pkg/envoylite"
)

// Where `aiplex envoylite render --egress` puts the bridge: next to Envoy, on
// loopback, which is also how the Helm chart runs it (templates/egress.yaml).
const (
	defaultEgressExtProcUpstream = "http://127.0.0.1:9443"
	// defaultEgressIdentityHeader is the header callers put their own AIPlex
	// token in. The chart's egress.identityHeader has the same default.
	defaultEgressIdentityHeader = "x-aiplex-caller-token"
)

// envoyliteDefault is one value that render took from somewhere other than a
// flag, and where it came from.
type envoyliteDefault struct {
	Flag   string `json:"flag"`
	Value  string `json:"value"`
	Source string `json:"source"`
}

// applyEnvoyLiteDefaults fills the flags the caller left out from the CLI's
// target (--url, AIPLEX_URL, the current context), the context's saved access
// point, and a running `aiplex dev`. Explicit flags always win. It reports
// every setting that is still missing in one error.
//
// There is no tenant default: the API takes the tenant from each caller's
// verified token, never from configuration the edge sends.
func applyEnvoyLiteDefaults(cmd *cobra.Command, opts *envoyliteRenderOpts) ([]envoyliteDefault, error) {
	var used []envoyliteDefault
	changed := cmd.Flags().Changed
	cfg, _ := cliconfig.Load()
	var ctx *cliconfig.Context
	name := ""
	if cfg != nil {
		name = cfg.CurrentContext
		ctx, _ = cfg.Current()
	}
	target, source := targetURL(ctx, name)

	// Compose runs its own aiplex-api container, so only the other modes
	// point at the API the CLI talks to.
	if !changed("upstream") && source != "default" && opts.mode != envoylite.ModeDockerSidecar {
		origin, err := apiOrigin(target)
		if err != nil {
			return nil, usageError(fmt.Sprintf("the API URL from %s cannot be an Envoy upstream: %v", source, err),
				"Pass --upstream with the API origin (scheme, host and port only).")
		}
		opts.upstream = origin
		used = append(used, envoyliteDefault{"--upstream", origin, source})
	}
	if !changed("access-point") {
		if ap, from := savedAccessPoint(ctx, name, target); ap != "" {
			opts.accessPoint = ap
			used = append(used, envoyliteDefault{"--access-point", ap, from})
		}
	}

	var missing, hints []string
	if opts.enableIAP && strings.TrimSpace(opts.iapAudience) == "" {
		missing = append(missing, "--iap-audience")
		hints = append(hints, "--iap-audience: the IAP backend service audience, /projects/<number>/global/backendServices/<id>")
	}
	if opts.egress {
		if !changed("egress-proxy-ext-proc-upstream") {
			if opts.mode == envoylite.ModeStandalone {
				opts.egressProxyExtProcUp = defaultEgressExtProcUpstream
				used = append(used, envoyliteDefault{"--egress-proxy-ext-proc-upstream", defaultEgressExtProcUpstream, "--egress (bridge on loopback next to Envoy)"})
			} else {
				missing = append(missing, "--egress-proxy-ext-proc-upstream")
				hints = append(hints, "--egress-proxy-ext-proc-upstream: in --mode "+opts.mode+" the bridge runs in its own container; give its https:// gRPC origin")
			}
		}
		if !changed("egress-proxy-identity-header") && !opts.enableIAP && opts.egressProxyExtAuthzUp == "" {
			opts.egressProxyIdentityHeader = defaultEgressIdentityHeader
			used = append(used, envoyliteDefault{"--egress-proxy-identity-header", defaultEgressIdentityHeader, "--egress (no IAP or ext_authz identity source)"})
		}
	}
	if len(missing) > 0 {
		return nil, usageError("missing "+strings.Join(missing, ", "), hints...)
	}
	return used, nil
}

// apiOrigin reduces an API base URL to the origin Envoy can route to.
func apiOrigin(raw string) (string, error) {
	if !validAPIBase(raw) {
		return "", fmt.Errorf("not a valid API URL")
	}
	u, err := url.Parse(strings.TrimRight(raw, "/"))
	if err != nil {
		return "", err
	}
	if u.Path != "" {
		return "", fmt.Errorf("it has a base path (%s)", u.Path)
	}
	return u.Scheme + "://" + u.Host, nil
}

// savedAccessPoint is the access point saved on the current context when the
// CLI targets that context's API, or else the one a running `aiplex dev`
// seeded when the CLI targets it.
func savedAccessPoint(ctx *cliconfig.Context, name, target string) (string, string) {
	if ctx != nil && ctx.AccessPoint != "" && matchesContextURL(ctx, target) {
		return ctx.AccessPoint, "context " + name
	}
	st, _, err := readDevState()
	if err != nil || st == nil || st.AccessPoint == "" || !processAlive(st.PID) {
		return "", ""
	}
	if strings.TrimRight(st.URL, "/") != strings.TrimRight(target, "/") {
		return "", ""
	}
	return st.AccessPoint, "aiplex dev"
}

// egressBridgeCommand is the bridge command line that matches a standalone
// render, for the operator to run next to Envoy.
func egressBridgeCommand(opts envoyliteRenderOpts) string {
	api := opts.upstream
	if api == "" {
		api = "http://127.0.0.1:8080"
	}
	parts := []string{"aiplex-egress-extproc", "--aiplex-url", api, "--listen-addr", "127.0.0.1:9443"}
	if opts.egressProxyIdentityHeader != "" {
		parts = append(parts, "--identity-header", opts.egressProxyIdentityHeader)
	}
	if opts.accessPoint != "" {
		parts = append(parts, "--access-point", opts.accessPoint)
	}
	if len(opts.egressProxyExemptAuthHosts) > 0 {
		parts = append(parts, "--exempt-auth-hosts", strings.Join(opts.egressProxyExemptAuthHosts, ","))
	}
	return strings.Join(parts, " ")
}
