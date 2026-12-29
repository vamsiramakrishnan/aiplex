// Binary aiplex-egress-extproc runs the standalone Envoy ext_proc v3 gRPC
// bridge forwarding pre-dispatch evaluation and usage settlement to AIPlex.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout/extproc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/keepalive"
)

var (
	version = "dev"
	commit  = "none"
)

var envVarNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type daemonConfig struct {
	ListenAddr      string
	HealthAddr      string
	AIPlexURL       string
	TLSCertFile     string
	TLSKeyFile      string
	StaticBearerEnv string
	LogLevel        string
	Bridge          extproc.Config
	Transport       transportConfig

	staticBearerToken string
}

// transportConfig holds the gRPC server settings that decide how the bridge
// behaves behind a fleet of Envoy proxies. Envoy keeps long-lived HTTP/2
// connections to an ext_proc cluster, so without a connection age new replicas
// receive no streams after a scale-out, and without a permissive keepalive
// enforcement policy Envoy's connection keepalive pings are answered with
// GOAWAY (too_many_pings), dropping every stream on that connection.
type transportConfig struct {
	// MaxConcurrentStreams caps streams per HTTP/2 connection. 0 keeps the
	// gRPC default (unbounded).
	MaxConcurrentStreams int
	// KeepaliveTime is how often the server pings an idle connection;
	// KeepaliveTimeout is how long it waits for the ack before closing it.
	KeepaliveTime    time.Duration
	KeepaliveTimeout time.Duration
	// KeepaliveMinTime is the shortest client ping interval the server
	// tolerates. It must not exceed Envoy's connection_keepalive interval.
	KeepaliveMinTime time.Duration
	// MaxConnectionAge sends GOAWAY to a connection after this age so Envoy
	// rebalances across replicas; MaxConnectionAgeGrace then lets in-flight
	// streams (long model responses) finish. 0 disables either.
	MaxConnectionAge      time.Duration
	MaxConnectionAgeGrace time.Duration
}

func defaultTransportConfig() transportConfig {
	return transportConfig{
		KeepaliveTime:    30 * time.Second,
		KeepaliveTimeout: 10 * time.Second,
		KeepaliveMinTime: 10 * time.Second,
	}
}

func (t transportConfig) validate() error {
	if t.MaxConcurrentStreams < 0 {
		return fmt.Errorf("max-concurrent-streams must not be negative")
	}
	for name, d := range map[string]time.Duration{
		"keepalive-time":           t.KeepaliveTime,
		"keepalive-timeout":        t.KeepaliveTimeout,
		"keepalive-min-time":       t.KeepaliveMinTime,
		"max-connection-age":       t.MaxConnectionAge,
		"max-connection-age-grace": t.MaxConnectionAgeGrace,
	} {
		if d < 0 {
			return fmt.Errorf("%s must not be negative", name)
		}
	}
	if t.MaxConnectionAgeGrace > 0 && t.MaxConnectionAge == 0 {
		return fmt.Errorf("max-connection-age-grace requires max-connection-age")
	}
	return nil
}

func (t transportConfig) serverOptions() []grpc.ServerOption {
	params := keepalive.ServerParameters{
		Time:                  t.KeepaliveTime,
		Timeout:               t.KeepaliveTimeout,
		MaxConnectionAge:      t.MaxConnectionAge,
		MaxConnectionAgeGrace: t.MaxConnectionAgeGrace,
	}
	opts := []grpc.ServerOption{
		grpc.KeepaliveParams(params),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{
			MinTime:             t.KeepaliveMinTime,
			PermitWithoutStream: true,
		}),
	}
	if t.MaxConcurrentStreams > 0 {
		opts = append(opts, grpc.MaxConcurrentStreams(uint32(t.MaxConcurrentStreams)))
	}
	return opts
}

type runningEndpoints struct {
	GRPCAddr   string
	HealthAddr string
}

type runningDaemon struct {
	endpoints runningEndpoints
	ready     *atomic.Bool
	healthSrv *health.Server
	httpSrv   *http.Server
	grpcSrv   *grpc.Server
	grpcLn    net.Listener
	healthLn  net.Listener
	errCh     chan error
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if len(os.Args) > 1 && os.Args[1] == renderEnvoyCommand {
		if err := runRenderEnvoy(os.Args[2:], os.Stderr); err != nil {
			slog.Error("render-envoy failed", "error", err)
			os.Exit(2)
		}
		return
	}

	cfg, err := parseConfig(os.Args[1:], os.LookupEnv, io.Discard)
	if err != nil {
		slog.Error("invalid configuration", "error", err)
		os.Exit(2)
	}
	logger := buildLogger(cfg.LogLevel, os.Stderr)
	cfg.Bridge.Logger = logger

	if err := run(ctx, cfg, nil); err != nil {
		logger.Error("aiplex-egress-extproc exited with error", "error", err)
		os.Exit(1)
	}
}

