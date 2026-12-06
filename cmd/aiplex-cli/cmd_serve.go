package main

import (
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/internal/apiserver"
)

func serveCmd() *cobra.Command {
	var (
		host string
		port int
	)

	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Run the AIPlex API server",
		Long: `Run the AIPlex API server (control plane and managed gateway) from the
unified aiplex binary.

Configuration comes from the same environment variables as the standalone
aiplex-api binary (HOST, PORT, AIPLEX_STORAGE_BACKEND, AIPLEX_DEV_MODE, etc.).
Use --host and --port to override HOST and PORT on the command line.

For a zero-config local stack with built-in mock models, MCP tools and Console,
run 'aiplex dev' instead.`,
		Example: `  aiplex serve
  aiplex serve --host 127.0.0.1 --port 8080
  AIPLEX_STORAGE_BACKEND=sqlite aiplex serve`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			v, _ := buildVersion()
			return apiserver.Run(ctx, apiserver.RunOptions{
				Version: v,
				Host:    host,
				Port:    port,
			})
		},
	}

	cmd.Flags().StringVar(&host, "host", "", "Listen address (overrides HOST)")
	cmd.Flags().IntVar(&port, "port", 0, "Listen port (overrides PORT)")
	return cmd
}
