package main

import (
	"context"
	"os/signal"
	"syscall"

	"github.com/rs/zerolog/log"

	"github.com/vamsiramakrishnan/aiplex/internal/apiserver"
)

// version and commit are set at build time (-ldflags "-X main.version=...").
var (
	version = "dev"
	commit  = "unknown"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	if err := apiserver.Run(ctx, apiserver.RunOptions{Version: version}); err != nil {
		log.Fatal().Err(err).Msg("aiplex-api failed")
	}
}
