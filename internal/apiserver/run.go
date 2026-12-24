package apiserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
)

// RunOptions configures an AIPlex API server process.
type RunOptions struct {
	// Version is reported as the OpenTelemetry service.version.
	Version string
	// Host overrides config.Host when non-empty.
	Host string
	// Port overrides config.Port when positive.
	Port int
	// DrainTimeout overrides config.DrainTimeout when positive.
	DrainTimeout time.Duration
	// ForceClose, when closed during drain, forces immediate srv.Close()
	// (wired to the second SIGTERM/SIGINT by NotifyShutdownSignals).
	ForceClose <-chan struct{}
	// Listener optionally supplies a pre-bound TCP listener (primarily for
	// hermetic tests using kernel-assigned ephemeral ports).
	Listener net.Listener
}

// NotifyShutdownSignals returns a context cancelled on the first SIGINT or
// SIGTERM and a forceClose channel closed on a second signal. Call stop when
// finished to deregister the signal handler.
func NotifyShutdownSignals(parent context.Context) (ctx context.Context, forceClose <-chan struct{}, stop func()) {
	ctx, cancel := context.WithCancel(parent)
	force := make(chan struct{})
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	stopCh := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-stopCh:
			return
		case <-parent.Done():
			cancel()
			return
		case sig := <-sigCh:
			log.Info().Str("signal", sig.String()).Msg("received shutdown signal; starting drain")
			cancel()
		}
		select {
		case <-stopCh:
			return
		case <-parent.Done():
			return
		case sig := <-sigCh:
			log.Warn().Str("signal", sig.String()).Msg("received second shutdown signal; forcing immediate close")
			close(force)
		}
	}()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			signal.Stop(sigCh)
			close(stopCh)
			cancel()
			<-done
		})
	}
	return ctx, force, stop
}

// setupLogging writes structured JSON in production by default (for SIEM/OTel
// collectors), and human-readable lines in development mode or with
// LOG_FORMAT=console. Lines that packages write through log/slog, and those of
// the standard logger, go the same way.
func setupLogging(cfg *config.Config, out io.Writer) error {
	level, err := config.ParseLogLevel(cfg.LogLevel)
	if err != nil {
		return err
	}
	zerolog.SetGlobalLevel(level)
	logFmt := strings.ToLower(strings.TrimSpace(cfg.LogFormat))
	if logFmt == "console" || (logFmt != "json" && cfg.DevelopmentMode) {
		log.Logger = log.Output(zerolog.ConsoleWriter{Out: out, TimeFormat: time.RFC3339})
	} else {
		log.Logger = zerolog.New(out).With().Timestamp().Logger()
	}
	// net/http reports its errors through the standard logger. slog takes those
	// lines for info, and LOG_LEVEL=warn would hide them.
	slog.SetLogLoggerLevel(slog.LevelWarn)
	slog.SetDefault(slog.New(zerolog.NewSlogHandler(log.Logger)))
	return nil
}

// Run configures, starts and gracefully drains the AIPlex API server when
// ctx is cancelled (or when AIPLEX_EXIT_WITH_PARENT's parent exits).
func Run(ctx context.Context, opts RunOptions) error {
	ctx = watchParent(ctx)

	// Config
	cfg, err := config.Load(ctx)
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}
	if opts.Host != "" {
		cfg.Host = opts.Host
	}
	if opts.Port > 0 {
		cfg.Port = opts.Port
	}
	if opts.DrainTimeout > 0 {
		cfg.DrainTimeout = opts.DrainTimeout
	}

	if err := setupLogging(cfg, os.Stderr); err != nil {
		return err
	}

	ver := opts.Version
	if ver == "" {
		ver = "dev"
	}

	// Telemetry: OTLP export only when OTEL_EXPORTER_OTLP_ENDPOINT (or a
	// per-signal endpoint) is set; trace identifiers and /metrics always.
	tel, err := telemetry.Setup(ctx, telemetry.Options{ServiceVersion: ver})
	if err != nil {
		return fmt.Errorf("telemetry configuration failed: %w", err)
	}
	defer func() {
		flush, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tel.Shutdown(flush)
	}()
	log.Info().Bool("traces_exported", tel.TracesExported).Bool("metrics_exported", tel.MetricsExported).Bool("upstream_trace_propagation", tel.PropagateUpstream).Msg("telemetry configured")

	app, err := newServer(ctx, cfg, serverOptions{
		metrics:         tel.MetricsHandler(),
		tracesExported:  tel.TracesExported,
		metricsExported: tel.MetricsExported,
		logsExported:    strings.EqualFold(strings.TrimSpace(os.Getenv("OTEL_LOGS_EXPORTER")), "otlp"),
	})
	if err != nil {
		return fmt.Errorf("server configuration failed: %w", err)
	}
	defer app.close()

	return serveAndDrain(ctx, cfg, app, opts)
}