func parseConfig(args []string, lookupEnv func(string) (string, bool), flagErrOut io.Writer) (daemonConfig, error) {
	cfg := defaultDaemonConfig()
	if err := applyEnvDefaults(&cfg, lookupEnv); err != nil {
		return daemonConfig{}, err
	}
	if err := parseFlags(&cfg, args, lookupEnv, flagErrOut); err != nil {
		return daemonConfig{}, err
	}
	if err := finalizeDaemonConfig(&cfg, lookupEnv); err != nil {
		return daemonConfig{}, err
	}
	return cfg, nil
}

func defaultDaemonConfig() daemonConfig {
	return daemonConfig{
		ListenAddr: ":9443",
		HealthAddr: ":9444",
		LogLevel:   "info",
		Bridge:     extproc.DefaultConfig(),
		Transport:  defaultTransportConfig(),
	}
}

func applyEnvDefaults(cfg *daemonConfig, lookupEnv func(string) (string, bool)) error {
	setEnvString(lookupEnv, "AIPLEX_EGRESS_LISTEN_ADDR", &cfg.ListenAddr)
	setEnvString(lookupEnv, "AIPLEX_EGRESS_HEALTH_ADDR", &cfg.HealthAddr)
	setEnvString(lookupEnv, "AIPLEX_EGRESS_AIPLEX_URL", &cfg.AIPlexURL)
	setEnvString(lookupEnv, "AIPLEX_EGRESS_PROXY_ID", &cfg.Bridge.ProxyID)
	setEnvString(lookupEnv, "AIPLEX_EGRESS_ACCESS_POINT", &cfg.Bridge.AccessPointID)
	setEnvString(lookupEnv, "AIPLEX_EGRESS_IDENTITY_HEADER", &cfg.Bridge.IdentityHeader)
	setEnvString(lookupEnv, "AIPLEX_EGRESS_PROXY_SERVICE_ACCOUNT", &cfg.Bridge.ProxyServiceAccount)
	setEnvString(lookupEnv, "AIPLEX_EGRESS_TLS_CERT", &cfg.TLSCertFile)
	setEnvString(lookupEnv, "AIPLEX_EGRESS_TLS_KEY", &cfg.TLSKeyFile)
	setEnvString(lookupEnv, "AIPLEX_EGRESS_STATIC_BEARER_ENV", &cfg.StaticBearerEnv)
	setEnvString(lookupEnv, "AIPLEX_EGRESS_LOG_LEVEL", &cfg.LogLevel)

	if err := applyEnvTypedDefaults(cfg, lookupEnv); err != nil {
		return err
	}
	return nil
}

