package apiserver

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/catalog"
	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/internal/registry/sqlstore"
	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

type serverStorage struct {
	store     registry.Store
	resources resources.Store
	audit     audit.Store
	backend   string
	projectID string
	// callers counts requests for all replicas. Nil leaves each to itself.
	callers api.SharedRequestCounter
	// breakers passes open circuit breakers between replicas. Nil keeps each
	// replica to its own.
	breakers api.SharedBreakerStore
}

func openSQLStorage(ctx context.Context, dialect sqlstore.Dialect, dsn string, pool sqlstore.PoolConfig, s *server) (registry.Store, resources.Store, audit.Store, error) {
	sq, err := sqlstore.Open(ctx, dialect, dsn, sqlstore.WithPool(pool))
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%s store init failed: %w", dialect, err)
	}
	s.closers = append(s.closers, func() { _ = sq.Close() })
	return sq, sq.ModuleResources(), sq.AuditStore(), nil
}

// databasePool reads the per-replica PostgreSQL pool. SQLite ignores it.
func databasePool(cfg *config.Config) sqlstore.PoolConfig {
	if cfg == nil || cfg.DBMaxOpenConns == 0 {
		// Configs built in code rather than from the environment.
		return sqlstore.DefaultPoolConfig()
	}
	return sqlstore.PoolConfig{
		MaxOpenConns:    cfg.DBMaxOpenConns,
		MaxIdleConns:    cfg.DBMaxIdleConns,
		ConnMaxLifetime: cfg.DBConnMaxLifetime,
		ConnMaxIdleTime: cfg.DBConnMaxIdleTime,
	}
}

func applyTestStoreOptions(src registry.Store, res resources.Store, aud audit.Store) (resources.Store, audit.Store, string) {
	backend := "memory"
	if withResources, ok := src.(interface{ ModuleResources() resources.Store }); ok {
		res = withResources.ModuleResources()
	}
	if withAudit, ok := src.(interface{ AuditStore() audit.Store }); ok {
		aud = withAudit.AuditStore()
	}
	if withDialect, ok := src.(interface{ Dialect() sqlstore.Dialect }); ok {
		backend = string(withDialect.Dialect())
	}
	return res, aud, backend
}

func openServerStorage(ctx context.Context, cfg *config.Config, opts serverOptions, s *server) (serverStorage, error) {
	st := serverStorage{
		resources: resources.NewMemoryStore(),
		audit:     audit.NewMemoryStore(0),
		backend:   "memory",
	}
	st.projectID, _ = firestoreConfiguration(cfg)
	_, databaseID := firestoreConfiguration(cfg)

	choice := strings.ToLower(strings.TrimSpace(cfg.StorageBackend))
	if choice == "" {
		choice = "auto"
	}
	if choice == "auto" {
		switch {
		case strings.TrimSpace(cfg.DatabaseURL) != "":
			choice = "postgres"
		case strings.TrimSpace(cfg.SQLitePath) != "":
			choice = "sqlite"
		case st.projectID != "":
			choice = "firestore"
		default:
			choice = "memory"
		}
	}

	var err error
	switch {
	case opts.store != nil:
		st.store = opts.store
		st.resources, st.audit, st.backend = applyTestStoreOptions(opts.store, st.resources, st.audit)
	case choice == "postgres":
		if strings.TrimSpace(cfg.DatabaseURL) == "" {
			return serverStorage{}, fmt.Errorf("AIPLEX_STORAGE_BACKEND=postgres requires AIPLEX_DATABASE_URL")
		}
		st.store, st.resources, st.audit, err = openSQLStorage(ctx, sqlstore.DialectPostgres, cfg.DatabaseURL, databasePool(cfg), s)
		if err != nil {
			return serverStorage{}, err
		}
		st.backend = "postgres"
		log.Info().Msg("using PostgreSQL store")
	case choice == "sqlite":
		sqlitePath := strings.TrimSpace(cfg.SQLitePath)
		if sqlitePath == "" {
			return serverStorage{}, fmt.Errorf("AIPLEX_STORAGE_BACKEND=sqlite requires AIPLEX_SQLITE_PATH")
		}
		st.store, st.resources, st.audit, err = openSQLStorage(ctx, sqlstore.DialectSQLite, sqlitePath, databasePool(cfg), s)
		if err != nil {
			return serverStorage{}, err
		}
		st.backend = "sqlite"
		log.Info().Str("path", sqlitePath).Msg("using SQLite WAL store")
	case choice == "firestore":
		if st.projectID == "" {
			return serverStorage{}, fmt.Errorf("AIPLEX_STORAGE_BACKEND=firestore requires GCP_PROJECT")
		}
		fs, ferr := registry.NewFirestoreStore(st.projectID, databaseID)
		if ferr != nil {
			return serverStorage{}, fmt.Errorf("firestore init failed: %w", ferr)
		}
		s.closers = append(s.closers, func() {
			if err := fs.Close(); err != nil {
				log.Warn().Err(err).Msg("firestore store close failed")
			}
		})
		st.store, st.resources, st.audit, st.backend = fs, fs.ModuleResources(), fs.AuditStore(), "firestore"
		log.Info().Str("project", st.projectID).Str("database", databaseID).Msg("using Firestore store")
	case choice == "memory":
		st.store, st.backend = registry.NewMemoryStore(), "memory"
		log.Warn().Msg("using in-memory store — data will not persist across restarts")
	default:
		return serverStorage{}, fmt.Errorf("unsupported AIPLEX_STORAGE_BACKEND %q (expected auto, memory, sqlite, postgres, or firestore)", cfg.StorageBackend)
	}
	if cfg.BAICProcessVerifierFile != "" && st.backend == "memory" {
		return serverStorage{}, fmt.Errorf("BAIC process verification requires durable resource storage for replay prevention")
	}
	if cfg.EffectiveRateLimitBackend() == "store" {
		sq, ok := st.store.(*sqlstore.Store)
		if !ok {
			return serverStorage{}, fmt.Errorf("AIPLEX_RATE_LIMIT_BACKEND=store needs the PostgreSQL or SQLite store, and this server uses %s: set it to memory and size the limits per replica", st.backend)
		}
		st.callers = sq.CallerWindows()
	}
	if cfg.EffectiveBreakerBackend() == "store" {
		sq, ok := st.store.(*sqlstore.Store)
		if !ok {
			return serverStorage{}, fmt.Errorf("AIPLEX_BREAKER_BACKEND=store needs the PostgreSQL or SQLite store, and this server uses %s: set it to memory", st.backend)
		}
		st.breakers = sq.BreakerStates()
	}
	return st, nil
}

