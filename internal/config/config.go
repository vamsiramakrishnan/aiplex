package config

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog"
	"github.com/sethvargo/go-envconfig"
	"github.com/vamsiramakrishnan/aiplex/pkg/billingreconcile"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/pricesync"
)

const (
	DefaultMaxControlBodyBytes   int64         = 1 << 20
	MaxAllowedControlBodyBytes   int64         = 64 << 20
	DefaultMaxModelBodyBytes     int64         = 8 << 20
	MaxAllowedModelBodyBytes     int64         = modelapi.MaxMaxBodyBytes
	DefaultMaxOTLPBodyBytes      int64         = 8 << 20
	MaxAllowedOTLPBodyBytes      int64         = 64 << 20
	DefaultMaxAgentBodyBytes     int64         = 8 << 20
	MaxAllowedAgentBodyBytes     int64         = 256 << 20
	DefaultProdRateLimitRPM      int           = 200
	DefaultProdAdminRateLimitRPM int           = 600
	DefaultDevRateLimitRPM       int           = 1200
	DefaultReadHeaderTimeout     time.Duration = 10 * time.Second
	DefaultIdleTimeout           time.Duration = 90 * time.Second
	DefaultDrainTimeout          time.Duration = 25 * time.Second
	DefaultMaxHeaderBytes        int           = 64 << 10
	MaxAllowedHeaderBytes        int           = 16 << 20
	DefaultMaxInFlight           int           = 512
	DefaultMaxQueued             int           = 256
	DefaultAdminMaxInFlight      int           = 64
	DefaultAdminMaxQueued        int           = 64
	DefaultQueueTimeout          time.Duration = 2 * time.Second
	MaxAllowedInFlight           int           = 1 << 20
	MaxAllowedQueued             int           = 1 << 20
	MaxAllowedQueueTimeout       time.Duration = 60 * time.Second
	MaxAllowedInFlightBodyBytes  int64         = 1 << 40
	DefaultUsageRetention        time.Duration = 90 * 24 * time.Hour
)

var (
	configHostLabelRe = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
	configPathSegRe   = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	configHexLabelRe  = regexp.MustCompile(`^0[xX][0-9A-Fa-f]+$`)
	configNAT64Prefix = netip.MustParsePrefix("64:ff9b::/96")
	configBlockedCIDR = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("169.254.0.0/16"),
		netip.MustParsePrefix("100.100.100.200/32"),
		netip.MustParsePrefix("168.63.129.16/32"),
		netip.MustParsePrefix("198.18.0.0/15"),
		netip.MustParsePrefix("240.0.0.0/4"),
		netip.MustParsePrefix("fd00:ec2::254/128"),
		netip.MustParsePrefix("fd20:ce::254/128"),
	}
)

