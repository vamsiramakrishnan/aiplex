package devstack

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	mathrand "math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Identity of the local developer. The group is bound to the admin role by the
// role-binding file the stack writes, so the developer token is an admin token
// for this local API only.
const (
	DevSubject   = "developer"
	DevEmail     = "developer@localhost"
	DevName      = "Local developer"
	DevGroup     = "aiplex-local-admins"
	DevAudience  = "aiplex-local"
	DevPoolID    = "aiplex-local"
	DevTenant    = "development"
	DevTokenTTL  = 12 * time.Hour
	adminBinding = "local-admin"
)

// DevScopes are granted to the developer group: every model, tool and agent
// action on this local API.
var DevScopes = []string{"llm:*", "mcp:*", "a2a:*", "skill:*", "aiplex:*"}

// DefaultTagKeysAllowed is the default X-AIPlex-Tags allowlist for aiplex dev,
// covering Branchyard DAGs, skill sets, and Straitjacket runs.
const DefaultTagKeysAllowed = "by_branch,by_turn,by_harness,by_dag,by_skill_set,by_skills,sj_run"

// Options configures a local stack.
type Options struct {
	// APIBinary is the executable to run for the API server (either aiplex with
	// APIArgs: []string{"serve"} or a standalone aiplex-api binary).
	APIBinary string
	// APIArgs are optional command-line arguments passed to APIBinary (for
	// example []string{"serve"} when re-executing the unified aiplex binary).
	APIArgs []string
	// Port for the API; 0 picks a free loopback port.
	Port int
	// Dir holds generated, secret-free configuration files. Empty creates a
	// temporary directory that Stop removes.
	Dir string
	// Provider selects the upstream wired for the default surface: "mock"
	// (default), "openai", "anthropic" or "gemini".
	Provider string
	// APIKeyEnv names the environment variable holding the real provider key.
	// The value is handed to the API process through its environment only.
	APIKeyEnv string
	// Log receives the API process output. Nil discards it.
	Log io.Writer
	// Env is extra environment for the API process (KEY=VALUE).
	Env []string
	// UpstreamTimeout sets every time limit of outbound calls: connecting,
	// response headers and whole requests. Zero keeps the endpoint policy's
	// defaults.
	UpstreamTimeout time.Duration
	// ConsoleOrigins are the browser origins allowed by CORS (CONSOLE_ORIGINS),
	// set explicitly so the setup does not rely on the development wildcard.
	ConsoleOrigins []string
	// ExtraOrigins are additional loopback or HTTPS origins the outbound
	// policy approves (for test upstreams).
	ExtraOrigins []string
	// Quota turns QuotaPlex on with a generated request-count policy for the
	// seeded mock surfaces and tools, so tenant budgets that count requests
	// work locally. Mock provider only. QuotaNoTools leaves out the tool
	// bindings when the tool connection is not seeded.
	Quota        bool
	QuotaNoTools bool
	// QuotaTariff enables Quota with fixed mock USD tariffs across all seeded
	// mock model surfaces (0.001 USD/request) and tool connections (0.002 USD/call).
	QuotaTariff bool
	// QuotaUnpricedSurfaces omits the named mock surfaces or tool connections
	// from the generated tariff so tests can exercise unknown-cost budgets.
	QuotaUnpricedSurfaces []string
}

// Stack is a running local stack.
type Stack struct {
	Issuer *Issuer
	Models *MockModels
	// ModelsB is a second, independent mock provider (its replies are
	// prefixed "[b]"), so routing can fall over from one backend to another.
	ModelsB    *MockModels
	ModelsBURL string
	MCP        *MockMCP
	// KeyedMCP is a second built-in MCP server that answers only requests that
	// carry its API key (KeyedMCPHeader). The key is random per run, held here
	// and in the API process's environment under KeyedSecretRef, and nowhere
	// else: the seeded connection to it holds the reference.
	KeyedMCP    *MockMCP
	KeyedMCPURL string
	// Agent is the mock agent runtime the seeded agent connection points at. It
	// requires a random bearer token (Agent.Token), held here and in the API
	// process's environment under AgentTokenEnv and nowhere else.
	Agent    *MockAgent
	AgentURL string
	// Federation is the set of loopback identity providers the API trusts only
	// once they are configured through the identity APIs. It is set for every
	// started stack.
	Federation *Federation
	APIURL     string
	ModelsURL  string
	MCPURL     string
	IssuerURL  string
	Dir        string
	Token      string

	opts      Options
	ownDir    bool
	servers   []*http.Server
	cmd       *exec.Cmd
	exited    chan struct{}
	exitErr   error
	exitMu    sync.Mutex
	providerE string // env var the API reads the provider secret from
	env       []string
}