func applyEnvTypedDefaults(cfg *daemonConfig, lookupEnv func(string) (string, bool)) error {
	if raw, ok := lookupEnv("AIPLEX_EGRESS_METADATA_NAMESPACES"); ok {
		cfg.Bridge.MetadataNamespaces = splitCSV(raw)
	} else {
		cfg.Bridge.MetadataNamespaces = nil
	}
	if raw, ok := lookupEnv("AIPLEX_EGRESS_EXEMPT_AUTH_HOSTS"); ok {
		cfg.Bridge.ExemptAuthHosts = splitCSV(raw)
	} else {
		cfg.Bridge.ExemptAuthHosts = nil
	}
	if raw, ok := lookupEnv("AIPLEX_EGRESS_HOST_WIRE_OVERRIDES"); ok && strings.TrimSpace(raw) != "" {
		overrides, err := parseWireOverrides(raw)
		if err != nil {
			return fmt.Errorf("AIPLEX_EGRESS_HOST_WIRE_OVERRIDES: %w", err)
		}
		cfg.Bridge.HostWireOverrides = overrides
	}
	if err := applyEnvBool("AIPLEX_EGRESS_ALLOW_NON_HUMAN_WORKLOAD", lookupEnv, &cfg.Bridge.AllowNonHumanWorkloadMode); err != nil {
		return err
	}
	if err := applyEnvBool("AIPLEX_EGRESS_ALLOW_REQUEST_TRANSFORM", lookupEnv, &cfg.Bridge.AllowRequestTransform); err != nil {
		return err
	}
	if err := applyEnvBool("AIPLEX_EGRESS_REQUIRE_BAIC_TOKEN_BUDGET", lookupEnv, &cfg.Bridge.RequireBAICTokenBudget); err != nil {
		return err
	}
	if err := applyEnvInt("AIPLEX_EGRESS_MAX_REQUEST_BODY_BYTES", lookupEnv, &cfg.Bridge.MaxRequestBodyBytes); err != nil {
		return err
	}
	if err := applyEnvInt("AIPLEX_EGRESS_MAX_UNARY_USAGE_BYTES", lookupEnv, &cfg.Bridge.MaxUnaryUsageBytes); err != nil {
		return err
	}
	if err := applyEnvDuration("AIPLEX_EGRESS_EVALUATE_TIMEOUT", lookupEnv, &cfg.Bridge.EvaluateTimeout); err != nil {
		return err
	}
	if err := applyEnvDuration("AIPLEX_EGRESS_SETTLE_TIMEOUT", lookupEnv, &cfg.Bridge.SettleTimeout); err != nil {
		return err
	}
	if err := applyEnvInt("AIPLEX_EGRESS_MAX_CONCURRENT_STREAMS", lookupEnv, &cfg.Transport.MaxConcurrentStreams); err != nil {
		return err
	}
	for key, dst := range map[string]*time.Duration{
		"AIPLEX_EGRESS_KEEPALIVE_TIME":           &cfg.Transport.KeepaliveTime,
		"AIPLEX_EGRESS_KEEPALIVE_TIMEOUT":        &cfg.Transport.KeepaliveTimeout,
		"AIPLEX_EGRESS_KEEPALIVE_MIN_TIME":       &cfg.Transport.KeepaliveMinTime,
		"AIPLEX_EGRESS_MAX_CONNECTION_AGE":       &cfg.Transport.MaxConnectionAge,
		"AIPLEX_EGRESS_MAX_CONNECTION_AGE_GRACE": &cfg.Transport.MaxConnectionAgeGrace,
	} {
		if err := applyEnvDuration(key, lookupEnv, dst); err != nil {
			return err
		}
	}
	return nil
}