// Config holds all AIPlex API configuration, populated from environment variables.
type Config struct {
	// Server
	Port int    `env:"PORT,default=8080"`
	Host string `env:"HOST,default=0.0.0.0"`
	// ReadHeaderTimeout is how long a client may keep the server waiting for
	// the next part of its request: for the headers, and then for the body
	// (api.LimitBodyWait).
	ReadHeaderTimeout time.Duration `env:"AIPLEX_READ_HEADER_TIMEOUT,default=10s"`
	IdleTimeout       time.Duration `env:"AIPLEX_IDLE_TIMEOUT,default=90s"`
	DrainTimeout      time.Duration `env:"AIPLEX_DRAIN_TIMEOUT,default=25s"`
	MaxHeaderBytes    int           `env:"AIPLEX_MAX_HEADER_BYTES,default=65536"`

	// Process-wide load shedding: at most MaxInFlight gateway requests execute
	// at once, at most MaxQueued wait for a slot, each for at most
	// QueueTimeout. AdminMaxInFlight and AdminMaxQueued size two more lanes,
	// each on its own: admin, for operators and connectors, and self_service,
	// for what ordinary callers may use, so that neither gateway traffic nor
	// ordinary callers can keep operators out (api.RouteRule.Lane).
	// AdminMaxInFlight=0 puts every request in the gateway lane.
	MaxInFlight      int           `env:"AIPLEX_MAX_IN_FLIGHT,default=512"`
	MaxQueued        int           `env:"AIPLEX_MAX_QUEUED,default=256"`
	AdminMaxInFlight int           `env:"AIPLEX_ADMIN_MAX_IN_FLIGHT,default=64"`
	AdminMaxQueued   int           `env:"AIPLEX_ADMIN_MAX_QUEUED,default=64"`
	QueueTimeout     time.Duration `env:"AIPLEX_QUEUE_TIMEOUT,default=2s"`
	// MaxInFlightBodyBytes limits the sum of the request bodies of the gateway
	// calls that are open. 0 takes a part of the Go memory limit (see
	// EffectiveMaxInFlightBodyBytes).
	MaxInFlightBodyBytes int64 `env:"AIPLEX_MAX_IN_FLIGHT_BODY_BYTES,default=0"`

	// The circuit breaker of each access-point model with one backend, in this
	// process: after UpstreamBreakerFailures consecutive failures of the provider
	// its calls are refused for UpstreamBreakerCooldown, then one probe is let
	// through. Each failed probe doubles the wait, up to
	// UpstreamBreakerMaxCooldown. 0 failures turns the breaker off. Routed models
	// have their own breakers, configured per model.
	UpstreamBreakerFailures    int           `env:"AIPLEX_UPSTREAM_BREAKER_FAILURES,default=5"`
	UpstreamBreakerCooldown    time.Duration `env:"AIPLEX_UPSTREAM_BREAKER_COOLDOWN,default=30s"`
	UpstreamBreakerMaxCooldown time.Duration `env:"AIPLEX_UPSTREAM_BREAKER_MAX_COOLDOWN,default=1m"`
	// BreakerBackend says who learns that a breaker opened: "memory" (only
	// this replica) or "store" (every replica on the SQL store).
	BreakerBackend string `env:"AIPLEX_BREAKER_BACKEND,default=memory"`

	// PostgreSQL pool per replica (see sqlstore.PoolConfig).
	DBMaxOpenConns    int           `env:"AIPLEX_DB_MAX_OPEN_CONNS,default=25"`
	DBMaxIdleConns    int           `env:"AIPLEX_DB_MAX_IDLE_CONNS,default=10"`
	DBConnMaxLifetime time.Duration `env:"AIPLEX_DB_CONN_MAX_LIFETIME,default=30m"`
	DBConnMaxIdleTime time.Duration `env:"AIPLEX_DB_CONN_MAX_IDLE_TIME,default=5m"`

	// Request body limits & caller rate limit
	MaxControlBodyBytes     int64  `env:"AIPLEX_MAX_CONTROL_BODY_BYTES,default=1048576"`
	MaxModelBodyBytes       int64  `env:"AIPLEX_MAX_MODEL_BODY_BYTES,default=8388608"`
	MaxOTLPBodyBytes        int64  `env:"AIPLEX_OTLP_MAX_BODY_BYTES,default=8388608"`
	MaxAgentBodyBytes       int64  `env:"AIPLEX_MAX_AGENT_BODY_BYTES,default=8388608"`
	CallerRateLimitRPM      int    `env:"AIPLEX_CALLER_RATE_LIMIT_RPM,default=0"`
	AdminRateLimitRPM       int    `env:"AIPLEX_ADMIN_RATE_LIMIT_RPM,default=0"`
	RateLimitBackend        string `env:"AIPLEX_RATE_LIMIT_BACKEND,default=memory"`
	callerRateLimitDisabled bool

	// Auth (Ory Hydra + Kratos)
	HydraAdminURL   string `env:"HYDRA_ADMIN_URL,default=http://hydra-admin:4445"`
	HydraPublicURL  string `env:"HYDRA_PUBLIC_URL,default=http://hydra-public:4444"`
	KratosAdminURL  string `env:"KRATOS_ADMIN_URL,default=http://kratos-admin:4434"`
	KratosPublicURL string `env:"KRATOS_PUBLIC_URL,default=http://kratos-public:4433"`

	// Pluggable persistence backend: auto | memory | sqlite | postgres | firestore
	StorageBackend string `env:"AIPLEX_STORAGE_BACKEND,default=auto"`
	DatabaseURL    string `env:"AIPLEX_DATABASE_URL,default="`
	SQLitePath     string `env:"AIPLEX_SQLITE_PATH,default="`

	// Firestore (production persistence)
	GCPProject  string `env:"GCP_PROJECT,default="`
	FirestoreDB string `env:"FIRESTORE_DATABASE,default=(default)"`

	// Secret Manager policy and short-lived per-replica cache for delegated OAuth sessions.
	OAuthSessionLocation string        `env:"AIPLEX_OAUTH_SESSION_LOCATION,default="`
	OAuthSessionKMSKey   string        `env:"AIPLEX_OAUTH_SESSION_KMS_KEY,default="`
	OAuthSessionCacheTTL time.Duration `env:"AIPLEX_OAUTH_SESSION_CACHE_TTL,default=5m"`

	// Envoy AI Gateway & Kubernetes cluster conventions
	GatewayNamespace string `env:"GATEWAY_NAMESPACE,default=aiplex-system"`
	GatewayName      string `env:"GATEWAY_NAME,default=aiplex-gateway"`
	ClusterDomain    string `env:"K8S_CLUSTER_DOMAIN,default=cluster.local"`
	WorkloadPort     int    `env:"WORKLOAD_PORT,default=8080"`

	// Catalog & MCP Registry
	MCPRegistryURL      string `env:"AIPLEX_MCP_REGISTRY_URL,default="`
	CatalogSeedDisabled bool   `env:"AIPLEX_DISABLE_DEFAULT_CATALOG_SEED,default=false"`
	CatalogSeedFile     string `env:"AIPLEX_CATALOG_SEED_FILE,default="`

	// Usage ledger retention
	UsageRetention time.Duration `env:"AIPLEX_USAGE_RETENTION,default=2160h"`

	// Module composition. An empty list starts the shared shell only.
	RoleBindingsFile      string   `env:"AIPLEX_ROLE_BINDINGS_FILE,default="`
	ModuleManifest        string   `env:"AIPLEX_MODULE_MANIFEST,default="`
	IdentityProvidersFile string   `env:"AIPLEX_IDENTITY_PROVIDERS_FILE,default="`
	EnabledModules        []string `env:"AIPLEX_MODULES,default=mcplex,a2aplex,llmplex,skillsplex,clientplex,networking,inspectionplex"`
	DevelopmentMode       bool     `env:"AIPLEX_DEV_MODE,default=false"`
	JWTIssuer             string   `env:"JWT_ISSUER,default="`
	JWTAudience           string   `env:"JWT_AUDIENCE,default="`
	JWTJWKSURL            string   `env:"JWT_JWKS_URL,default="`
	IdentityWorkforce     bool     `env:"IDENTITY_WORKFORCE,default=true"`

	// Google Cloud Identity-Aware Proxy (IAP) edge assertion verification.
	IAPEnabled      bool     `env:"AIPLEX_IAP_ENABLED,default=false"`
	IAPRequired     bool     `env:"AIPLEX_IAP_REQUIRED,default=false"`
	IAPAudience     string   `env:"AIPLEX_IAP_AUDIENCE,default="`
	IAPAccessLevels []string `env:"AIPLEX_IAP_ACCESS_LEVELS,default="`
	// RequireAccessPoint disables direct model, tool and agent execution. The
	// access-point gate must establish an internal, caller-bound admission.
	RequireAccessPoint      bool   `env:"AIPLEX_REQUIRE_ACCESS_POINT,default=false"`
	BAICProcessVerifierFile string `env:"AIPLEX_BAIC_PROCESS_VERIFIER_FILE,default="`
	// RequireRegisteredTenant requires an active directory entry even for the
	// deployment home tenant. Registered suspensions are always enforced.
	RequireRegisteredTenant bool `env:"AIPLEX_REQUIRE_REGISTERED_TENANT,default=false"`

	// Connected module providers and trusted single-tenant binding.
	ConnectionsFile                  string        `env:"AIPLEX_CONNECTIONS_FILE,default="`
	QuotaFile                        string        `env:"AIPLEX_QUOTA_FILE,default="`
	QuotaClientDisconnectSettleAfter time.Duration `env:"AIPLEX_QUOTA_CLIENT_DISCONNECT_SETTLE_AFTER,default=0"`
	QuotaUnknownAutoExpireAfter      time.Duration `env:"AIPLEX_QUOTA_UNKNOWN_AUTO_EXPIRE_AFTER,default=0"`
	QuotaPolicyHandover              time.Duration `env:"AIPLEX_QUOTA_POLICY_HANDOVER,default=0"`
	TenantID                         string        `env:"AIPLEX_TENANT_ID,default="`
	PublicURL                        string        `env:"AIPLEX_PUBLIC_URL,default="`
	TLSCertFile                      string        `env:"TLS_CERT_FILE,default="`
	TLSKeyFile                       string        `env:"TLS_KEY_FILE,default="`
	ClientCAFile                     string        `env:"CLIENT_CA_FILE,default="`

	// Identity
	TrustDomain     string `env:"TRUST_DOMAIN,default=aiplex-prod.global"`
	WIFPool         string `env:"WIF_POOL,default=aiplex-agents"`
	WorkforcePoolID string `env:"WORKFORCE_POOL_ID,default=aiplex-users"`

	// Observability. OpenTelemetry is configured by the standard OTEL_*
	// variables, read by pkg/telemetry (OTEL_ENDPOINT is a deprecated alias of
	// OTEL_EXPORTER_OTLP_ENDPOINT handled there).
	LogLevel  string `env:"LOG_LEVEL,default=info"`
	LogFormat string `env:"LOG_FORMAT,default=auto"`

	// Console SPA origins allowed by CORS. Comma-separated list of full origins
	// (scheme + host[:port]). When empty in development mode (AIPLEX_DEV_MODE),
	// only HTTP loopback origins are allowed (never "*"); otherwise no
	// cross-origin request is allowed. Production should always set this.
	AllowedOrigins []string `env:"CONSOLE_ORIGINS,default="`

	// TrustedProxyHops is how many reverse proxies in front of the API append
	// to X-Forwarded-For. 0 (default) ignores the header and uses the peer
	// address; N takes the client address N entries from the right, never
	// from the left (which the client writes).
	TrustedProxyHops int `env:"TRUSTED_PROXY_HOPS,default=0"`

	// Self-service top-up approvals, FinOps viewer masking, and async BigQuery export.
	SelfServiceTopUpURL      string        `env:"AIPLEX_SELF_SERVICE_TOPUP_URL,default="`
	TopUpApproverGroups      []string      `env:"AIPLEX_TOPUP_APPROVER_GROUPS,default="`
	TopUpSurveyQuestionsJSON string        `env:"AIPLEX_TOPUP_SURVEY_QUESTIONS_JSON,default="`
	UsageMaskSalt            string        `env:"AIPLEX_USAGE_MASK_SALT,default="`
	BigQueryProject          string        `env:"AIPLEX_BIGQUERY_PROJECT,default="`
	BigQueryDataset          string        `env:"AIPLEX_BIGQUERY_DATASET,default="`
	BigQueryTable            string        `env:"AIPLEX_BIGQUERY_TABLE,default="`
	BigQueryEndpoint         string        `env:"AIPLEX_BIGQUERY_ENDPOINT,default="`
	BigQueryQueueSize        int           `env:"AIPLEX_BIGQUERY_QUEUE_SIZE,default=4096"`
	BigQueryBatchSize        int           `env:"AIPLEX_BIGQUERY_BATCH_SIZE,default=100"`
	BigQueryFlushInterval    time.Duration `env:"AIPLEX_BIGQUERY_FLUSH_INTERVAL,default=1s"`
	BigQueryRequestTimeout   time.Duration `env:"AIPLEX_BIGQUERY_REQUEST_TIMEOUT,default=5s"`

	// Billing: the deployment's Google Cloud billing account (price sync) and
	// its Cloud Billing export table (reconciliation), read by the
	// /api/v1/billing routes with the server's own Google identity
	// (Application Default Credentials or workload identity). They name
	// resources; no credential is configured here.
	BillingAccount          string `env:"AIPLEX_BILLING_ACCOUNT,default="`
	BillingExportTable      string `env:"AIPLEX_BILLING_EXPORT_TABLE,default="`
	BillingService          string `env:"AIPLEX_BILLING_SERVICE,default=C7E2-9256-1C43"`
	BillingJobProject       string `env:"AIPLEX_BILLING_JOB_PROJECT,default="`
	BillingPricingEndpoint  string `env:"AIPLEX_BILLING_PRICING_ENDPOINT,default="`
	BillingBigQueryEndpoint string `env:"AIPLEX_BILLING_BIGQUERY_ENDPOINT,default="`
}