// Listen starts an HTTP server on a free loopback port and returns its URL.
func Listen(h http.Handler) (*http.Server, string, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, "", err
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(l) }()
	return srv, "http://" + l.Addr().String(), nil
}

// FreePort returns a loopback port that nobody listens on. The caller opens it a
// little later, so it lies below the ports that the system gives to outgoing
// connections: one of those could take it in the meantime.
func FreePort() (port int, err error) {
	for range 50 {
		port = 20000 + mathrand.IntN(12000)
		var l net.Listener
		if l, err = net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port)); err == nil {
			return port, l.Close()
		}
	}
	return 0, err
}

// ProviderOrigin is the HTTPS origin of a real provider.
func ProviderOrigin(provider string) (string, error) {
	switch provider {
	case "openai":
		return "https://api.openai.com", nil
	case "anthropic":
		return "https://api.anthropic.com", nil
	case "gemini":
		return "https://generativelanguage.googleapis.com", nil
	}
	return "", fmt.Errorf("unknown provider %q (use mock, openai, anthropic or gemini)", provider)
}

// Start boots the mock upstreams and token issuer, writes configuration and
// starts the API process. It does not seed resources; see Seed.
func Start(ctx context.Context, opts Options) (*Stack, error) {
	if opts.Provider == "" {
		opts.Provider = "mock"
	}
	if opts.QuotaTariff {
		opts.Quota = true
	}
	if opts.Quota && opts.Provider != "mock" {
		return nil, fmt.Errorf("local quota profiles require --provider mock; configure a real provider in aiplex-api with AIPLEX_QUOTA_FILE (see docs/budgets.md)")
	}
	if opts.Provider != "mock" {
		if _, err := ProviderOrigin(opts.Provider); err != nil {
			return nil, err
		}
		if opts.APIKeyEnv == "" {
			return nil, fmt.Errorf("--provider %s needs --api-key-env NAME (the environment variable that holds your %s API key)", opts.Provider, opts.Provider)
		}
		if os.Getenv(opts.APIKeyEnv) == "" {
			return nil, fmt.Errorf("environment variable %s is empty or unset; export your %s API key in it first", opts.APIKeyEnv, opts.Provider)
		}
	}
	if opts.APIBinary == "" {
		return nil, fmt.Errorf("API binary not set")
	}
	keyedKey, err := randomKey()
	if err != nil {
		return nil, err
	}
	agentKey, err := randomKey()
	if err != nil {
		return nil, err
	}
	s := &Stack{opts: opts, Models: &MockModels{}, ModelsB: &MockModels{Name: "b"}, MCP: &MockMCP{}, KeyedMCP: &MockMCP{APIKeyHeader: KeyedMCPHeader, APIKeyValue: keyedKey}, Agent: &MockAgent{Token: agentKey}, exited: make(chan struct{})}
	ok := false
	defer func() {
		if !ok {
			s.Stop()
		}
	}()
	if opts.Dir == "" {
		if s.Dir, err = os.MkdirTemp("", "aiplex-dev-"); err != nil {
			return nil, err
		}
		s.ownDir = true
	} else {
		s.Dir = opts.Dir
		if err = os.MkdirAll(s.Dir, 0o700); err != nil {
			return nil, err
		}
	}
	// Claim the API port before the stack opens its own listeners on random
	// ports, so none of them can be given the port the API is about to use.
	// The claim is released just before the API process binds it.
	port := opts.Port
	if port == 0 {
		if port, err = FreePort(); err != nil {
			return nil, err
		}
	}
	claim, err := claimPort(port)
	if err != nil {
		return nil, err
	}
	defer func() { _ = claim.Close() }()
	if s.Issuer, err = NewIssuer("", DevAudience); err != nil {
		return nil, err
	}
	for _, srv := range []struct {
		h   http.Handler
		dst *string
	}{{s.issuerHandler(), &s.IssuerURL}, {s.Models, &s.ModelsURL}, {s.ModelsB, &s.ModelsBURL}, {s.MCP, &s.MCPURL}, {s.KeyedMCP, &s.KeyedMCPURL}, {s.Agent, &s.AgentURL}} {
		server, url, e := Listen(srv.h)
		if e != nil {
			return nil, e
		}
		s.servers = append(s.servers, server)
		*srv.dst = url
	}
	s.Issuer.SetIssuer(s.IssuerURL)
	if err = s.startFederation(); err != nil {
		return nil, err
	}

	s.APIURL = "http://127.0.0.1:" + strconv.Itoa(port)

	connectionsFile, err := s.writeConnections()
	if err != nil {
		return nil, err
	}
	bindingsFile := filepath.Join(s.Dir, "role-bindings.json")
	bindings := map[string]any{"role_bindings": []map[string]any{{
		"id": adminBinding, "group": DevGroup, "role": "admin", "provider": s.IssuerURL, "pool_id": DevPoolID,
		"scopes": DevScopes, "description": "Local developer (aiplex dev)",
	}, {
		"id": "local-deployer", "group": DevDeployerGroup, "role": "deployer", "provider": s.IssuerURL, "pool_id": DevPoolID,
		"scopes": DevScopes, "description": "Local deployer (aiplex dev token --role deployer)",
	}}}
	if err = writeJSONFile(bindingsFile, bindings); err != nil {
		return nil, err
	}

	env := filterEnv(os.Environ())
	env = append(env,
		"AIPLEX_DEV_MODE=true",
		"HOST=127.0.0.1",
		"PORT="+strconv.Itoa(port),
		"JWT_ISSUER="+s.IssuerURL,
		"JWT_AUDIENCE="+DevAudience,
		"JWT_JWKS_URL="+s.Issuer.JWKSURL(),
		"WORKFORCE_POOL_ID="+DevPoolID,
		"IDENTITY_WORKFORCE=true",
		"AIPLEX_ROLE_BINDINGS_FILE="+bindingsFile,
		"AIPLEX_CONNECTIONS_FILE="+connectionsFile,
		"AIPLEX_PUBLIC_URL="+s.APIURL,
		"AIPLEX_TENANT_ID="+DevTenant,
		"LOG_LEVEL=info",
		// Live authentication with identity providers and agent bindings that
		// are configured through the API. Nothing is trusted until then, and the
		// built-in developer and role bindings above are unchanged.
		"AIPLEX_USER_FEDERATION=enabled",
		"AIPLEX_AGENT_FEDERATION=enabled",
		// The keyed tool connection's credential, under its secret reference.
		keyedSecretEnv()+"="+s.KeyedMCP.APIKeyValue,
		// The mock agent's bearer token, read through the bearer-env identity
		// profile in the connections file (which holds this name, not a value).
		AgentTokenEnv+"="+s.Agent.Token,
	)
	if _, set := os.LookupEnv("AIPLEX_TAG_KEYS_ALLOWED"); !set {
		// Default correlation tags for Branchyard DAGs, skill sets, and Straitjacket runs.
		env = append(env, "AIPLEX_TAG_KEYS_ALLOWED="+DefaultTagKeysAllowed)
	}
	if s.providerE != "" {
		// Hand the key to the API process only, under the development secret
		// name its secret reference resolves from. Never written to disk.
		env = append(env, s.providerE+"="+os.Getenv(opts.APIKeyEnv))
	}
	if opts.Provider == "mock" {
		// The extra mock surfaces need a credential reference; the mock accepts
		// any value, so this is a placeholder and not a secret.
		env = append(env, "AIPLEX_TOOL_SECRET_"+strings.ToUpper(strings.ReplaceAll(MockSecretRef, "-", "_"))+"=mock-credential-not-a-secret")
	}
	if len(opts.ConsoleOrigins) > 0 {
		env = append(env, "CONSOLE_ORIGINS="+strings.Join(opts.ConsoleOrigins, ","))
	}
	if opts.Quota {
		quotaPath, qerr := writeQuotaFile(s.Dir, DevTenant, opts.QuotaNoTools, opts.QuotaTariff, opts.QuotaUnpricedSurfaces...)
		if qerr != nil {
			return nil, qerr
		}
		env = append(env, "AIPLEX_MODULES="+QuotaModules, "AIPLEX_QUOTA_FILE="+quotaPath)
	}
	env = mergeEnv(env, opts.Env)
	s.env = env
	// Release the claim: the API process binds the port next.
	_ = claim.Close()
	if err = s.launch(); err != nil {
		return nil, err
	}
	if err = s.WaitReady(ctx, 60*time.Second); err != nil {
		return nil, err
	}
	if s.Token, err = s.MintDeveloperToken(); err != nil {
		return nil, err
	}
	ok = true
	return s, nil
}

