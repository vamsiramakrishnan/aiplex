package apiserver

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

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

// server is the fully wired HTTP API. close ends it.
type server struct {
	handler http.Handler
	store   registry.Store
	drain   *api.DrainGate
	// requests counts the requests whose handler has not returned.
	requests *api.DrainGate
	// warm prepares the first upstream calls. It is nil in development mode, which
	// starts with mocks on this machine.
	warm func(context.Context)
	// finish writes or hands over what the parts of the server still hold. The
	// functions run side by side, so that a receiver that does not answer costs the
	// others nothing. Each ends with its context, and says itself what is lost.
	finish []func(context.Context)
	// stopModules runs beside finish, and sendAlerts after it: a module books the last
	// usage when it stops, which can raise an alert about a budget.
	stopModules, sendAlerts func(context.Context)
	// closers release the connections that finish needs, the last one first.
	closers []func()
}

// ShutdownTime is how long the process runs on at most after the drain. The
// termination grace period of a pod has to exceed pause and drain by it.
const ShutdownTime = closeTimeout + telemetryFlush

const (
	closeTimeout   = 8 * time.Second
	cutOffGrace    = 5 * time.Second // of closeTimeout
	telemetryFlush = 2 * time.Second
)

// close ends the server within closeTimeout.
func (s *server) close() {
	if s == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), closeTimeout)
	defer cancel()
	// Requests that were cut off book what they know and store their audit event. If
	// the process ended now, a budget would stay held until another replica finds the
	// call.
	if open, err := s.requests.Wait(cutOffGrace, nil); err != nil {
		log.Error().Int("open_requests", open).Int("open_attempts", s.drain.InFlight()).Dur("waited", cutOffGrace).Msg("requests did not end after the server was closed; their usage and audit events may be missing")
	}
	var finishing sync.WaitGroup
	for _, finish := range s.finish {
		finishing.Go(func() { finish(ctx) })
	}
	finishing.Go(func() {
		for _, step := range []func(context.Context){s.stopModules, s.sendAlerts} {
			if step != nil {
				step(ctx)
			}
		}
	})
	finishing.Wait()
	for _, release := range slices.Backward(s.closers) {
		release()
	}
	s.finish, s.stopModules, s.sendAlerts, s.closers = nil, nil, nil, nil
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
	s := &server{drain: drain, requests: api.NewDrainGate(), closers: append([]func(){}, opts.closers...)}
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
	h.connectedH.Setup = &api.SetupEnvironment{
		Identity:      func() api.SetupIdentity { return api.SetupIdentityFrom(infra.wifValidator) },
		RoleBindings:  st.store.ListRoleBindings,
		UserProviders: h.identityH.ListUserProviders,
		Billing:       new(billingSettings(cfg)),
	}
	logSetupChecks(ctx, h.connectedH, h.homeTenant)

	auditLog := api.NewAuditWriter(st.audit)
	s.finish = append(s.finish, auditLog.Close)

	r := chi.NewRouter()
	r.Use(s.requests.Track)
	mountServerMiddleware(r, cfg, h.connectedH, h.otlpH, infra.wifValidator, auditLog, st.callers)
	mountHealthAndMetrics(r, cfg, opts, s, st.store, mods.runtime, h.identityH, subsystemProbes)
	mountAPIv1Routes(r, cfg, h, mods)
	if err := mountAuxiliaryRoutes(r, cfg, h, mods, &s.closers); err != nil {
		return nil, err
	}

	if h.billingH != nil {
		h.billingH.Gateway = r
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