// EffectiveMaxControlBodyBytes returns the control-plane body limit, falling back to DefaultMaxControlBodyBytes.
func (c *Config) EffectiveMaxControlBodyBytes() int64 {
	if c != nil && c.MaxControlBodyBytes > 0 {
		if c.MaxControlBodyBytes > MaxAllowedControlBodyBytes {
			return MaxAllowedControlBodyBytes
		}
		return c.MaxControlBodyBytes
	}
	return DefaultMaxControlBodyBytes
}

// EffectiveMaxModelBodyBytes returns the model invocation body limit, falling back to DefaultMaxModelBodyBytes.
func (c *Config) EffectiveMaxModelBodyBytes() int64 {
	if c != nil && c.MaxModelBodyBytes > 0 {
		if c.MaxModelBodyBytes > MaxAllowedModelBodyBytes {
			return MaxAllowedModelBodyBytes
		}
		return c.MaxModelBodyBytes
	}
	return DefaultMaxModelBodyBytes
}

// EffectiveMaxOTLPBodyBytes returns the OTLP receiver wire body limit, falling back to DefaultMaxOTLPBodyBytes.
func (c *Config) EffectiveMaxOTLPBodyBytes() int64 {
	if c != nil && c.MaxOTLPBodyBytes > 0 {
		if c.MaxOTLPBodyBytes > MaxAllowedOTLPBodyBytes {
			return MaxAllowedOTLPBodyBytes
		}
		return c.MaxOTLPBodyBytes
	}
	return DefaultMaxOTLPBodyBytes
}