func (s *Stack) launch() error {
	// Resolve the executable before switching the child into its generated
	// configuration directory. Keep that absolute path for later restarts.
	binary, err := exec.LookPath(s.opts.APIBinary)
	if err != nil {
		return fmt.Errorf("find API binary %q: %w", s.opts.APIBinary, err)
	}
	binary, err = filepath.Abs(binary)
	if err != nil {
		return fmt.Errorf("resolve API binary %q: %w", s.opts.APIBinary, err)
	}
	s.opts.APIBinary = binary
	s.cmd = exec.Command(binary, s.opts.APIArgs...)
	// The API exits when this process does, even if this process is killed
	// with SIGKILL (see watchParent in internal/apiserver).
	s.cmd.Env = append(append([]string{}, s.env...), "AIPLEX_EXIT_WITH_PARENT="+strconv.Itoa(os.Getpid()))
	s.cmd.Dir = s.Dir
	out := s.opts.Log
	if out == nil {
		out = io.Discard
	}
	s.cmd.Stdout, s.cmd.Stderr = out, out
	if err := s.cmd.Start(); err != nil {
		return fmt.Errorf("start %s: %w", s.opts.APIBinary, err)
	}
	exited := make(chan struct{})
	s.exited = exited
	cmd := s.cmd
	go func() {
		e := cmd.Wait()
		s.exitMu.Lock()
		s.exitErr = e
		s.exitMu.Unlock()
		close(exited)
	}()
	return nil
}

