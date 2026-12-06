package main

import (
	"context"

	"github.com/rs/zerolog/log"

	"github.com/vamsiramakrishnan/aiplex/internal/apiserver"
)

// version and commit are set at build time (-ldflags "-X main.version=...").
var (
	version = "dev"
	commit  = "unknown"
)

func main() {
	ctx, forceClose, stop := apiserver.NotifyShutdownSignals(context.Background())
	defer stop()

	if err := apiserver.Run(ctx, apiserver.RunOptions{
		Version:    version,
		ForceClose: forceClose,
	}); err != nil {
		log.Fatal().Err(err).Msg("aiplex-api failed")
	}
}