func parseFlags(cfg *daemonConfig, args []string, lookupEnv func(string) (string, bool), flagErrOut io.Writer) error {
	if flagErrOut == nil {
		flagErrOut = io.Discard
	}
	fs := flag.NewFlagSet("aiplex-egress-extproc", flag.ContinueOnError)
	fs.SetOutput(flagErrOut)

	nsDefault := strings.Join(extproc.DefaultMetadataNamespaces(), ",")
	if v, ok := lookupEnv("AIPLEX_EGRESS_METADATA_NAMESPACES"); ok {
		nsDefault = v
	}
	exemptDefault := strings.Join(extproc.DefaultExemptAuthHosts(), ",")
	if v, ok := lookupEnv("AIPLEX_EGRESS_EXEMPT_AUTH_HOSTS"); ok {
		exemptDefault = v
	}

	fs.StringVar(&cfg.ListenAddr, "listen-addr", cfg.ListenAddr, "gRPC ext_proc listen address")
	fs.StringVar(&cfg.HealthAddr, "health-addr", cfg.HealthAddr, "HTTP health server listen address")
	fs.StringVar(&cfg.AIPlexURL, "aiplex-url", cfg.AIPlexURL, "AIPlex API base URL")
	fs.StringVar(&cfg.Bridge.ProxyID, "proxy-id", cfg.Bridge.ProxyID, "egress proxy identifier")
	fs.StringVar(&cfg.Bridge.AccessPointID, "access-point", cfg.Bridge.AccessPointID, "optional bound access point ID")
	fs.StringVar(&cfg.Bridge.IdentityHeader, "identity-header", cfg.Bridge.IdentityHeader, "optional stripped corporate assertion header")
	nsVal := fs.String("metadata-namespaces", nsDefault, "comma-separated Envoy metadata namespaces")
	exemptVal := fs.String("exempt-auth-hosts", exemptDefault, "comma-separated exempt auth hosts")
	overridesVal := fs.String("host-wire-overrides", "", "comma-separated host=wire overrides")
	fs.BoolVar(&cfg.Bridge.AllowNonHumanWorkloadMode, "allow-non-human-workload", cfg.Bridge.AllowNonHumanWorkloadMode, "allow service-account and static-token non-human workloads")
	fs.BoolVar(&cfg.Bridge.AllowRequestTransform, "allow-request-transform", cfg.Bridge.AllowRequestTransform, "apply AIPlex request transformed_body mutations")
	fs.BoolVar(&cfg.Bridge.RequireBAICTokenBudget, "require-baic-token-budget", cfg.Bridge.RequireBAICTokenBudget, "require a per-principal USD token budget before Business AI Code generation")
	fs.StringVar(&cfg.Bridge.ProxyServiceAccount, "proxy-service-account", cfg.Bridge.ProxyServiceAccount, "shared proxy service account email to block")
	fs.IntVar(&cfg.Bridge.MaxRequestBodyBytes, "max-request-body-bytes", cfg.Bridge.MaxRequestBodyBytes, "max buffered request body bytes")
	fs.IntVar(&cfg.Bridge.MaxUnaryUsageBytes, "max-unary-usage-bytes", cfg.Bridge.MaxUnaryUsageBytes, "max buffered unary response body bytes for usage extraction")
	fs.DurationVar(&cfg.Bridge.EvaluateTimeout, "evaluate-timeout", cfg.Bridge.EvaluateTimeout, "timeout for /api/v1/egress/evaluate")
	fs.DurationVar(&cfg.Bridge.SettleTimeout, "settle-timeout", cfg.Bridge.SettleTimeout, "timeout for /api/v1/egress/settle")
	fs.StringVar(&cfg.TLSCertFile, "tls-cert", cfg.TLSCertFile, "optional TLS certificate PEM path")
	fs.StringVar(&cfg.TLSKeyFile, "tls-key", cfg.TLSKeyFile, "optional TLS private key PEM path")
	fs.StringVar(&cfg.StaticBearerEnv, "static-bearer-env", cfg.StaticBearerEnv, "environment variable name containing a static workload bearer token")
	fs.StringVar(&cfg.LogLevel, "log-level", cfg.LogLevel, "log level (debug, info, warn, error)")
	fs.IntVar(&cfg.Transport.MaxConcurrentStreams, "max-concurrent-streams", cfg.Transport.MaxConcurrentStreams, "max ext_proc streams per HTTP/2 connection (0: gRPC default)")
	fs.DurationVar(&cfg.Transport.KeepaliveTime, "keepalive-time", cfg.Transport.KeepaliveTime, "server ping interval on idle connections")
	fs.DurationVar(&cfg.Transport.KeepaliveTimeout, "keepalive-timeout", cfg.Transport.KeepaliveTimeout, "wait for a ping ack before closing the connection")
	fs.DurationVar(&cfg.Transport.KeepaliveMinTime, "keepalive-min-time", cfg.Transport.KeepaliveMinTime, "shortest client ping interval tolerated (keep at or below Envoy's connection_keepalive interval)")
	fs.DurationVar(&cfg.Transport.MaxConnectionAge, "max-connection-age", cfg.Transport.MaxConnectionAge, "send GOAWAY after this connection age so Envoy rebalances (0: never)")
	fs.DurationVar(&cfg.Transport.MaxConnectionAgeGrace, "max-connection-age-grace", cfg.Transport.MaxConnectionAgeGrace, "time in-flight streams may continue after GOAWAY (0: unbounded)")

	if err := fs.Parse(args); err != nil {
		return err
	}
	setFlags := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) { setFlags[f.Name] = true })

	if setFlags["metadata-namespaces"] {
		cfg.Bridge.MetadataNamespaces = splitCSV(*nsVal)
	}
	if setFlags["exempt-auth-hosts"] {
		cfg.Bridge.ExemptAuthHosts = splitCSV(*exemptVal)
	}
	if setFlags["host-wire-overrides"] {
		overrides, err := parseWireOverrides(*overridesVal)
		if err != nil {
			return fmt.Errorf("--host-wire-overrides: %w", err)
		}
		cfg.Bridge.HostWireOverrides = overrides
	}
	return nil
}