// Restart stops the API process and starts it again with the same
// configuration (same port, issuer and upstreams). In-memory state is lost.
func (s *Stack) Restart(ctx context.Context) error {
	s.StopAPI()
	if err := s.launch(); err != nil {
		return err
	}
	return s.WaitReady(ctx, 60*time.Second)
}

// Environment returns the environment of the API process. With another PORT it
// configures a second replica of the same installation.
func (s *Stack) Environment() []string { return slices.Clone(s.env) }

// claimPort listens on the API port so that nothing else in this process takes
// it while the stack starts. Close the listener before the API binds the port.
func claimPort(port int) (net.Listener, error) {
	l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return nil, fmt.Errorf("port %d on 127.0.0.1 is already in use; stop what is using it or pass --port", port)
	}
	return l, nil
}

// filterEnv drops variables that would change what the local API connects to
// (for example a cloud project that switches the store to Firestore).
func filterEnv(in []string) []string {
	drop := map[string]bool{"GCP_PROJECT": true, "GCP_PROJECT_ID": true, "FIRESTORE_PROJECT_ID": true, "FIRESTORE_DATABASE": true, "HYDRA_ADMIN_URL": true, "AIPLEX_TENANT_ID": true, "AIPLEX_ROLE_BINDINGS_FILE": true, "AIPLEX_CONNECTIONS_FILE": true, "JWT_ISSUER": true, "JWT_AUDIENCE": true, "JWT_JWKS_URL": true, "FIRESTORE_EMULATOR_HOST": true, "KUBERNETES_SERVICE_HOST": true, "AIPLEX_IDENTITY_PROVIDERS_FILE": true, "AIPLEX_QUOTA_FILE": true, "AIPLEX_USER_FEDERATION": true, "AIPLEX_AGENT_FEDERATION": true, "AIPLEX_AGENT_FEDERATION_AUDIENCE": true, "AIPLEX_MODULE_MANIFEST": true, "TLS_CERT_FILE": true, "TLS_KEY_FILE": true, "CLIENT_CA_FILE": true, "CONSOLE_ORIGINS": true, "AIPLEX_MODULES": true, "AIPLEX_EXIT_WITH_PARENT": true}
	// Development is unauthenticated on loopback. Never inherit a production
	// SQL connection; explicit --persist settings are merged afterwards.
	for _, name := range []string{"AIPLEX_STORAGE_BACKEND", "AIPLEX_DATABASE_URL", "AIPLEX_SQLITE_PATH"} {
		drop[name] = true
	}
	// aiplex dev is unauthenticated on loopback and must not forward operator
	// actions to an ambient Tape. Options.Env is merged afterwards, so an
	// explicit harness setting still wins.
	for _, name := range []string{"TAPE_URL", "AIPLEX_RETENTION_ENABLED"} {
		drop[name] = true
	}
	out := make([]string, 0, len(in))
	for _, kv := range in {
		name, _, _ := strings.Cut(kv, "=")
		if drop[name] {
			continue
		}
		out = append(out, kv)
	}
	return out
}

