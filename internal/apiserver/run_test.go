package apiserver

import (
	"context"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
)

// The warm-up runs before the port opens. Upstreams that are down neither keep the
// server from starting nor make it unready.
func TestStartsWhenWarmUpFails(t *testing.T) {
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", filepath.Join(t.TempDir(), "missing.json"))
	// The dialer refuses a loopback address in production mode, without the network.
	connections := connectionsFile(t, `{"network": {"allowed_origins": ["https://127.0.0.1"]}, "identities": [
		{"id": "google", "tenant_id": "default", "type": "gcp-adc", "allowed_origins": ["https://127.0.0.1"]}]}`)
	for mode, development := range map[string]bool{"production": false, "development": true} {
		t.Run(mode, func(t *testing.T) {
			logs := &syncLogBuffer{}
			previous := log.Logger
			log.Logger = zerolog.New(logs)
			defer func() { log.Logger = previous }()

			store := registry.NewMemoryStore()
			cfg := &config.Config{TenantID: "default", EnabledModules: []string{"llmplex"}, ConnectionsFile: connections, DevelopmentMode: development}
			app, err := newServer(t.Context(), cfg, serverOptions{store: store, identity: auth.NewWIFValidator(store, auth.WIFConfig{Verifier: connectedVerifier{}})})
			if err != nil {
				t.Fatal(err)
			}
			defer app.close()
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			done := make(chan error, 1)
			go func() { done <- serveAndDrain(ctx, cfg, app, RunOptions{Listener: ln}) }()

			resp, err := http.Get("http://" + ln.Addr().String() + "/readyz")
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Errorf("/readyz: %d", resp.StatusCode)
			}
			stop()
			if err := <-done; err != nil {
				t.Error(err)
			}

			before, _, started := strings.Cut(logs.String(), "aiplex-api starting")
			if !started {
				t.Fatalf("log: %s", logs)
			}
			warmed := strings.Contains(before, `"identities":1,"tokens_ready":0,"origins":1,"connections_ready":0,`)
			if warmed == development || strings.Contains(logs.String(), "upstream warm-up") == development {
				t.Errorf("log: %s", logs)
			}
		})
	}
}
