package apiserver

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/rs/zerolog/log"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/internal/deploy"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/attestation"
	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
	"github.com/vamsiramakrishnan/aiplex/pkg/receipts"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

// serverOptions are test seams. Production leaves every field zero and gets
// exactly the wiring main has always used.
type serverOptions struct {
	// store replaces the registry store chosen from configuration.
	store registry.Store
	// identity replaces the identity validator built from configuration.
	identity *auth.WIFValidator
	// tapeAdmin replaces the runtime admin client (tests inject stubs).
	tapeAdmin api.TapeAdmin
	// officialRegistryURL replaces the public MCP registry origin.
	officialRegistryURL string
	// metrics serves GET /metrics (main passes the telemetry exporter's
	// handler; nil serves an empty exposition).
	metrics http.Handler
	// OTel signal export flags reported in posture and whoami.
	tracesExported  bool
	metricsExported bool
	logsExported    bool
	// closers are extra cleanup functions seeded into server.closers for tests.
	closers []func()
	// drain replaces the default DrainGate when set by tests.
	drain *api.DrainGate
}

// server is the fully wired HTTP API. close releases resources acquired while
// building it, in reverse order.
type server struct {
	handler http.Handler
	store   registry.Store
	drain   *api.DrainGate
	// warm prepares the first upstream calls. It is nil in development mode, which
	// starts with mocks on this machine.
	warm    func(context.Context)
	closers []func()
}

func (s *server) close() {
	if s == nil {
		return
	}
	for i := len(s.closers) - 1; i >= 0; i-- {
		s.closers[i]()
	}
	s.closers = nil
}

// Development is an explicit mode, not an inference from where the API runs.
// The live client resolves credentials lazily, so API-only deployments can
// start without Kubernetes and report deployment failures when work is requested.
func newDeploymentK8sClient(developmentMode bool) deploy.K8sClient {
	if developmentMode {
		log.Info().Msg("using no-op K8s client (dev mode)")
		return deploy.NewNoOpK8sClient()
	}
	log.Info().Msg("using live K8s client (in-cluster or kubeconfig)")
	return deploy.NewLiveK8sClientConfigured()
}

// newServer builds the router exactly as the process serves it: the same
// middleware order, module selection and route mounts. Tests construct it to
// exercise authorization end to end.
func newServer(ctx context.Context, cfg *config.Config, opts serverOptions) (srv *server, err error) {
	drain := opts.drain
	if drain == nil {
		drain = api.NewDrainGate()
	}
	s := &server{drain: drain, closers: append([]func(){}, opts.closers...)}
	defer func() {
		if err != nil {
			s.close()
			srv = nil
		}
	}()

	st, err := openServerStorage(ctx, cfg, opts, s)
	if err != nil {
		return nil, err
	}
	s.store = st.store

	aggregator, err := buildCatalogAggregator(ctx, cfg, opts, st.store)
	if err != nil {
		return nil, err
	}

	infra, err := initServerInfra(ctx, cfg, opts, st.store, st.projectID, s)
	if err != nil {
		return nil, err
	}

	h, mods, err := initServerHandlersAndModules(ctx, cfg, opts, st, infra, aggregator, s)
	if err != nil {
		return nil, err
	}
	if !cfg.DevelopmentMode {
		s.warm = h.connectedH.Runtime.Warm
	}

	platformPosture, subsystemProbes := buildPlatformProbes(cfg, opts, st, infra.wifValidator, mods)
	h.integrationsH.EnabledModules = mods.enabledNames
	h.integrationsH.Posture = func(context.Context) models.PlatformPosture { return platformPosture() }
	h.integrationsH.Probes = subsystemProbes
	h.iamH.PlatformPosture = platformPosture

	auditLog := api.NewAuditWriter(st.audit)
	s.closers = append(s.closers, auditLog.Close)

	r := chi.NewRouter()
	mountServerMiddleware(r, cfg, h.connectedH, h.otlpH, infra.wifValidator, auditLog, st.callers)
	mountHealthAndMetrics(r, cfg, opts, s, st.store, mods.runtime, h.identityH, subsystemProbes)
	mountAPIv1Routes(r, cfg, h, mods)
	if err := mountAuxiliaryRoutes(r, cfg, h, mods, &s.closers); err != nil {
		return nil, err
	}

	s.handler = r
	return s, nil
}