// EffectiveMaxAgentBodyBytes returns the agent invocation body limit, falling back to DefaultMaxAgentBodyBytes.
func (c *Config) EffectiveMaxAgentBodyBytes() int64 {
	if c != nil && c.MaxAgentBodyBytes > 0 {
		if c.MaxAgentBodyBytes > MaxAllowedAgentBodyBytes {
			return MaxAllowedAgentBodyBytes
		}
		return c.MaxAgentBodyBytes
	}
	return DefaultMaxAgentBodyBytes
}

// EffectiveCallerRateLimitRPM returns the per-caller rate limit of gateway
// routes (0 when explicitly disabled in development mode).
func (c *Config) EffectiveCallerRateLimitRPM() int {
	if c == nil {
		return DefaultProdRateLimitRPM
	}
	if c.DevelopmentMode && (c.callerRateLimitDisabled || c.CallerRateLimitRPM < 0) {
		return 0
	}
	if c.CallerRateLimitRPM > 0 {
		return c.CallerRateLimitRPM
	}
	if c.DevelopmentMode {
		return DefaultDevRateLimitRPM
	}
	return DefaultProdRateLimitRPM
}

// EffectiveAdminRateLimitRPM returns the per-caller rate limit of all other
// routes, such as /api/v1/* and /auth/*. When unset, it
// defaults to max(EffectiveCallerRateLimitRPM(), DefaultProdAdminRateLimitRPM)
// (or 0 when development mode disables caller rate limits).
func (c *Config) EffectiveAdminRateLimitRPM() int {
	if c == nil {
		return DefaultProdAdminRateLimitRPM
	}
	base := c.EffectiveCallerRateLimitRPM()
	if base == 0 {
		return 0
	}
	if c.AdminRateLimitRPM > 0 {
		return c.AdminRateLimitRPM
	}
	return max(base, DefaultProdAdminRateLimitRPM)
}

// EffectiveRateLimitBackend returns where callers' requests are counted:
// "memory" (each replica for itself) or "store" (the SQL store, for all).
func (c *Config) EffectiveRateLimitBackend() string {
	if c == nil {
		return "memory"
	}
	if b := strings.ToLower(strings.TrimSpace(c.RateLimitBackend)); b != "" {
		return b
	}
	return "memory"
}

// EffectiveBreakerBackend returns who shares open circuit breakers: "memory"
// (each replica for itself) or "store" (the SQL store, for all).
func (c *Config) EffectiveBreakerBackend() string {
	if c == nil {
		return "memory"
	}
	if b := strings.ToLower(strings.TrimSpace(c.BreakerBackend)); b != "" {
		return b
	}
	return "memory"
}

// EffectiveReadHeaderTimeout returns the HTTP ReadHeaderTimeout, falling back to DefaultReadHeaderTimeout.
func (c *Config) EffectiveReadHeaderTimeout() time.Duration {
	if c != nil && c.ReadHeaderTimeout > 0 {
		return c.ReadHeaderTimeout
	}
	return DefaultReadHeaderTimeout
}

// EffectiveIdleTimeout returns the HTTP IdleTimeout, falling back to DefaultIdleTimeout.
func (c *Config) EffectiveIdleTimeout() time.Duration {
	if c != nil && c.IdleTimeout > 0 {
		return c.IdleTimeout
	}
	return DefaultIdleTimeout
}

// EffectiveDrainTimeout returns the graceful shutdown drain budget, falling
// back to DefaultDrainTimeout.
func (c *Config) EffectiveDrainTimeout() time.Duration {
	if c != nil && c.DrainTimeout > 0 {
		return c.DrainTimeout
	}
	return DefaultDrainTimeout
}

// EffectiveMaxInFlight returns the process-wide in-flight request limit,
// falling back to DefaultMaxInFlight.
func (c *Config) EffectiveMaxInFlight() int {
	if c != nil && c.MaxInFlight > 0 {
		return min(c.MaxInFlight, MaxAllowedInFlight)
	}
	return DefaultMaxInFlight
}

// EffectiveMaxQueued returns how many requests may wait for an in-flight
// slot, falling back to DefaultMaxQueued.
func (c *Config) EffectiveMaxQueued() int {
	if c != nil && c.MaxQueued > 0 {
		return min(c.MaxQueued, MaxAllowedQueued)
	}
	return DefaultMaxQueued
}

// EffectiveAdminMaxInFlight returns the size of the admin lane and of the
// self-service lane (0: every request shares the gateway lane).
func (c *Config) EffectiveAdminMaxInFlight() int {
	if c == nil {
		return DefaultAdminMaxInFlight
	}
	if c.AdminMaxInFlight < 0 {
		return 0
	}
	return min(c.AdminMaxInFlight, MaxAllowedInFlight)
}

// EffectiveAdminMaxQueued returns the queue depth of the admin lane and of the
// self-service lane.
func (c *Config) EffectiveAdminMaxQueued() int {
	if c != nil && c.AdminMaxQueued > 0 {
		return min(c.AdminMaxQueued, MaxAllowedQueued)
	}
	return DefaultAdminMaxQueued
}

// EffectiveQueueTimeout returns how long a request may wait for an in-flight
// slot, falling back to DefaultQueueTimeout.
func (c *Config) EffectiveQueueTimeout() time.Duration {
	if c != nil && c.QueueTimeout > 0 {
		return min(c.QueueTimeout, MaxAllowedQueueTimeout)
	}
	return DefaultQueueTimeout
}