func writeJSONFile(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

// KeyedMCPHeader is the header the keyed MCP server reads its API key from.
const KeyedMCPHeader = "X-Api-Key"

// KeyedSecretRef is the secret reference of the keyed tool connection; in
// development mode it resolves from AIPLEX_TOOL_SECRET_DEV_TOOL_KEY.
const KeyedSecretRef = "dev-tool-key"

func keyedSecretEnv() string {
	return "AIPLEX_TOOL_SECRET_" + strings.ToUpper(strings.ReplaceAll(KeyedSecretRef, "-", "_"))
}

// randomKey returns a fresh throwaway API key for the keyed MCP server.
func randomKey() (string, error) {
	b := make([]byte, 18)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "dev-" + hex.EncodeToString(b), nil
}

// ProviderSecretRef is the secret reference the stack's real-provider surface
// uses; in development mode it resolves from AIPLEX_TOOL_SECRET_<REF>.
const ProviderSecretRef = "dev-provider-key"

func (s *Stack) writeConnections() (string, error) {
	origins := []string{s.ModelsURL, s.ModelsBURL, s.MCPURL, s.KeyedMCPURL, s.AgentURL, s.IssuerURL}
	origins = append(origins, s.opts.ExtraOrigins...)
	if s.opts.Provider != "mock" {
		origin, _ := ProviderOrigin(s.opts.Provider)
		origins = append(origins, origin)
		s.providerE = "AIPLEX_TOOL_SECRET_" + strings.ToUpper(strings.ReplaceAll(ProviderSecretRef, "-", "_"))
	}
	network := map[string]any{"allowed_origins": origins, "allow_loopback": true}
	if s.opts.UpstreamTimeout > 0 {
		network["timeout"] = int64(s.opts.UpstreamTimeout)
	}
	path := filepath.Join(s.Dir, "connections.json")
	identities := []any{map[string]any{
		"id": AgentIdentityRef, "tenant_id": DevTenant, "type": "bearer-env", "token_env": AgentTokenEnv,
		"allowed_origins": []string{s.AgentURL},
	}}
	return path, writeJSONFile(path, map[string]any{"network": network, "identities": identities})
}

// MintDeveloperToken returns an admin token for the local developer.
func (s *Stack) MintDeveloperToken() (string, error) {
	return s.Issuer.Mint(map[string]any{"sub": DevSubject, "email": DevEmail, "name": DevName, "groups": []string{DevGroup}}, DevTokenTTL)
}

// WaitReady polls /readyz until it answers 200 or the API process exits.
func (s *Stack) WaitReady(ctx context.Context, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	client := &http.Client{Timeout: 2 * time.Second}
	for {
		select {
		case <-s.exited:
			return fmt.Errorf("aiplex-api exited during startup (%v); see its log for the reason", s.ExitErr())
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		resp, err := client.Get(s.APIURL + "/readyz")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("aiplex-api did not become ready at %s within %s", s.APIURL, timeout)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// Exited is closed when the API process exits.
func (s *Stack) Exited() <-chan struct{} { return s.exited }

// ExitErr is the API process exit error, once it has exited.
func (s *Stack) ExitErr() error {
	s.exitMu.Lock()
	defer s.exitMu.Unlock()
	return s.exitErr
}

// StopAPI stops only the API process (SIGTERM, then SIGKILL after 10s).
func (s *Stack) StopAPI() {
	if s.cmd == nil || s.cmd.Process == nil {
		return
	}
	select {
	case <-s.exited:
		return
	default:
	}
	_ = s.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-s.exited:
	case <-time.After(10 * time.Second):
		_ = s.cmd.Process.Kill()
		<-s.exited
	}
}

// Stop stops the API process and the local servers and removes generated
// files the stack created.
func (s *Stack) Stop() {
	s.StopAPI()
	for _, srv := range s.servers {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = srv.Shutdown(ctx)
		cancel()
	}
	if s.ownDir && s.Dir != "" {
		_ = os.RemoveAll(s.Dir)
	}
}

// ErrNotReady is returned by helpers that need a running API.
var ErrNotReady = errors.New("local API is not running")

// mergeEnv returns base with extra applied: a variable in extra replaces every
// earlier entry of the same name, so the result has one entry per name for
// everything extra sets (the options' environment replaces the stack's
// defaults, for example AIPLEX_USER_FEDERATION=disabled).
func mergeEnv(base, extra []string) []string {
	set := map[string]bool{}
	for _, kv := range extra {
		name, _, _ := strings.Cut(kv, "=")
		set[name] = true
	}
	out := make([]string, 0, len(base)+len(extra))
	for _, kv := range base {
		if name, _, _ := strings.Cut(kv, "="); !set[name] {
			out = append(out, kv)
		}
	}
	return append(out, extra...)
}
