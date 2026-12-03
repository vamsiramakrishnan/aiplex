package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/internal/cliconfig"
	"github.com/vamsiramakrishnan/aiplex/internal/devstack"
)

// devState is what `aiplex dev` records for `aiplex dev env` while it runs.
// It holds no secrets; the token is in the encrypted credentials file.
type devState struct {
	URL         string   `json:"url"`
	Context     string   `json:"context"`
	AccessPoint string   `json:"access_point"`
	Model       string   `json:"model"`
	Protocol    string   `json:"protocol"`
	Provider    string   `json:"provider,omitempty"`
	Models      []string `json:"models,omitempty"`
	PID         int      `json:"pid"`
	IssuerURL   string   `json:"issuer_url,omitempty"`
	Federation  bool     `json:"federation,omitempty"`
	Console     string   `json:"console,omitempty"`
	ConsoleNote string   `json:"console_note,omitempty"`
	StartedAt   string   `json:"started_at,omitempty"`
	APILog      string   `json:"api_log,omitempty"`
	DevLog      string   `json:"dev_log,omitempty"`
	Quota       bool     `json:"quota,omitempty"`
	QuotaTariff bool     `json:"quota_tariff,omitempty"`
	OTel        string   `json:"otel,omitempty"`
}

func devStatePath() (string, error) {
	dir, err := cliconfig.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "dev.json"), nil
}