// memoryPerBodyByte is how much of the Go memory limit stands for one byte of the open
// request bodies. A model call needs several times its prompt while AIPlex checks it.
const memoryPerBodyByte = 8

// EffectiveMaxInFlightBodyBytes returns the limit on the request bodies of the gateway
// calls that are open, by default a fixed part of the Go memory limit (GOMEMLIMIT).
// Without either there is none, and it returns 0.
func (c *Config) EffectiveMaxInFlightBodyBytes() int64 {
	if c != nil && c.MaxInFlightBodyBytes > 0 {
		return min(c.MaxInFlightBodyBytes, MaxAllowedInFlightBodyBytes)
	}
	if limit := debug.SetMemoryLimit(-1); limit < math.MaxInt64 {
		return limit / memoryPerBodyByte
	}
	return 0
}

// EffectiveMaxHeaderBytes returns the HTTP MaxHeaderBytes, falling back to DefaultMaxHeaderBytes.
func (c *Config) EffectiveMaxHeaderBytes() int {
	if c != nil && c.MaxHeaderBytes > 0 {
		if c.MaxHeaderBytes > MaxAllowedHeaderBytes {
			return MaxAllowedHeaderBytes
		}
		return c.MaxHeaderBytes
	}
	return DefaultMaxHeaderBytes
}

// EffectiveUsageRetention returns the usage ledger retention window, falling back to DefaultUsageRetention.
func (c *Config) EffectiveUsageRetention() time.Duration {
	if c != nil && c.UsageRetention > 0 {
		return c.UsageRetention
	}
	return DefaultUsageRetention
}

func configAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func validateConfigEndpointURL(envName, raw string, allowDevHTTP, allowPath bool) error {
	if raw == "" || len(raw) > 2048 || strings.TrimSpace(raw) != raw || strings.ContainsAny(raw, " \t\r\n\\%?#") {
		return fmt.Errorf("%s %q is not a valid URL", envName, raw)
	}
	if !strings.HasPrefix(raw, "https://") && !strings.HasPrefix(raw, "http://") {
		return fmt.Errorf("%s %q requires canonical lowercase http(s):// scheme", envName, raw)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(u.Host, "@") {
		return fmt.Errorf("%s %q must not contain userinfo, query or fragment", envName, raw)
	}
	if strings.HasSuffix(u.Host, ":") {
		return fmt.Errorf("%s %q has an empty port", envName, raw)
	}
	if port := u.Port(); port != "" {
		n, perr := strconv.Atoi(port)
		if perr != nil || n < 1 || n > 65535 || port[0] == '0' {
			return fmt.Errorf("%s %q has an invalid port", envName, raw)
		}
	}
	host := u.Hostname()
	if host == "" || len(host) > 253 || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") || strings.Contains(host, "..") {
		return fmt.Errorf("%s %q has an invalid host", envName, raw)
	}
	lowerHost := strings.ToLower(host)
	if lowerHost == "metadata.google.internal" || strings.HasSuffix(lowerHost, ".metadata.google.internal") ||
		lowerHost == "metadata.goog" || strings.HasSuffix(lowerHost, ".metadata.goog") ||
		strings.HasSuffix(lowerHost, ".localhost") {
		return fmt.Errorf("%s %q uses a disallowed metadata or local-subdomain host", envName, raw)
	}
	isLiteralLoopback := lowerHost == "localhost"
	if addr, aerr := netip.ParseAddr(host); aerr == nil {
		if strings.HasPrefix(u.Host, "[") && !addr.Is6() {
			return fmt.Errorf("%s %q brackets a non-IPv6 literal", envName, raw)
		}
		if host == "127.0.0.1" || host == "::1" {
			isLiteralLoopback = true
		}
		check := addr.Unmap()
		fromNAT64 := false
		if check.Is6() && configNAT64Prefix.Contains(check) {
			b := check.As16()
			check = netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})
			fromNAT64 = true
		}
		if !check.IsValid() || check.IsUnspecified() || check.IsMulticast() || check.IsLinkLocalUnicast() || check.IsLinkLocalMulticast() || (fromNAT64 && check.IsLoopback()) {
			return fmt.Errorf("%s %q uses a disallowed IP address", envName, raw)
		}
		for _, pfx := range configBlockedCIDR {
			if pfx.Contains(check) {
				return fmt.Errorf("%s %q uses a disallowed metadata or reserved IP address", envName, raw)
			}
		}
	} else {
		if strings.HasPrefix(u.Host, "[") || strings.Contains(host, ":") {
			return fmt.Errorf("%s %q has a malformed IP literal", envName, raw)
		}
		labels := strings.Split(host, ".")
		for _, label := range labels {
			if !configHostLabelRe.MatchString(label) {
				return fmt.Errorf("%s %q has an invalid DNS label", envName, raw)
			}
		}
		last := labels[len(labels)-1]
		if configAllDigits(last) || configHexLabelRe.MatchString(last) {
			return fmt.Errorf("%s %q has a non-canonical numeric host", envName, raw)
		}
	}
	if u.Scheme == "http" && !allowDevHTTP && !isLiteralLoopback {
		return fmt.Errorf("%s %q requires https:// outside development mode and literal loopback", envName, raw)
	}
	if !allowPath {
		if u.Path != "" {
			return fmt.Errorf("%s %q must be a bare scheme://host[:port] origin without path or trailing slash", envName, raw)
		}
		return nil
	}
	if u.Path != "" && u.Path != "/" {
		if !strings.HasPrefix(u.Path, "/") || strings.Contains(u.Path, "//") {
			return fmt.Errorf("%s %q has an invalid URL path", envName, raw)
		}
		trimmed := strings.TrimSuffix(u.Path, "/")
		for _, seg := range strings.Split(trimmed[1:], "/") {
			if seg == "" || seg == "." || seg == ".." || strings.Contains(seg, "..") || !configPathSegRe.MatchString(seg) {
				return fmt.Errorf("%s %q has an invalid URL path segment", envName, raw)
			}
		}
	}
	return nil
}