func finalizeDaemonConfig(cfg *daemonConfig, lookupEnv func(string) (string, bool)) error {
	if strings.TrimSpace(cfg.ListenAddr) == "" {
		return fmt.Errorf("listen-addr is required")
	}
	if strings.TrimSpace(cfg.AIPlexURL) == "" {
		return fmt.Errorf("aiplex-url is required")
	}
	if (cfg.TLSCertFile == "") != (cfg.TLSKeyFile == "") {
		return fmt.Errorf("tls-cert and tls-key must both be specified together")
	}
	if err := cfg.Transport.validate(); err != nil {
		return err
	}
	if cfg.StaticBearerEnv != "" {
		if !envVarNameRe.MatchString(cfg.StaticBearerEnv) {
			return fmt.Errorf("invalid static-bearer-env variable name %q", cfg.StaticBearerEnv)
		}
		if token, ok := lookupEnv(cfg.StaticBearerEnv); ok && strings.TrimSpace(token) != "" {
			if !cfg.Bridge.AllowNonHumanWorkloadMode {
				return fmt.Errorf("static bearer token via %s requires --allow-non-human-workload", cfg.StaticBearerEnv)
			}
			cfg.staticBearerToken = strings.TrimSpace(token)
		}
	}
	if err := cfg.Bridge.Validate(); err != nil {
		return err
	}
	_, err := extproc.NewHTTPClient(extproc.HTTPClientConfig{
		BaseURL:                   cfg.AIPlexURL,
		StaticBearerToken:         cfg.staticBearerToken,
		AllowNonHumanWorkloadMode: cfg.Bridge.AllowNonHumanWorkloadMode,
	})
	return err
}

func run(ctx context.Context, cfg daemonConfig, readyNotify chan<- runningEndpoints) error {
	d, err := startDaemon(cfg)
	if err != nil {
		return err
	}
	if cfg.Bridge.Logger != nil {
		cfg.Bridge.Logger.Info("aiplex-egress-extproc started",
			"version", version,
			"commit", commit,
			"grpc_addr", d.endpoints.GRPCAddr,
			"health_addr", d.endpoints.HealthAddr,
		)
	}
	if readyNotify != nil {
		readyNotify <- d.endpoints
	}

	var runErr error
	select {
	case <-ctx.Done():
		runErr = d.shutdown()
	case err := <-d.errCh:
		runErr = err
		_ = d.shutdown()
	}
	return runErr
}

func startDaemon(cfg daemonConfig) (*runningDaemon, error) {
	httpClient, err := extproc.NewHTTPClient(extproc.HTTPClientConfig{
		BaseURL:                   cfg.AIPlexURL,
		StaticBearerToken:         cfg.staticBearerToken,
		AllowNonHumanWorkloadMode: cfg.Bridge.AllowNonHumanWorkloadMode,
	})
	if err != nil {
		return nil, err
	}
	bridgeSrv, err := extproc.NewServer(httpClient, cfg.Bridge)
	if err != nil {
		return nil, err
	}
	grpcOpts, err := buildGRPCOptions(cfg)
	if err != nil {
		return nil, err
	}
	grpcLn, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		return nil, fmt.Errorf("listen gRPC %q: %w", cfg.ListenAddr, err)
	}

	ready := &atomic.Bool{}
	healthLn, httpSrv, err := startHealthServer(cfg.HealthAddr, ready)
	if err != nil {
		_ = grpcLn.Close()
		return nil, err
	}

	grpcSrv := grpc.NewServer(grpcOpts...)
	extprocv3.RegisterExternalProcessorServer(grpcSrv, bridgeSrv)
	grpcHealth := health.NewServer()
	grpcHealth.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)
	healthpb.RegisterHealthServer(grpcSrv, grpcHealth)

	ready.Store(true)
	errCh := make(chan error, 2)
	go serveGRPC(grpcSrv, grpcLn, errCh)
	if httpSrv != nil && healthLn != nil {
		go serveHealth(httpSrv, healthLn, errCh)
	}

	endpoints := runningEndpoints{GRPCAddr: grpcLn.Addr().String()}
	if healthLn != nil {
		endpoints.HealthAddr = healthLn.Addr().String()
	}
	return &runningDaemon{
		endpoints: endpoints,
		ready:     ready,
		healthSrv: grpcHealth,
		httpSrv:   httpSrv,
		grpcSrv:   grpcSrv,
		grpcLn:    grpcLn,
		healthLn:  healthLn,
		errCh:     errCh,
	}, nil
}

