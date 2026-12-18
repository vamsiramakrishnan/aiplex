package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"
	"github.com/vamsiramakrishnan/aiplex/internal/mcpclient"
	"github.com/vamsiramakrishnan/aiplex/internal/mcpsdk"
	"github.com/vamsiramakrishnan/aiplex/internal/mcpserve"
	"github.com/vamsiramakrishnan/aiplex/pkg/cliconfig"
	"github.com/vamsiramakrishnan/aiplex/pkg/mcpcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
)

// A long-lived stdio server or SDK watcher must not silently switch teams
// when a different terminal selects another saved context. Reload credentials
// for each discovery, then bind all calls in a program to that same view.
type codeSession struct {
	ap                   string
	mu                   sync.Mutex
	url, selected, scope string
}

var errCodeTargetChanged = errors.New("MCPlex target or caller changed: restart with the intended --context")

func (s *codeSession) discover(ctx context.Context) (*mcpclient.View, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, err := cliconfig.Load()
	if err != nil {
		return nil, errors.New("cannot read CLI settings: run aiplex config check")
	}
	t, err := resolveConfigTarget(cfg, false)
	if err != nil || !validAPIBase(t.URL) {
		return nil, errors.New("check the AIPlex context and credentials: use HTTPS or loopback HTTP")
	}
	if s.url != "" && (t.URL != s.url || s.selected != t.Context) {
		return nil, errCodeTargetChanged
	}
	s.url, s.selected = t.URL, t.Context
	t, err = resolveConfigTarget(cfg, true)
	if err != nil || t.URL != s.url || s.selected != t.Context {
		return nil, errCodeTargetChanged
	}
	v, err := mcpclient.Discover(ctx, t.URL, s.ap, t.Token)
	if err != nil {
		return nil, err
	}
	if s.scope != "" && v.Scope != s.scope {
		return nil, errCodeTargetChanged
	}
	s.scope = v.Scope
	return v, nil
}

func mcpCodeCmd() *cobra.Command {
	var file, expr string
	var maxCalls int
	cmd := &cobra.Command{
		Use:   "code <access-point>",
		Short: "Compose governed reads with search and execute over MCP or run a CEL expression",
		Long: `With no flags, start a stdio MCP server exposing search and execute.
Search returns read tools, their schemas and a catalog digest. Execute requires
that digest. Call names are literal, fully qualified connection__tool names.
Each call goes through the same access point with the caller's own grants and
budget. Programs have no shell, filesystem or arbitrary network access.

Use --eval for a single expression, or --run FILE for a JSON object with
source, optional input and optional catalog. Use --run - for standard input.
Both write one JSON result with value, calls and catalog. Programs stop at
the first tool failure. Previously dispatched calls can still incur charges.`,
		Example: `  aiplex mcp code local --eval 'call("local-tools__echo", {"text":"hello"}).content[0].text'
  aiplex mcp code finance --run report.json
  codex mcp add finance -- aiplex mcp code finance`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !anvilAccessPoint.MatchString(args[0]) {
				return usageError("invalid access point ID")
			}
			if maxCalls < 1 || maxCalls > mcpcode.MaxCalls {
				return usageError(fmt.Sprintf("--max-calls must be between 1 and %d", mcpcode.MaxCalls))
			}
			s := &codeSession{ap: args[0]}
			ctx, cancel := signal.NotifyContext(cmd.Context(), os.Interrupt)
			defer cancel()
			run := func(ctx context.Context, p mcpcode.Program) (mcpcode.Result, error) {
				view, err := s.discover(ctx)
				if err != nil {
					return mcpcode.Result{}, err
				}
				return view.Run(ctx, p, maxCalls)
			}
			if cmd.Flags().Changed("run") || cmd.Flags().Changed("eval") {
				p := mcpcode.Program{Source: expr}
				if cmd.Flags().Changed("run") {
					var err error
					p, err = readProgram(cmd.InOrStdin(), file)
					if err != nil {
						return err
					}
				} else if err := checkProgramSource(p.Source); err != nil {
					return err
				}
				result, err := run(ctx, p)
				if err != nil {
					return err
				}
				return json.NewEncoder(cmd.OutOrStdout()).Encode(result)
			}
			list := func(ctx context.Context) (mcpcode.Catalog, error) {
				v, err := s.discover(ctx)
				if err != nil {
					return mcpcode.Catalog{}, err
				}
				return v.Catalog, nil
			}
			return mcpserve.ServeCode(ctx, cmd.InOrStdin(), cmd.OutOrStdout(), version, list, run)
		},
	}
	cmd.Flags().StringVar(&expr, "eval", "", "Evaluate one CEL expression and exit")
	cmd.Flags().StringVar(&file, "run", "", "Read a JSON program from a file or - for stdin")
	cmd.Flags().IntVar(&maxCalls, "max-calls", 8, "Maximum managed calls per expression (1–32)")
	cmd.MarkFlagsMutuallyExclusive("run", "eval")
	return cmd
}

var programDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