func seedTemplates(ctx context.Context, store registry.Store, source string, templates []models.Template) {
	for i := range templates {
		if err := store.PutTemplate(ctx, &templates[i]); err != nil {
			log.Warn().Err(err).Str("source", source).Str("template_id", templates[i].ID).Msg("catalog template seed failed")
		}
	}
}

func buildCatalogAggregator(ctx context.Context, cfg *config.Config, opts serverOptions, store registry.Store) (*catalog.Aggregator, error) {
	providers := catalog.NewBuiltInProviders()
	builtinSkills := catalog.NewBuiltInSkills()
	if !cfg.CatalogSeedDisabled {
		llmTemplates, err := providers.Fetch(ctx)
		if err != nil {
			return nil, fmt.Errorf("built-in LLM catalog templates failed: %w", err)
		}
		seedTemplates(ctx, store, "builtin-llm", llmTemplates)
		skillTemplates, _ := builtinSkills.Fetch(ctx)
		seedTemplates(ctx, store, "builtin-skills", skillTemplates)
	}
	if strings.TrimSpace(cfg.CatalogSeedFile) != "" {
		seeded, err := catalog.LoadTemplatesFile(cfg.CatalogSeedFile)
		if err != nil {
			return nil, fmt.Errorf("catalog seed file failed: %w", err)
		}
		seedTemplates(ctx, store, "seed-file", seeded)
	}

	sources := []catalog.Source{}
	switch {
	case strings.TrimSpace(opts.officialRegistryURL) != "":
		sources = append(sources, catalog.NewOfficialMCPSource(opts.officialRegistryURL))
	case strings.TrimSpace(cfg.MCPRegistryURL) != "":
		mcpClient, err := configuredMCPRegistryClient(cfg)
		if err != nil {
			return nil, err
		}
		sources = append(sources, catalog.NewOfficialMCPSourceWithClient(cfg.MCPRegistryURL, mcpClient))
	}
	sources = append(sources,
		catalog.NewLocalSource(store, models.PlaneMCPlex),
		catalog.NewLocalSource(store, models.PlaneA2APlex),
		catalog.NewLocalSource(store, models.PlaneLLMPlex),
		catalog.NewLocalSource(store, models.PlaneSkillsPlex),
	)
	if !cfg.CatalogSeedDisabled {
		sources = append(sources, providers, builtinSkills)
	}
	return catalog.NewAggregator(sources), nil
}

func configuredMCPRegistryClient(cfg *config.Config) (*http.Client, error) {
	rawURL := strings.TrimSpace(cfg.MCPRegistryURL)
	mcpURL, err := url.Parse(rawURL)
	if err != nil || mcpURL.Scheme == "" || mcpURL.Host == "" {
		return nil, fmt.Errorf("invalid AIPLEX_MCP_REGISTRY_URL %q", cfg.MCPRegistryURL)
	}
	mcpPolicyCfg := endpointpolicy.Config{
		AllowedOrigins: []string{mcpURL.Scheme + "://" + mcpURL.Host},
		AllowLoopback:  cfg.DevelopmentMode,
	}
	mcpPolicy, err := endpointpolicy.New(mcpPolicyCfg)
	if err != nil {
		return nil, fmt.Errorf("configure MCP registry endpoint policy: %w", err)
	}
	if err := mcpPolicy.ValidateURL(rawURL); err != nil {
		return nil, fmt.Errorf("validate AIPLEX_MCP_REGISTRY_URL: %w", err)
	}
	mcpClient, err := endpointpolicy.NewClient(mcpPolicyCfg)
	if err != nil {
		return nil, fmt.Errorf("configure MCP registry client: %w", err)
	}
	mcpClient.Timeout = 15 * time.Second
	return mcpClient, nil
}