func devCmd() *cobra.Command {
	var (
		port, consolePort  int
		provider, keyEnv   string
		model, apiBin      string
		contextName        string
		noConsole, open    bool
		noTools, detach    bool
		noDefaultOrigins   bool
		quota, quotaTariff bool
		persist            bool
		allowOrigins       []string
		otelEndpoint       string
	)
	cmd := &cobra.Command{
		Use:   "dev",
		Short: "Start a local stack with a mock agent, models and MCP tools",
		Long: `Run a mock agent, model providers and MCP tools locally. Connect an existing
coding harness with "aiplex connect local --client codex".

What runs, all on 127.0.0.1 and in memory (or SQLite WAL when --persist is set):
  - aiplex-api in development mode (in-memory stores by default, or SQLite WAL with --persist)
  - a local token issuer: you are "developer@localhost" with the admin role
  - a built-in mock agent runtime (Google Agent Runtime query wire, deterministic)
    behind the agent connection "local-agent"; its bearer token is random per run
  - a built-in mock model provider with four deterministic models, one per
    wire: mock-gpt (OpenAI Chat Completions), mock-responses (OpenAI
    Responses), mock-claude (Anthropic Messages) and mock-gemini (Gemini
    generateContent), so Claude Code, Codex and the OpenAI, Anthropic and
    Google SDKs all work with no key (or a real provider with --provider and
    --api-key-env, which exposes one model)
  - a built-in MCP server with three tools (echo, add, reset_counter), and a
    second one that refuses requests without an API key
  - stand-in identity providers for federation (a workforce one, a workload
    one and one nobody configures), served on loopback; the API trusts them
    only after you configure them (see "aiplex dev token --help")
  - the Console, when this binary carries a built Console

What is created through the normal APIs:
  - model surfaces "local-models", "local-responses", "local-messages" and
    "local-gemini", access point "local", tool connections "local-tools" and
    "local-tools-keyed" (its key is held as a secret reference, never in the
    connection) and, for the mock models, placeholder prices

To see role-based behaviour, "aiplex dev token --user bob [--role deployer]" mints
a token for a second caller (bob@localhost) from the same local issuer; use it
as AIPLEX_TOKEN. Only your own developer token can ask for one, and only from
this machine.

The CLI context "local" is created and made current while this runs. The
previous context is restored when you stop it.

--detach runs it in the background; stop it with
"aiplex dev stop" and check it with "aiplex dev status". Two logs are kept:
~/.aiplex/dev-api.log holds what aiplex-api prints (requests, errors) and, for
a background run, ~/.aiplex/dev.log holds what aiplex dev itself prints (this
summary and its messages). When aiplex dev stops
or is killed, the local API stops with it.

The local API calls only loopback upstreams and (unless --no-default-origins is
set) the public OpenAI, Anthropic and Gemini APIs; allow another origin with
--allow-origin https://host.

--otel URL exports OpenTelemetry traces and metrics over OTLP/HTTP to a
collector you run (for example Jaeger on http://127.0.0.1:4318). Without it
nothing is exported; OTEL_* variables already in your environment are passed
to the local API unchanged.

A real provider key is read from the environment variable you name with
--api-key-env. It is passed only to the local API process's environment; it
is never printed, accepted as a flag value, or written to disk.`,
		Example: `  aiplex dev
  aiplex dev --persist        # keep resources, usage ledger and audit log in SQLite WAL
  aiplex dev --quota          # count mock requests
  aiplex dev --quota-tariff   # price model and tool calls for a shared USD budget
  aiplex dev --detach && aiplex dev status
  aiplex dev --provider openai --api-key-env OPENAI_API_KEY
  aiplex dev --provider anthropic --api-key-env ANTHROPIC_API_KEY --model claude-haiku-4-5
  aiplex dev --otel http://127.0.0.1:4318    # traces and metrics to a local collector or Jaeger
  eval "$(aiplex dev env)"    # in another terminal: AIPLEX_URL, AIPLEX_TOKEN, OPENAI_BASE_URL, ...`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			o := devOptions{port: port, consolePort: consolePort, provider: provider, keyEnv: keyEnv, model: model, apiBin: apiBin, contextName: contextName, noConsole: noConsole, open: open, noTools: noTools, noDefaultOrigins: noDefaultOrigins, allowOrigins: allowOrigins, otel: otelEndpoint, quota: quota, quotaTariff: quotaTariff, persist: persist}
			if err := refuseIfDevRunning(); err != nil {
				return err
			}
			if detach {
				return runDevDetached(cmd, o)
			}
			return runDev(cmd.Context(), o)
		},
	}
	cmd.Flags().IntVar(&port, "port", 8080, "API port on 127.0.0.1")
	cmd.Flags().IntVar(&consolePort, "console-port", 9090, "Console port on 127.0.0.1")
	cmd.Flags().StringVar(&provider, "provider", "mock", "Model provider: mock, openai, anthropic or gemini")
	cmd.Flags().StringVar(&keyEnv, "api-key-env", "", "Name of the environment variable that holds the provider API key (not the key itself)")
	cmd.Flags().StringVar(&model, "model", "", fmt.Sprintf("Model to expose (defaults: mock %s, OpenAI %s, Anthropic %s, Gemini %s)", devstack.DefaultModel("mock"), devstack.DefaultModel("openai"), devstack.DefaultModel("anthropic"), devstack.DefaultModel("gemini")))
	cmd.Flags().StringVar(&apiBin, "api-bin", "", "Path to the aiplex-api binary (default: next to this binary, then PATH; built from source when run in the repository)")
	cmd.Flags().StringVar(&contextName, "context", "local", "CLI context to create for the local API")
	cmd.Flags().BoolVar(&noConsole, "no-console", false, "Do not serve the Console")
	cmd.Flags().BoolVar(&open, "open", false, "Open the Console in a browser")
	cmd.Flags().BoolVar(&quota, "quota", false, "Turn QuotaPlex on for the mock surfaces and tools so budgets that count requests work (mock provider only; counters reset when the API restarts)")
	cmd.Flags().BoolVar(&quotaTariff, "quota-tariff", false, "Enable QuotaPlex with mock USD prices per call across seeded mock model surfaces (0.001) and tool connections (0.002)")
	cmd.Flags().BoolVar(&persist, "persist", false, "Persist local resources, usage ledger, quotas, and audit log in SQLite WAL (~/.aiplex/dev/aiplex.db)")
	cmd.Flags().BoolVar(&noTools, "no-tools", false, "Do not start the built-in MCP server's tool connection")
	cmd.Flags().BoolVar(&noDefaultOrigins, "no-default-origins", false, "Do not pre-allow public OpenAI, Anthropic and Gemini API origins (only loopback and explicit --allow-origin values)")
	cmd.Flags().BoolVarP(&detach, "detach", "d", false, "Run in the background; stop with: aiplex dev stop")
	cmd.Flags().StringSliceVar(&allowOrigins, "allow-origin", nil, "Extra upstream origin the local API may call, e.g. https://mcp.example.com (repeatable)")
	cmd.Flags().StringVar(&otelEndpoint, "otel", "", "Export OpenTelemetry traces and metrics (OTLP/HTTP) to this collector endpoint, e.g. http://127.0.0.1:4318")
	cmd.AddCommand(devTryCmd(), devEnvCmd(), devStatusCmd(), devStopCmd(), devTokenCmd())
	return cmd
}