func buildAuditSigner(cfg *config.Config) (*receipts.Ed25519Signer, error) {
	keyID := strings.TrimSpace(os.Getenv("AIPLEX_AUDIT_SIGNING_KEY_ID"))
	if keyID == "" {
		keyID = "aiplex-audit-primary"
	}
	pemText := strings.TrimSpace(os.Getenv("AIPLEX_AUDIT_SIGNING_KEY_PEM"))
	if pemText == "" {
		if path := strings.TrimSpace(os.Getenv("AIPLEX_AUDIT_SIGNING_KEY_FILE")); path != "" {
			// #nosec G703 -- key file path set by the operator in the environment
			raw, err := os.ReadFile(path)
			if err != nil {
				return nil, fmt.Errorf("read AIPLEX_AUDIT_SIGNING_KEY_FILE: %w", err)
			}
			pemText = strings.TrimSpace(string(raw))
			if pemText == "" {
				return nil, fmt.Errorf("AIPLEX_AUDIT_SIGNING_KEY_FILE is empty")
			}
		}
	}
	if pemText != "" {
		priv, err := receipts.ParseEd25519PrivateKeyPEM(pemText)
		if err != nil {
			return nil, fmt.Errorf("parse audit signing key: %w", err)
		}
		return receipts.NewEd25519Signer(keyID, priv)
	}
	if cfg != nil && cfg.DevelopmentMode {
		return receipts.NewEphemeralEd25519Signer(keyID)
	}
	if strings.TrimSpace(os.Getenv("AIPLEX_AUDIT_ALLOW_EPHEMERAL_SIGNER")) == "1" {
		log.Warn().Msg("AIPLEX_AUDIT_ALLOW_EPHEMERAL_SIGNER=1 enabled in production — ephemeral Ed25519 key rotates on restart")
		return receipts.NewEphemeralEd25519Signer(keyID)
	}
	log.Warn().Msg("audit signing key not configured; signed checkpoints disabled in production — set AIPLEX_AUDIT_SIGNING_KEY_PEM or AIPLEX_AUDIT_SIGNING_KEY_FILE")
	return nil, nil
}

func buildAttestationStore(cfg *config.Config, res resources.Store) (*attestation.Store, error) {
	var opts []attestation.Option
	devMode := cfg != nil && cfg.DevelopmentMode
	if pemText := strings.TrimSpace(os.Getenv("AIPLEX_ATTESTATION_RUNNER_PUBKEY_PEM")); pemText != "" {
		pub, err := attestation.ParseRunnerPublicKeyPEM(pemText)
		if err != nil {
			return nil, fmt.Errorf("parse AIPLEX_ATTESTATION_RUNNER_PUBKEY_PEM: %w", err)
		}
		opts = append(opts, attestation.WithPinnedPublicKey(pub), attestation.WithRequirePinnedKey(true))
	} else if !devMode && strings.TrimSpace(os.Getenv("AIPLEX_ATTESTATION_ALLOW_UNPINNED_KEY")) != "1" {
		opts = append(opts, attestation.WithRequirePinnedKey(true))
	}
	return attestation.NewStore(res, opts...), nil
}

// auditProbeDetail names where the audit log is kept. SQL and Firestore backends
// persist it; memory-only stays in memory and is lost on restart, so the probe reports "memory".
func auditProbeDetail(store audit.Store, storageBackend string) string {
	if _, inMemory := store.(*audit.MemoryStore); inMemory {
		return "memory"
	}
	return storageBackend
}