// newHTTPServer sets the connection limits of the API listener.
//
// ReadTimeout is for requests that are answered before any handler reads their
// body (a 401, a 503, a probe): net/http holds such an answer back until the
// body is in. When a handler reads, api.LimitBodyWait moves the deadline on
// with the client's progress and keeps it away from the response. The queue
// timeout is added so that queueing does not use the client's time up.
func newHTTPServer(cfg *config.Config, handler http.Handler) *http.Server {
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: cfg.EffectiveReadHeaderTimeout(),
		ReadTimeout:       cfg.EffectiveReadHeaderTimeout() + cfg.EffectiveQueueTimeout(),
		IdleTimeout:       cfg.EffectiveIdleTimeout(),
		MaxHeaderBytes:    cfg.EffectiveMaxHeaderBytes(),
	}
}

func serveAndDrain(ctx context.Context, cfg *config.Config, app *server, opts RunOptions) error {
	addr := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	tlsConfig, err := serverTLS(cfg)
	if err != nil {
		return fmt.Errorf("TLS listener configuration failed: %w", err)
	}
	if app.warm != nil {
		// Once the port is open, health checks pass and calls arrive.
		app.warm(ctx)
	}
	ln := opts.Listener
	if ln == nil {
		ln, err = net.Listen("tcp", addr)
		if err != nil {
			return fmt.Errorf("listen %s failed: %w", addr, err)
		}
	} else {
		addr = ln.Addr().String()
	}

	requests, cancelRequests := context.WithCancel(context.Background())
	defer cancelRequests()
	srv := newHTTPServer(cfg, app.handler)
	srv.TLSConfig, srv.Addr = tlsConfig, addr
	srv.BaseContext = func(net.Listener) context.Context { return requests }
	// The connections go first. A handler answers nothing once its context is
	// cancelled, and on an open connection its caller would get an empty 200.
	// Close does not know about WebSocket connections. Their handlers end with the
	// context of the request.
	cutOff := func() {
		_ = srv.Close()
		cancelRequests()
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info().Str("addr", addr).Msg("aiplex-api starting")
		serve := func() error { return srv.Serve(ln) }
		if cfg.TLSCertFile != "" {
			serve = func() error { return srv.ServeTLS(ln, cfg.TLSCertFile, cfg.TLSKeyFile) }
		}
		if err := serve(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("server failed: %w", err)
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		if err != nil {
			return err
		}
		return nil
	case <-ctx.Done():
	}

	drainBudget := cfg.EffectiveDrainTimeout()
	if opts.DrainTimeout > 0 {
		drainBudget = opts.DrainTimeout
	}
	return drainAndShutdown(srv, app.drain, drainBudget, opts.ForceClose, cutOff)
}

// cutOffGrace is the time that calls have to book what they know after they were
// cut off. Drain time, this grace and the shutdown of the modules have to fit into
// the termination grace period of a pod.
const cutOffGrace = 5 * time.Second

func drainAndShutdown(srv *http.Server, drain *api.DrainGate, budget time.Duration, forceClose <-chan struct{}, cutOff func()) error {
	start := time.Now()
	drain.StartDraining()
	log.Info().
		Dur("drain_timeout", budget).
		Int("open_attempts", drain.InFlight()).
		Msg("draining server: /readyz now returns 503 and new metered admissions are refused")

	open, drainErr := drain.Wait(budget, forceClose)
	if drainErr != nil {
		log.Error().
			Err(drainErr).
			Int("open_attempts", open).
			Dur("drain_timeout", budget).
			Msg("drain did not complete cleanly; forcing server close")
		cutOff()
		// If the process ended now, the budget of these calls would stay held until
		// another replica finds them.
		if unfinished, err := drain.Wait(cutOffGrace, nil); err != nil {
			log.Error().Int("open_attempts", unfinished).Dur("waited", cutOffGrace).Msg("metered attempts did not end after the server was closed; their usage is not booked")
		}
		return fmt.Errorf("%w: %d metered attempt(s) still open", drainErr, open)
	}

	remaining := budget - time.Since(start)
	if remaining <= 0 {
		remaining = min(budget, 50*time.Millisecond)
	}
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), remaining)
	defer shutdownCancel()

	shutdownDone := make(chan struct{})
	var forced atomic.Bool
	if forceClose != nil {
		go func() {
			select {
			case <-forceClose:
				forced.Store(true)
				cutOff()
			case <-shutdownDone:
			}
		}()
	}

	err := srv.Shutdown(shutdownCtx)
	close(shutdownDone)

	if forced.Load() {
		rem := drain.InFlight()
		log.Error().Int("open_attempts", rem).Msg("forced server close on second signal")
		return fmt.Errorf("%w: %d metered attempt(s) still open", api.ErrDrainForced, rem)
	}
	if err != nil {
		rem := drain.InFlight()
		log.Error().
			Err(err).
			Int("open_attempts", rem).
			Dur("drain_timeout", budget).
			Msg("http shutdown did not complete cleanly; forcing server close")
		cutOff()
		return fmt.Errorf("http shutdown failed with %d metered attempt(s) still open: %w", rem, err)
	}
	log.Info().
		Int("open_attempts", drain.InFlight()).
		Dur("elapsed", time.Since(start)).
		Msg("server drained cleanly")
	return nil
}