type devOptions struct {
	port, consolePort  int
	provider, keyEnv   string
	model, apiBin      string
	contextName        string
	noConsole, open    bool
	noTools            bool
	noDefaultOrigins   bool
	quota, quotaTariff bool
	persist            bool
	allowOrigins       []string
	otel               string
}

func runDev(parent context.Context, o devOptions) error {
	if parent == nil {
		parent = context.Background()
	}
	if strings.Contains(o.keyEnv, "=") || (o.keyEnv != "" && !validEnvName(o.keyEnv)) {
		return fmt.Errorf("--api-key-env takes the NAME of an environment variable (for example OPENAI_API_KEY), not a key")
	}
	if o.provider == "mock" && o.keyEnv != "" {
		return fmt.Errorf("--api-key-env applies to a real provider; add --provider openai, anthropic or gemini")
	}
	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer stop()

	bin, err := findAPIBinary(ctx, o.apiBin)
	if err != nil {
		return err
	}
	logPath, logFile, err := devLogFile()
	if err != nil {
		return err
	}
	defer logFile.Close()

	fmt.Println()
	fmt.Println("  AIPlex local development")
	fmt.Println()
	started := time.Now()
	var origins []string
	if !o.noConsole {
		p := strconv.Itoa(o.consolePort)
		origins = []string{"http://127.0.0.1:" + p, "http://localhost:" + p}
	}
	extra, err := devAllowedOriginsWithDefaults(o.allowOrigins, !o.noDefaultOrigins)
	if err != nil {
		return err
	}
	// OTEL_* variables already in the environment reach the API unchanged;
	// --otel sets the OTLP endpoint on top of them.
	apiEnv, err := devOTelEnv(o.otel)
	if err != nil {
		return err
	}
	if o.persist {
		dir, err := cliconfig.Dir()
		if err != nil {
			return err
		}
		dbDir := filepath.Join(dir, "dev")
		if err := os.MkdirAll(dbDir, 0o700); err != nil {
			return fmt.Errorf("create dev storage dir: %w", err)
		}
		dbPath := filepath.Join(dbDir, "aiplex.db")
		apiEnv = append(apiEnv, "AIPLEX_STORAGE_BACKEND=sqlite", "AIPLEX_SQLITE_PATH="+dbPath)
	}
	stack, err := devstack.Start(ctx, devstack.Options{APIBinary: bin, Port: o.port, Provider: o.provider, APIKeyEnv: o.keyEnv, Log: logFile, ConsoleOrigins: origins, ExtraOrigins: extra, Env: apiEnv, Quota: o.quota, QuotaNoTools: o.noTools, QuotaTariff: o.quotaTariff})
	if err != nil {
		return fmt.Errorf("%w\n  API log: %s", err, logPath)
	}
	defer stack.Stop()
	seeded, err := stack.Seed(ctx, devstack.SeedOptions{Provider: o.provider, Model: o.model, NoTools: o.noTools, Upsert: o.persist})
	if err != nil {
		return fmt.Errorf("seed local resources: %w\n  API log: %s", err, logPath)
	}

	previous, err := useDevContext(o.contextName, stack.APIURL, stack.Token)
	if err != nil {
		return err
	}
	defer restoreContext(o.contextName, previous)

	consoleURL := ""
	consoleNote := ""
	if !o.noConsole {
		consoleURL, consoleNote = startDevConsole(ctx, stack.APIURL, stack.Token, o.consolePort)
	}
	statePath, _ := devStatePath()
	state := devState{URL: stack.APIURL, Context: o.contextName, AccessPoint: seeded.AccessPoint, Model: seeded.Model, Protocol: seeded.Protocol, IssuerURL: stack.IssuerURL, Federation: stack.Federation != nil, Provider: seeded.Provider, Models: seededModelNames(seeded), PID: os.Getpid(), Console: consoleURL, ConsoleNote: consoleNote, StartedAt: time.Now().UTC().Format(time.RFC3339Nano), APILog: logPath, DevLog: detachedLogPath(), Quota: o.quota, QuotaTariff: o.quotaTariff, OTel: devOTelEndpoint(o.otel)}
	if raw, e := json.MarshalIndent(state, "", "  "); e == nil && statePath != "" {
		_ = os.WriteFile(statePath, raw, 0o600)
		defer os.Remove(statePath)
	}

	printDevSummary(stack, seeded, o, previous, consoleURL, consoleNote, logPath, time.Since(started), os.Getenv(devDetachedEnv) != "")
	if consoleURL != "" && o.open {
		_ = openBrowser(consoleURL)
	}

	select {
	case <-ctx.Done():
		fmt.Println()
		fmt.Println("  Stopping...")
	case <-stack.Exited():
		return fmt.Errorf("aiplex-api exited unexpectedly (%v); see %s", stack.ExitErr(), logPath)
	}
	return nil
}