// ParseLogLevel reads a value of LOG_LEVEL. An empty one means the default.
func ParseLogLevel(name string) (zerolog.Level, error) {
	switch lower := strings.ToLower(name); lower {
	case "":
		return zerolog.InfoLevel, nil
	case "warning": // zerolog knows only "warn"
		return zerolog.WarnLevel, nil
	case "trace", "debug", "info", "warn", "error", "fatal", "panic", "disabled":
		return zerolog.ParseLevel(lower)
	}
	return zerolog.NoLevel, fmt.Errorf("LOG_LEVEL %q must be one of trace, debug, info, warn, warning, error, fatal, panic, disabled", name)
}

// Load reads Config from the environment.
func Load(ctx context.Context) (*Config, error) {
	var cfg Config
	if err := envconfig.Process(ctx, &cfg); err != nil {
		return nil, err
	}
	if err := cfg.ValidateIngressEnforcement(); err != nil {
		return nil, err
	}
	// Development mode binds to loopback unless HOST is set explicitly; an
	// explicit non-loopback HOST is refused below rather than overridden.
	if _, set := os.LookupEnv("HOST"); cfg.DevelopmentMode && !set {
		cfg.Host = "127.0.0.1"
	}
	if cfg.DevelopmentMode && cfg.Host != "localhost" {
		ip := net.ParseIP(cfg.Host)
		if ip == nil || !ip.IsLoopback() {
			return nil, fmt.Errorf("AIPLEX_DEV_MODE requires a loopback HOST (127.0.0.1, ::1 or localhost), got %q: development mode is never served on a network interface", cfg.Host)
		}
	}
	if cfg.Port < 1 || cfg.Port > 65535 {
		return nil, fmt.Errorf("PORT must be between 1 and 65535, got %d", cfg.Port)
	}
	if cfg.WorkloadPort < 1 || cfg.WorkloadPort > 65535 {
		return nil, fmt.Errorf("WORKLOAD_PORT must be between 1 and 65535, got %d", cfg.WorkloadPort)
	}
	if cfg.TrustedProxyHops < 0 || cfg.TrustedProxyHops > 16 {
		return nil, fmt.Errorf("TRUSTED_PROXY_HOPS must be between 0 and 16, got %d", cfg.TrustedProxyHops)
	}
	if _, err := ParseLogLevel(cfg.LogLevel); err != nil {
		return nil, err
	}
	for i, raw := range cfg.AllowedOrigins {
		o := strings.TrimSpace(raw)
		if o == "" || strings.EqualFold(o, "null") {
			return nil, fmt.Errorf("CONSOLE_ORIGINS entry %q is invalid", raw)
		}
		if o == "*" {
			if !cfg.DevelopmentMode {
				return nil, fmt.Errorf("CONSOLE_ORIGINS wildcard \"*\" is not allowed outside development mode")
			}
			cfg.AllowedOrigins[i] = "*"
			continue
		}
		if err := validateConfigEndpointURL("CONSOLE_ORIGINS", o, cfg.DevelopmentMode, false); err != nil {
			return nil, err
		}
		cfg.AllowedOrigins[i] = o
	}
	if cfg.PublicURL != "" {
		if err := validateConfigEndpointURL("AIPLEX_PUBLIC_URL", cfg.PublicURL, cfg.DevelopmentMode, true); err != nil {
			return nil, err
		}
		if u, err := url.Parse(cfg.PublicURL); err != nil || (u.Path != "" && u.Path != "/") {
			return nil, fmt.Errorf("AIPLEX_PUBLIC_URL %q must not include a path", cfg.PublicURL)
		}
	}
	if cfg.MCPRegistryURL != "" {
		if err := validateConfigEndpointURL("AIPLEX_MCP_REGISTRY_URL", cfg.MCPRegistryURL, cfg.DevelopmentMode, true); err != nil {
			return nil, err
		}
	}
	if cfg.MaxControlBodyBytes <= 0 || cfg.MaxControlBodyBytes > MaxAllowedControlBodyBytes {
		return nil, fmt.Errorf("AIPLEX_MAX_CONTROL_BODY_BYTES must be between 1 and %d", MaxAllowedControlBodyBytes)
	}
	if cfg.MaxModelBodyBytes <= 0 || cfg.MaxModelBodyBytes > MaxAllowedModelBodyBytes {
		return nil, fmt.Errorf("AIPLEX_MAX_MODEL_BODY_BYTES must be between 1 and %d", MaxAllowedModelBodyBytes)
	}
	if cfg.MaxOTLPBodyBytes < 1024 || cfg.MaxOTLPBodyBytes > MaxAllowedOTLPBodyBytes {
		return nil, fmt.Errorf("AIPLEX_OTLP_MAX_BODY_BYTES must be between 1024 and %d", MaxAllowedOTLPBodyBytes)
	}
	if cfg.MaxAgentBodyBytes <= 0 || cfg.MaxAgentBodyBytes > MaxAllowedAgentBodyBytes {
		return nil, fmt.Errorf("AIPLEX_MAX_AGENT_BODY_BYTES must be between 1 and %d", MaxAllowedAgentBodyBytes)
	}
	if cfg.ReadHeaderTimeout <= 0 {
		return nil, fmt.Errorf("AIPLEX_READ_HEADER_TIMEOUT must be positive")
	}
	if cfg.IdleTimeout <= 0 {
		return nil, fmt.Errorf("AIPLEX_IDLE_TIMEOUT must be positive")
	}
	if cfg.MaxHeaderBytes <= 0 || cfg.MaxHeaderBytes > MaxAllowedHeaderBytes {
		return nil, fmt.Errorf("AIPLEX_MAX_HEADER_BYTES must be between 1 and %d", MaxAllowedHeaderBytes)
	}
	if cfg.UsageRetention <= 0 {
		return nil, fmt.Errorf("AIPLEX_USAGE_RETENTION must be positive")
	}
	if cfg.MaxInFlight < 1 || cfg.MaxInFlight > MaxAllowedInFlight {
		return nil, fmt.Errorf("AIPLEX_MAX_IN_FLIGHT must be between 1 and %d", MaxAllowedInFlight)
	}
	if cfg.MaxQueued < 1 || cfg.MaxQueued > MaxAllowedQueued {
		return nil, fmt.Errorf("AIPLEX_MAX_QUEUED must be between 1 and %d", MaxAllowedQueued)
	}
	if cfg.AdminMaxInFlight < 0 || cfg.AdminMaxInFlight > MaxAllowedInFlight {
		return nil, fmt.Errorf("AIPLEX_ADMIN_MAX_IN_FLIGHT must be between 0 and %d", MaxAllowedInFlight)
	}
	if cfg.AdminMaxQueued < 1 || cfg.AdminMaxQueued > MaxAllowedQueued {
		return nil, fmt.Errorf("AIPLEX_ADMIN_MAX_QUEUED must be between 1 and %d", MaxAllowedQueued)
	}
	if cfg.QueueTimeout <= 0 || cfg.QueueTimeout > MaxAllowedQueueTimeout {
		return nil, fmt.Errorf("AIPLEX_QUEUE_TIMEOUT must be positive and at most %s", MaxAllowedQueueTimeout)
	}
	if cfg.MaxInFlightBodyBytes < 0 || cfg.MaxInFlightBodyBytes > MaxAllowedInFlightBodyBytes {
		return nil, fmt.Errorf("AIPLEX_MAX_IN_FLIGHT_BODY_BYTES must be between 0 and %d", MaxAllowedInFlightBodyBytes)
	}
	if _, set := os.LookupEnv("AIPLEX_CALLER_RATE_LIMIT_RPM"); !set {
		if cfg.DevelopmentMode {
			cfg.CallerRateLimitRPM = DefaultDevRateLimitRPM
		} else {
			cfg.CallerRateLimitRPM = DefaultProdRateLimitRPM
		}
	} else if cfg.CallerRateLimitRPM <= 0 {
		if !cfg.DevelopmentMode {
			return nil, fmt.Errorf("AIPLEX_CALLER_RATE_LIMIT_RPM must be positive outside development mode")
		}
		cfg.callerRateLimitDisabled = true
	}
	if _, set := os.LookupEnv("AIPLEX_ADMIN_RATE_LIMIT_RPM"); set && cfg.AdminRateLimitRPM <= 0 {
		return nil, fmt.Errorf("AIPLEX_ADMIN_RATE_LIMIT_RPM must be positive when set")
	}
	switch strings.ToLower(strings.TrimSpace(cfg.RateLimitBackend)) {
	case "", "memory", "store":
	default:
		return nil, fmt.Errorf("AIPLEX_RATE_LIMIT_BACKEND must be memory or store")
	}
	switch strings.ToLower(strings.TrimSpace(cfg.BreakerBackend)) {
	case "", "memory", "store":
	default:
		return nil, fmt.Errorf("AIPLEX_BREAKER_BACKEND must be memory or store")
	}
	if cfg.OAuthSessionCacheTTL < 0 || cfg.OAuthSessionCacheTTL > 5*time.Minute {
		return nil, fmt.Errorf("AIPLEX_OAUTH_SESSION_CACHE_TTL must be between 0 and 5m")
	}
	if cfg.QuotaClientDisconnectSettleAfter != 0 && (cfg.QuotaClientDisconnectSettleAfter < time.Minute || cfg.QuotaClientDisconnectSettleAfter > 720*time.Hour) {
		return nil, fmt.Errorf("AIPLEX_QUOTA_CLIENT_DISCONNECT_SETTLE_AFTER must be 0 or between 1m and 720h")
	}
	if cfg.QuotaUnknownAutoExpireAfter != 0 && (cfg.QuotaUnknownAutoExpireAfter < time.Minute || cfg.QuotaUnknownAutoExpireAfter > 720*time.Hour) {
		return nil, fmt.Errorf("AIPLEX_QUOTA_UNKNOWN_AUTO_EXPIRE_AFTER must be 0 or between 1m and 720h")
	}
	if _, set := os.LookupEnv("AIPLEX_UPSTREAM_BREAKER_MAX_COOLDOWN"); !set {
		// A longer cooldown on its own stays valid. It is just not doubled.
		cfg.UpstreamBreakerMaxCooldown = max(cfg.UpstreamBreakerMaxCooldown, cfg.UpstreamBreakerCooldown)
	}
	if err := validateUpstreamBreaker(&cfg); err != nil {
		return nil, err
	}
	if cfg.QuotaPolicyHandover < 0 || cfg.QuotaPolicyHandover > time.Hour {
		return nil, fmt.Errorf("AIPLEX_QUOTA_POLICY_HANDOVER must be between 0 and 1h")
	}
	if err := validateEnterpriseFinOpsConfig(&cfg); err != nil {
		return nil, err
	}
	if err := validateBillingConfig(&cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

var billingJobProjectRE = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)

// validateBillingConfig refuses a billing setting that is set but not
// usable, so a typo fails at startup instead of when an admin syncs.
// Settings are normalized in place.
func validateBillingConfig(cfg *Config) error {
	if v := strings.TrimSpace(cfg.BillingAccount); v != "" {
		id, err := pricesync.NormalizeBillingAccount(v)
		if err != nil {
			return fmt.Errorf("AIPLEX_BILLING_ACCOUNT: %v", err)
		}
		cfg.BillingAccount = id
	}
	if v := strings.TrimSpace(cfg.BillingExportTable); v != "" {
		if _, err := billingreconcile.ParseTable(v); err != nil {
			return fmt.Errorf("AIPLEX_BILLING_EXPORT_TABLE must be project.dataset.table (see docs/usage-ledger.md)")
		}
		cfg.BillingExportTable = v
	}
	service := strings.TrimSpace(cfg.BillingService)
	if service == "" {
		service = "C7E2-9256-1C43"
	}
	id, err := pricesync.NormalizeService(service)
	if err != nil {
		return fmt.Errorf("AIPLEX_BILLING_SERVICE: %v", err)
	}
	cfg.BillingService = id
	if v := strings.TrimSpace(cfg.BillingJobProject); v != "" && !billingJobProjectRE.MatchString(v) {
		return fmt.Errorf("AIPLEX_BILLING_JOB_PROJECT must be a project ID of 6 to 30 lowercase letters, digits and hyphens")
	}
	for name, v := range map[string]string{"AIPLEX_BILLING_PRICING_ENDPOINT": cfg.BillingPricingEndpoint, "AIPLEX_BILLING_BIGQUERY_ENDPOINT": cfg.BillingBigQueryEndpoint} {
		if v == "" {
			continue
		}
		if err := validateConfigEndpointURL(name, v, cfg.DevelopmentMode, false); err != nil {
			return err
		}
	}
	return nil
}

func validateEnterpriseFinOpsConfig(cfg *Config) error {
	if cfg.SelfServiceTopUpURL != "" {
		if err := validateConfigEndpointURL("AIPLEX_SELF_SERVICE_TOPUP_URL", cfg.SelfServiceTopUpURL, cfg.DevelopmentMode, true); err != nil {
			return err
		}
	}
	if raw := strings.TrimSpace(cfg.TopUpSurveyQuestionsJSON); raw != "" {
		var qs []budgets.TopUpSurveyQuestion
		dec := json.NewDecoder(bytes.NewReader([]byte(raw)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&qs); err != nil {
			return fmt.Errorf("AIPLEX_TOPUP_SURVEY_QUESTIONS_JSON: %w", err)
		}
		if err := dec.Decode(new(any)); err != io.EOF {
			return fmt.Errorf("AIPLEX_TOPUP_SURVEY_QUESTIONS_JSON contains trailing tokens")
		}
		if err := budgets.ValidateSurveyQuestions(qs); err != nil {
			return fmt.Errorf("AIPLEX_TOPUP_SURVEY_QUESTIONS_JSON: %w", err)
		}
	}
	if cfg.BigQueryProject != "" || cfg.BigQueryDataset != "" || cfg.BigQueryTable != "" || cfg.BigQueryEndpoint != "" {
		if strings.TrimSpace(cfg.BigQueryProject) == "" || strings.TrimSpace(cfg.BigQueryDataset) == "" || strings.TrimSpace(cfg.BigQueryTable) == "" {
			return fmt.Errorf("AIPLEX_BIGQUERY_PROJECT, AIPLEX_BIGQUERY_DATASET, and AIPLEX_BIGQUERY_TABLE must all be set together")
		}
		if cfg.BigQueryEndpoint != "" {
			if err := validateConfigEndpointURL("AIPLEX_BIGQUERY_ENDPOINT", cfg.BigQueryEndpoint, cfg.DevelopmentMode, false); err != nil {
				return err
			}
		}
		if cfg.BigQueryQueueSize <= 0 || cfg.BigQueryBatchSize <= 0 || cfg.BigQueryFlushInterval <= 0 || cfg.BigQueryRequestTimeout <= 0 {
			return fmt.Errorf("BigQuery queue, batch, flush, and request timeouts must be positive")
		}
	}
	return nil
}

// ValidateIngressEnforcement is also called by the API's identity constructor,
// whose callers may supply Config directly instead of using Load.
func (c *Config) ValidateIngressEnforcement() error {
	if c.IAPRequired && c.DevelopmentMode {
		return fmt.Errorf("AIPLEX_IAP_REQUIRED requires production authentication; disable AIPLEX_DEV_MODE")
	}
	if c.IAPRequired && !c.IAPEnabled {
		return fmt.Errorf("AIPLEX_IAP_REQUIRED requires AIPLEX_IAP_ENABLED")
	}
	if c.IAPEnabled && strings.TrimSpace(c.IAPAudience) == "" {
		return fmt.Errorf("AIPLEX_IAP_ENABLED requires AIPLEX_IAP_AUDIENCE")
	}
	if c.IAPAudience != strings.TrimSpace(c.IAPAudience) || strings.ContainsAny(c.IAPAudience, " \r\n\t") {
		return fmt.Errorf("AIPLEX_IAP_AUDIENCE must be an exact audience without whitespace")
	}
	for _, level := range c.IAPAccessLevels {
		if strings.TrimSpace(level) == "" || level != strings.TrimSpace(level) || strings.ContainsAny(level, " \r\n\t") {
			return fmt.Errorf("AIPLEX_IAP_ACCESS_LEVELS must contain non-empty exact access level names")
		}
	}
	return nil
}

// Bounds of the upstream circuit breaker, the same as those of a routed model's.
const (
	MaxUpstreamBreakerFailures = 1000
	MinUpstreamBreakerCooldown = time.Second
	MaxUpstreamBreakerCooldown = time.Hour
)

func validateUpstreamBreaker(cfg *Config) error {
	if cfg.UpstreamBreakerFailures < 0 || cfg.UpstreamBreakerFailures > MaxUpstreamBreakerFailures {
		return fmt.Errorf("AIPLEX_UPSTREAM_BREAKER_FAILURES must be between 0 and %d", MaxUpstreamBreakerFailures)
	}
	if cfg.UpstreamBreakerCooldown < MinUpstreamBreakerCooldown || cfg.UpstreamBreakerCooldown > MaxUpstreamBreakerCooldown {
		return fmt.Errorf("AIPLEX_UPSTREAM_BREAKER_COOLDOWN must be between 1s and 1h")
	}
	if cfg.UpstreamBreakerMaxCooldown < cfg.UpstreamBreakerCooldown || cfg.UpstreamBreakerMaxCooldown > MaxUpstreamBreakerCooldown {
		return fmt.Errorf("AIPLEX_UPSTREAM_BREAKER_MAX_COOLDOWN must be between AIPLEX_UPSTREAM_BREAKER_COOLDOWN and 1h")
	}
	return nil
}