// runsActionFromPath extracts the operator action name from a /runs/{id}/{action}
// path for idempotency caching. Returns "" if the path doesn't match.
func runsActionFromPath(r *http.Request) string {
	path := r.URL.Path
	// Last segment of /api/v1/runs/{id}/{action}
	if i := strings.LastIndexByte(path, '/'); i >= 0 {
		return path[i+1:]
	}
	return ""
}

func parseFloatEnv(name string, def float64) float64 {
	v := os.Getenv(name)
	if v == "" {
		return def
	}
	n, err := strconv.ParseFloat(v, 64)
	if err != nil || n <= 0 {
		return def
	}
	return n
}

func parseIntEnv(name string, def int) int {
	v := os.Getenv(name)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return def
	}
	return n
}

func parseDurationEnv(name string, def time.Duration) time.Duration {
	v := os.Getenv(name)
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return def
	}
	return d
}

// watchParent stops the server when the process that started it goes away.
// `aiplex dev` sets AIPLEX_EXIT_WITH_PARENT=<its pid> so a local API never
// outlives a killed `aiplex dev` (SIGKILL cannot be trapped, and macOS has no
// parent-death signal); the API is re-parented and notices within a second.
func watchParent(ctx context.Context) context.Context {
	want, err := strconv.Atoi(os.Getenv("AIPLEX_EXIT_WITH_PARENT"))
	if err != nil || want <= 1 {
		return ctx
	}
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if os.Getppid() != want {
					log.Warn().Int("parent", want).Msg("parent process exited; shutting down")
					cancel()
					return
				}
			}
		}
	}()
	return ctx
}