// detachedLogPath is where a background aiplex dev writes its own output, or ""
// when it runs in a terminal.
func detachedLogPath() string {
	if os.Getenv(devDetachedEnv) == "" {
		return ""
	}
	dir, err := cliconfig.Dir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "dev.log")
}

func validEnvName(name string) bool {
	for i, r := range name {
		if !(r == '_' || (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (i > 0 && r >= '0' && r <= '9')) {
			return false
		}
	}
	return name != ""
}

func devLogFile() (string, *os.File, error) {
	dir, err := cliconfig.Dir()
	if err != nil {
		return "", nil, err
	}
	path := filepath.Join(dir, "dev-api.log")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return "", nil, err
	}
	return path, f, nil
}

// findAPIBinary resolves aiplex-api: the flag, AIPLEX_API_BIN, next to this
// executable, a fresh build when run inside the source repository, then PATH.
func findAPIBinary(ctx context.Context, flag string) (string, error) {
	if flag != "" {
		return requireExecutable(flag)
	}
	if env := os.Getenv("AIPLEX_API_BIN"); env != "" {
		return requireExecutable(env)
	}
	name := "aiplex-api"
	if exe, err := os.Executable(); err == nil {
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		sibling := filepath.Join(filepath.Dir(exe), name)
		if _, err := os.Stat(sibling); err == nil {
			return sibling, nil
		}
	}
	if root := sourceRoot(); root != "" {
		if _, err := exec.LookPath("go"); err == nil {
			dir, err := cliconfig.Dir()
			if err != nil {
				return "", err
			}
			out := filepath.Join(dir, "bin", name)
			fmt.Println("  Building aiplex-api from", root, "...")
			build := exec.CommandContext(ctx, "go", "build", "-o", out, "./cmd/aiplex-api")
			build.Dir = root
			build.Stdout, build.Stderr = os.Stderr, os.Stderr
			if err := build.Run(); err != nil {
				return "", fmt.Errorf("build aiplex-api: %w", err)
			}
			return out, nil
		}
	}
	if path, err := exec.LookPath(name); err == nil {
		return path, nil
	}
	return "", fmt.Errorf("aiplex-api not found. Install it next to the aiplex CLI (release archives include it), run `make build` in the source repository, or pass --api-bin PATH")
}

// findAPIBinaryQuiet locates aiplex-api without building it.
func findAPIBinaryQuiet() (string, error) {
	if env := os.Getenv("AIPLEX_API_BIN"); env != "" {
		return requireExecutable(env)
	}
	name := "aiplex-api"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if exe, err := os.Executable(); err == nil {
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		sibling := filepath.Join(filepath.Dir(exe), name)
		if _, err := os.Stat(sibling); err == nil {
			return sibling, nil
		}
	}
	return exec.LookPath(name)
}