func checkProgramSource(source string) error {
	if strings.TrimSpace(source) == "" || len(source) > 8192 || !utf8.ValidString(source) {
		return usageError("provide a nonempty UTF-8 CEL expression of up to 8192 bytes")
	}
	return nil
}

func readMCPFile(in io.Reader, path, kind string) ([]byte, error) {
	if path == "" {
		return nil, usageError("provide a file path or - for stdin")
	}
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", kind, err)
		}
		defer func() { _ = f.Close() }()
		in = f
	}
	const limit = 512 << 10
	data, err := io.ReadAll(io.LimitReader(in, limit+1))
	if err != nil || len(data) > limit || toolexec.ValidateStrictJSON(data) != nil {
		return nil, usageError("expected one JSON " + kind + " up to 512 KiB")
	}
	return data, nil
}

func readProgram(in io.Reader, path string) (mcpcode.Program, error) {
	var p mcpcode.Program
	data, err := readMCPFile(in, path, "program")
	if err != nil {
		return p, err
	}
	// When a pin is present, a null, empty or misspelled pin must never
	// downgrade a generated client to an unpinned execution.
	var fields map[string]any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&fields); err != nil {
		return p, usageError("expected a JSON program")
	}
	for k, v := range fields {
		switch k {
		case "source":
			p.Source, _ = v.(string)
		case "input":
			p.Input = v
		case "catalog":
			p.Catalog, _ = v.(string)
			if !programDigest.MatchString(p.Catalog) {
				return mcpcode.Program{}, usageError("catalog must contain 64 lowercase hexadecimal characters")
			}
		default:
			return mcpcode.Program{}, usageError("expected source, optional input and optional catalog")
		}
	}
	if err := checkProgramSource(p.Source); err != nil {
		return mcpcode.Program{}, err
	}
	return p, nil
}

func mcpSDKCmd() *cobra.Command {
	var out, anvil string
	var watch bool
	var interval time.Duration
	cmd := &cobra.Command{
		Use:   "sdk <access-point>",
		Short: "Generate or watch one composable SDK for the caller's read tools",
		Long: `Print a caller-scoped JSON catalog, or write one Python (.py) or TypeScript
(.ts) module with --out. Python generation is built in. TypeScript uses
Anvil's connectors sdk command. Both clients pin the catalog and run through
aiplex mcp code. A changed catalog requires a fresh client import.

With --watch, poll the gateway and atomically replace the generated file
after a complete change. Keep the previous file on incomplete discovery.
Use a private output directory and a separate file per caller and access point.`,
		Example: `  aiplex mcp sdk local
  aiplex mcp sdk local --out team.py --watch
  aiplex mcp sdk finance --out finance.ts --anvil /opt/anvil/bin/anvil`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !anvilAccessPoint.MatchString(args[0]) {
				return usageError("invalid access point ID")
			}
			if watch && out == "" {
				return usageError("--watch requires --out FILE.py or FILE.ts")
			}
			if !watch && cmd.Flags().Changed("interval") {
				return usageError("--interval requires --watch")
			}
			if interval < time.Second || interval > 24*time.Hour {
				return usageError("--interval must be between 1s and 24h")
			}
			lang := ""
			if out != "" {
				switch filepath.Ext(out) {
				case ".py":
					lang = "python"
				case ".ts":
					lang = "typescript"
				default:
					return usageError("--out must name a .py or .ts file")
				}
			}
			if anvil != "" && lang != "typescript" {
				return usageError("--anvil requires a TypeScript output file")
			}
			ctx, cancel := signal.NotifyContext(cmd.Context(), os.Interrupt)
			defer cancel()
			s := &codeSession{ap: args[0]}
			last := ""
			for {
				view, err := s.discover(ctx)
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if err != nil {
					if !watch || last == "" || errors.Is(err, errCodeTargetChanged) {
						return err
					}
					_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "SDK unchanged. Discovery failed, retrying in %s: %v\n", interval, err)
				} else if out == "" {
					return json.NewEncoder(cmd.OutOrStdout()).Encode(view.Catalog)
				} else if last != view.Catalog.Catalog {
					src, err := mcpsdk.Render(ctx, view.Catalog, lang, anvil)
					if err != nil {
						return err
					}
					changed, err := mcpsdk.Publish(out, src)
					if err != nil {
						return err
					}
					action := "Unchanged"
					if changed {
						action = "Wrote"
					}
					last = view.Catalog.Catalog
					_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s %s (%d read tools, catalog %.12s)\n", action, out, len(view.Catalog.Tools), last)
				}
				if !watch {
					return nil
				}
				select {
				case <-ctx.Done():
					return nil
				case <-time.After(interval):
				}
			}
		},
	}
	cmd.Flags().StringVar(&out, "out", "", "Generate one .py or .ts file instead of printing the catalog")
	cmd.Flags().StringVar(&anvil, "anvil", "", "Trusted Anvil executable for TypeScript (default anvil on PATH)")
	cmd.Flags().BoolVar(&watch, "watch", false, "Refresh the generated SDK when discovery changes")
	cmd.Flags().DurationVar(&interval, "interval", 30*time.Second, "Time between completed discovery attempts")
	return cmd
}