func buildGRPCOptions(cfg daemonConfig) ([]grpc.ServerOption, error) {
	maxRecv := cfg.Bridge.MaxRequestBodyBytes + (256 << 10)
	if maxRecv <= 0 {
		maxRecv = egresscallout.MaxBodyBytes + (256 << 10)
	}
	opts := append([]grpc.ServerOption{grpc.MaxRecvMsgSize(maxRecv)}, cfg.Transport.serverOptions()...)
	if cfg.TLSCertFile != "" {
		cert, err := tls.LoadX509KeyPair(cfg.TLSCertFile, cfg.TLSKeyFile)
		if err != nil {
			return nil, fmt.Errorf("load TLS keypair: %w", err)
		}
		tlsCfg := &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{cert},
		}
		opts = append(opts, grpc.Creds(credentials.NewTLS(tlsCfg)))
	}
	return opts, nil
}

func startHealthServer(addr string, ready *atomic.Bool) (net.Listener, *http.Server, error) {
	if strings.TrimSpace(addr) == "" {
		return nil, nil, nil
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, nil, fmt.Errorf("listen health %q: %w", addr, err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeHealthJSON(w, http.StatusOK, `{"status":"ok"}`)
	})
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		if ready.Load() {
			writeHealthJSON(w, http.StatusOK, `{"status":"ready"}`)
			return
		}
		writeHealthJSON(w, http.StatusServiceUnavailable, `{"status":"not_ready"}`)
	})
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       5 * time.Second,
		WriteTimeout:      5 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
	return ln, srv, nil
}

func writeHealthJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func serveGRPC(srv *grpc.Server, ln net.Listener, errCh chan<- error) {
	if err := srv.Serve(ln); err != nil {
		errCh <- fmt.Errorf("gRPC serve: %w", err)
	}
}

func serveHealth(srv *http.Server, ln net.Listener, errCh chan<- error) {
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		errCh <- fmt.Errorf("health serve: %w", err)
	}
}

func (d *runningDaemon) shutdown() error {
	if d == nil {
		return nil
	}
	d.ready.Store(false)
	if d.healthSrv != nil {
		d.healthSrv.SetServingStatus("", healthpb.HealthCheckResponse_NOT_SERVING)
	}
	var shutdownErr error
	if d.httpSrv != nil {
		shCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := d.httpSrv.Shutdown(shCtx); err != nil {
			shutdownErr = err
		}
		cancel()
	}
	if d.grpcSrv != nil {
		timer := time.AfterFunc(10*time.Second, d.grpcSrv.Stop)
		d.grpcSrv.GracefulStop()
		timer.Stop()
	}
	return shutdownErr
}

func buildLogger(level string, w io.Writer) *slog.Logger {
	var lvl slog.Level
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		lvl = slog.LevelDebug
	case "warn", "warning":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: lvl}))
}

func setEnvString(lookup func(string) (string, bool), key string, dst *string) {
	if v, ok := lookup(key); ok {
		*dst = strings.TrimSpace(v)
	}
}

func applyEnvBool(key string, lookup func(string) (string, bool), dst *bool) error {
	raw, ok := lookup(key)
	if !ok || strings.TrimSpace(raw) == "" {
		return nil
	}
	v, err := strconv.ParseBool(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("%s: invalid boolean %q", key, raw)
	}
	*dst = v
	return nil
}

func applyEnvInt(key string, lookup func(string) (string, bool), dst *int) error {
	raw, ok := lookup(key)
	if !ok || strings.TrimSpace(raw) == "" {
		return nil
	}
	v, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("%s: invalid integer %q", key, raw)
	}
	*dst = v
	return nil
}

func applyEnvDuration(key string, lookup func(string) (string, bool), dst *time.Duration) error {
	raw, ok := lookup(key)
	if !ok || strings.TrimSpace(raw) == "" {
		return nil
	}
	v, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("%s: invalid duration %q", key, raw)
	}
	*dst = v
	return nil
}

func splitCSV(raw string) []string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return []string{}
	}
	parts := strings.Split(trimmed, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func parseWireOverrides(raw string) (map[string]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	out := make(map[string]string)
	for _, entry := range strings.Split(trimmed, ",") {
		pair := strings.TrimSpace(entry)
		if pair == "" {
			continue
		}
		host, wire, ok := strings.Cut(pair, "=")
		if !ok || strings.TrimSpace(host) == "" || strings.TrimSpace(wire) == "" {
			return nil, fmt.Errorf("expected host=wire entry, got %q", pair)
		}
		out[strings.TrimSpace(host)] = strings.TrimSpace(wire)
	}
	return out, nil
}