func requireExecutable(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return "", fmt.Errorf("aiplex-api binary %q not found", path)
	}
	return path, nil
}

// sourceRoot returns the repository root when the working directory is inside
// the AIPlex source tree.
func sourceRoot() string {
	dir, err := os.Getwd()
	if err != nil {
		return ""
	}
	for {
		data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
		if err == nil {
			if strings.Contains(string(data), "module github.com/vamsiramakrishnan/aiplex\n") {
				if _, err := os.Stat(filepath.Join(dir, "cmd", "aiplex-api")); err == nil {
					return dir
				}
			}
			return ""
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// useDevContext creates the local context with its token and makes it
// current. It returns the previously current context.
func useDevContext(name, url, tok string) (string, error) {
	cfg, err := cliconfig.Load()
	if err != nil {
		return "", fmt.Errorf("load CLI config: %w", err)
	}
	previous := cfg.CurrentContext
	if previous == name {
		previous = ""
	}
	cfg.SetContext(name, url, "", "", "")
	if err := cfg.Save(); err != nil {
		return "", fmt.Errorf("save CLI config: %w", err)
	}
	creds, err := cliconfig.LoadCredentials()
	if err != nil {
		return "", fmt.Errorf("load CLI credentials: %w", err)
	}
	creds.SetToken(name, &cliconfig.TokenEntry{AccessToken: tok, TokenType: "bearer", ExpiresAt: time.Now().Add(devstack.DevTokenTTL).UTC().Format(time.RFC3339)})
	if err := creds.Save(); err != nil {
		return "", fmt.Errorf("save CLI credentials: %w", err)
	}
	return previous, nil
}

// restoreContext switches back to the context that was current before
// `aiplex dev` and removes the local context's token, which is useless once
// the local issuer's key is gone.
func restoreContext(name, previous string) {
	if creds, err := cliconfig.LoadCredentials(); err == nil {
		delete(creds.Tokens, name)
		_ = creds.Save()
	}
	cfg, err := cliconfig.Load()
	if err != nil {
		return
	}
	if previous != "" {
		if _, ok := cfg.Contexts[previous]; ok && cfg.CurrentContext == name {
			cfg.CurrentContext = previous
			if cfg.Save() == nil {
				fmt.Printf("  Restored CLI context %q.\n", previous)
			}
		}
	}
}

func startDevConsole(ctx context.Context, apiURL, tok string, port int) (string, string) {
	if !consoleBuilt() {
		return "", "not in this binary (a source build without Node). Release binaries include it;\n                 from source: make console && make build (Node 22), then restart aiplex dev"
	}
	handler, err := consoleHandler(apiURL, tok)
	if err != nil {
		return "", err.Error()
	}
	l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return "", fmt.Sprintf("port %d is in use; pass --console-port", port)
	}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(l) }()
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	return "http://" + l.Addr().String(), ""
}

func printDevSummary(s *devstack.Stack, seeded *devstack.Seeded, o devOptions, previous, consoleURL, consoleNote, logPath string, took time.Duration, detached bool) {
	row := func(label, value string) { fmt.Printf("  %-14s %s\n", label, value) }
	storageNote := "in memory"
	if o.persist {
		storageNote = "sqlite WAL"
	}
	row("API", s.APIURL+"  (development mode, "+storageNote+", loopback only)")
	row("You", devstack.DevEmail+"  (admin; token from a local issuer, valid 12h)")
	if seeded.AgentConnection != "" {
		row("Agent", seeded.AgentConnection+"  (mock agent runtime on loopback; try: aiplex a2a invoke "+seeded.AgentConnection+" --operation query)")
	}
	switch seeded.Provider {
	case "mock":
		names, wires := make([]string, 0, len(seeded.Models)), make([]string, 0, len(seeded.Models))
		for _, m := range seeded.Models {
			names = append(names, m.Name)
			wires = append(wires, devWireLabel(m.Protocol))
		}
		row("Models", strings.Join(names, ", ")+"  (built-in mock provider, no API key)")
		row("", "wires: "+strings.Join(wires, ", "))
		row("Mock B", s.ModelsBURL+"  (a second mock provider for routing; models named *-fault-* fail on demand)")
	default:
		row("Model", seeded.Model+"  via "+seeded.Provider+" (key from $"+o.keyEnv+")")
	}
	if seeded.Connection != "" {
		row("Tools", seeded.Connection+": "+strings.Join(seeded.Tools, ", ")+"  (built-in MCP server)")
		row("Keyed tools", seeded.KeyedConnection+"  (API key from a secret reference; try: aiplex mcp connections test "+seeded.KeyedConnection+")")
	}
	if s.Federation != nil {
		row("Identity", devstack.IdentitySummary())
	}
	row("Access point", seeded.AccessPoint+"  ->  "+s.APIURL+"/ap/"+seeded.AccessPoint)
	if seeded.Price != "" {
		row("Price", "placeholder rates for each mock model, so estimated cost shows in usage")
	} else {
		row("Price", "none (prices are your contracted rates: aiplex usage prices set -f price.json)")
		if hint := devPriceHint(seeded.Provider, seeded.Model); hint != "" {
			row("", hint)
		}
	}
	switch {
	case o.quotaTariff:
		tariff := "0.001 USD per seeded mock model request"
		if seeded.Connection != "" {
			tariff += ", 0.002 USD per seeded mock tool call"
		}
		row("Quota", "request counts and mock cost budgets ("+tariff+")")
	case o.quota:
		row("Quota", "request counts (try: aiplex budgets create team --unit requests --amount 100 --window day --access-point local)")
	default:
		row("Quota", "off (use --quota for request counts or --quota-tariff for mock cost budgets)")
	}
	ctxNote := "\"" + o.contextName + "\" (current"
	if previous != "" {
		ctxNote += "; \"" + previous + "\" is restored when you stop"
	}
	row("CLI context", ctxNote+")")
	if consoleURL != "" {
		row("Console", consoleURL)
	} else if !o.noConsole {
		row("Console", consoleNote)
	}
	if endpoint := devOTelEndpoint(o.otel); endpoint != "" {
		row("Telemetry", endpoint+"  (OTLP traces and metrics; trace_id is on each request log line and usage record)")
	}
	row("API log", logPath+"  (what aiplex-api prints: requests, errors, startup)")
	if detached {
		if dir, err := cliconfig.Dir(); err == nil {
			row("Dev log", filepath.Join(dir, "dev.log")+"  (what aiplex dev prints: this summary and its own messages)")
		}
	}
	fmt.Println()
	fmt.Println("  WARNING: development mode serves unauthenticated requests as admin; never expose, tunnel or proxy " + strings.TrimPrefix(s.APIURL, "http://") + ".")
	if detached {
		fmt.Printf("\n  Ready in %.1fs. Try next:\n\n", took.Seconds())
	} else {
		fmt.Printf("\n  Ready in %.1fs. Try next, in another terminal:\n\n", took.Seconds())
	}
	if seeded.Provider == "mock" {
		fmt.Println("    # 1. Send a model request and see its usage record")
		fmt.Println("    aiplex dev try")
	} else {
		fmt.Println("    # 1. Send a model request through the access point")
		fmt.Println(`    eval "$(aiplex dev env)"`)
		for _, line := range devTryLines(seeded) {
			fmt.Println("    " + line)
		}
	}
	fmt.Println()
	fmt.Println("    # 2. See what it cost and who made it")
	fmt.Println("    aiplex usage records")
	fmt.Println()
	fmt.Println("    # Preview the configuration for your coding harness")
	fmt.Println("    aiplex connect " + seeded.AccessPoint + " --client codex      # or claude-code, gemini-cli, antigravity, branchyard")
	fmt.Println()
	if consoleURL != "" {
		fmt.Println("    # 3. Open the Console (URL also shown by: aiplex dev status)")
		fmt.Println("    " + openCommand() + " " + consoleURL)
	} else {
		fmt.Println("    # 3. Point an MCP client or IDE at it, and see where the Console is")
		fmt.Println("    aiplex connect " + seeded.AccessPoint)
		fmt.Println("    aiplex dev status")
	}
	fmt.Println()
	if seeded.Protocol == "openai-chat" {
		fmt.Println("    # 4. Optional: see what a caller with no role gets. Admission lets it reach the")
		fmt.Println("    #    access point; calling a model also needs a grant from you (steps b and c)")
		fmt.Println(`    eval "$(aiplex dev env)"`)
		fmt.Println("    aiplex access-points create team --model " + seeded.Model + "=" + seeded.Surface + " --allow-users bob@localhost")
		fmt.Println("    BOB=$(aiplex dev token --user bob)    # a: its stderr names bob's principal ID")
		fmt.Println("    aiplex agents user-scopes set PRINCIPAL_ID --scopes llm:model:" + seeded.Model + ",llm:surface:" + seeded.Surface + ":*   # b")
		fmt.Println("    curl -s \"$AIPLEX_URL/ap/team/v1/chat/completions\" -H \"Authorization: Bearer $BOB\" \\")
		fmt.Println("      -H \"Content-Type: application/json\" -d '{\"model\":\"" + seeded.Model + "\",\"messages\":[{\"role\":\"user\",\"content\":\"Hi\"}]}'   # c")
		fmt.Println()
	}

	if detached {
		fmt.Println("  Running in the background. Stop it with: aiplex dev stop")
	} else if o.persist {
		fmt.Println("  Press Ctrl+C to stop. State is persisted in SQLite WAL (~/.aiplex/dev/aiplex.db).")
	} else {
		fmt.Println("  Press Ctrl+C to stop. State is in memory and is discarded on stop.")
	}
}

// devWireLabel is the short name of a model wire protocol for the summary.
func devWireLabel(protocol string) string {
	switch protocol {
	case "openai-chat":
		return "OpenAI Chat"
	case "openai-responses":
		return "OpenAI Responses"
	case "anthropic-messages":
		return "Anthropic Messages"
	case "google-genai":
		return "Gemini generateContent"
	}
	return protocol
}

// openCommand is the shell command that opens a URL on this OS.
func openCommand() string {
	switch runtime.GOOS {
	case "darwin":
		return "open"
	case "windows":
		return "start"
	}
	return "xdg-open"
}

// devTryLines are the example requests for the seeded wire.
func devTryLines(seeded *devstack.Seeded) []string {
	ap := `"$AIPLEX_URL/ap/` + seeded.AccessPoint
	switch seeded.Protocol {
	case "anthropic-messages":
		return []string{
			"curl -s " + ap + `/v1/messages" \`,
			`  -H "x-api-key: $AIPLEX_TOKEN" -H "anthropic-version: 2023-06-01" -H "Content-Type: application/json" \`,
			`  -d '{"model":"` + seeded.Model + `","max_tokens":256,"messages":[{"role":"user","content":"Hello"}]}'`,
			"# (any Anthropic SDK works too: the eval line sets ANTHROPIC_BASE_URL and ANTHROPIC_API_KEY)",
		}
	case "google-genai":
		return []string{
			"curl -s " + ap + `/v1beta/models/` + seeded.Model + `:generateContent" \`,
			`  -H "x-goog-api-key: $AIPLEX_TOKEN" -H "Content-Type: application/json" \`,
			`  -d '{"contents":[{"role":"user","parts":[{"text":"Hello"}]}]}'`,
		}
	}
	return []string{
		"curl -s " + ap + `/v1/chat/completions" \`,
		`  -H "Authorization: Bearer $AIPLEX_TOKEN" -H "Content-Type: application/json" \`,
		`  -d '{"model":"` + seeded.Model + `","messages":[{"role":"user","content":"Hello"}]}'`,
		"# (any OpenAI SDK works too: the eval line sets OPENAI_BASE_URL and OPENAI_API_KEY)",
	}
}

func devEnvCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "env",
		Short: "Print shell exports for the running `aiplex dev` (use: eval \"$(aiplex dev env)\")",
		Long: `Prints AIPLEX_URL and AIPLEX_TOKEN for the running local API, and the base URL
and key variables that OpenAI and Anthropic SDKs read, pointed at the local
access point. The token is the local developer token; it is accepted only by
the local API that issued it and expires when that API stops.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			st, _, err := readDevState()
			if err != nil {
				return err
			}
			if st == nil {
				return fmt.Errorf("no local AIPlex is running; start one with: aiplex dev")
			}
			if !devReachable(st.URL) {
				return fmt.Errorf("the local AIPlex at %s is not responding; start it with: aiplex dev", st.URL)
			}
			bearer, err := devStoredToken(st.Context)
			if err != nil {
				return err
			}
			ap := st.URL + "/ap/" + st.AccessPoint
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "export AIPLEX_URL=%s\n", shellQuote(st.URL))
			fmt.Fprintf(w, "export AIPLEX_TOKEN=%s\n", shellQuote(bearer))
			switch {
			case st.Provider == "mock":
				// The mock serves every wire: export each SDK family.
				fmt.Fprintf(w, "export OPENAI_BASE_URL=%s\n", shellQuote(ap+"/v1"))
				fmt.Fprintln(w, `export OPENAI_API_KEY="$AIPLEX_TOKEN"`)
				fmt.Fprintf(w, "export ANTHROPIC_BASE_URL=%s\n", shellQuote(ap))
				fmt.Fprintln(w, `export ANTHROPIC_API_KEY="$AIPLEX_TOKEN"`)
				fmt.Fprintf(w, "export GOOGLE_GEMINI_BASE_URL=%s\n", shellQuote(ap))
				fmt.Fprintln(w, `export GEMINI_API_KEY="$AIPLEX_TOKEN"`)
			case st.Protocol == "anthropic-messages":
				fmt.Fprintf(w, "export ANTHROPIC_BASE_URL=%s\n", shellQuote(ap))
				fmt.Fprintln(w, `export ANTHROPIC_API_KEY="$AIPLEX_TOKEN"`)
			case st.Protocol == "google-genai":
				fmt.Fprintf(w, "export GOOGLE_GEMINI_BASE_URL=%s\n", shellQuote(ap))
				fmt.Fprintln(w, `export GEMINI_API_KEY="$AIPLEX_TOKEN"`)
			default:
				fmt.Fprintf(w, "export OPENAI_BASE_URL=%s\n", shellQuote(ap+"/v1"))
				fmt.Fprintln(w, `export OPENAI_API_KEY="$AIPLEX_TOKEN"`)
			}
			return nil
		},
	}
}

func devStoredToken(contextName string) (string, error) {
	creds, err := cliconfig.LoadCredentials()
	if err != nil {
		return "", err
	}
	entry := creds.GetToken(contextName)
	if entry == nil || entry.AccessToken == "" {
		return "", fmt.Errorf("no token stored for context %q; restart: aiplex dev", contextName)
	}
	return entry.AccessToken, nil
}

func devReachable(url string) bool {
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(url + "/healthz")
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp.StatusCode == 200
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func seededModelNames(seeded *devstack.Seeded) []string {
	names := make([]string, 0, len(seeded.Models))
	for _, m := range seeded.Models {
		names = append(names, m.Name)
	}
	return names
}

// devOTelEnv validates --otel and returns the API environment it sets. The
// endpoint is the OTLP/HTTP base URL (the API appends /v1/traces and
// /v1/metrics); OTEL_EXPORTER_OTLP_PROTOCOL in the environment can select
// grpc instead.
func devOTelEnv(endpoint string) ([]string, error) {
	if endpoint == "" {
		return nil, nil
	}
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("--otel takes a collector URL such as http://127.0.0.1:4318, got %q", endpoint)
	}
	return []string{"OTEL_EXPORTER_OTLP_ENDPOINT=" + endpoint}, nil
}

// devOTelEndpoint is where the local API exports telemetry: --otel, else an
// endpoint already in the environment, else "" (export off).
func devOTelEndpoint(flag string) string {
	if flag != "" {
		return flag
	}
	for _, name := range []string{"OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "OTEL_ENDPOINT"} {
		if v := os.Getenv(name); v != "" {
			return v
		}
	}
	return ""
}
