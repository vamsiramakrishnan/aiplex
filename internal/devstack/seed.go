package devstack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// Names of the resources Seed creates.
const (
	SeedAccessPoint = "local"
	SeedSurface     = "local-models"
	// SeedSurfaceB is the chat surface on the second mock provider (Mock B),
	// seeded alongside SeedSurface so MockModelHA provides out-of-the-box
	// failover and circuit-breaker routing across two independent providers.
	SeedSurfaceB   = "local-models-b"
	SeedConnection = "local-tools"
	// SeedKeyedConnection is the tool connection to the keyed MCP server: its
	// upstream refuses requests without an API key, and the connection holds
	// the key only as the secret reference KeyedSecretRef. It is not on access
	// point "local"; add it with: aiplex access-points create team --tool local-tools-keyed
	SeedKeyedConnection = "local-tools-keyed"
	MockModel           = "mock-gpt"
	// MockModelHA is the seeded failover model alias routing across
	// SeedSurface and SeedSurfaceB in priority order with circuit breaking.
	MockModelHA = "mock-gpt-ha"
	// MockSecretRef is the secret reference the extra mock surfaces use. Their
	// providers require a credential scheme, so the stack gives the API process
	// a throwaway value under this reference (the mock ignores it).
	MockSecretRef = "dev-mock-key"
	// SeedTenant is the home tenant directory record seeded in local development.
	SeedTenant = DevTenant
	// SeedSkill is the starter shared skill seeded for discovery, trust, and SEP-2640 inspection.
	SeedSkill = "dev-repo-audit"
	// SeedSharedAgent is the starter shared assistant seeded on the local access point.
	SeedSharedAgent = "dev-local-assistant"
	// SeedAccessPolicy is the starter audit-mode access policy for destructive MCP tools.
	SeedAccessPolicy = "dev-audit-destructive-tools"
	// SeedBudget is the starter team budget seeded when quota mode is enabled.
	SeedBudget = "dev-team-daily"
	// SeedClientRegistration is the starter ClientPlex registration seeded on local.
	SeedClientRegistration = "dev-cli"
	// SeedMemoryNamespace is the starter governed MemPlex namespace seeded on local.
	SeedMemoryNamespace = "dev-team-notes"
)

// MockSurface is one built-in mock model surface: a wire the local demo
// serves besides OpenAI Chat Completions.
type MockSurface struct {
	Surface  string // surface id
	Model    string // mock model name (also the native model)
	Provider string // modelapi provider whose catalog the surface uses
	Wire     string // protocol name, e.g. anthropic-messages
}

// MockSurfaces are seeded next to the chat surface when the provider is
// "mock". Each goes through the normal surface, access-point and gateway path.
var MockSurfaces = []MockSurface{
	{"local-messages", "mock-claude", "anthropic", "anthropic-messages"},
	{"local-responses", "mock-responses", "openai", "openai-responses"},
	{"local-gemini", "mock-gemini", "gemini", "google-genai"},
}

// SeededModel is one model exposed through the access point.
type SeededModel struct {
	Name     string
	Surface  string
	Protocol string
	Price    string
}

// Seeded describes what Seed created.
type Seeded struct {
	AccessPoint string
	Surface     string
	Provider    string
	Model       string
	Protocol    string // wire the model is served on: openai-chat, anthropic-messages or google-genai
	Price       string // empty when no price was seeded
	// Models lists every model on the access point, the primary one first.
	Models     []SeededModel
	Connection string // empty when no tool connection was seeded
	// KeyedConnection is the tool connection that authenticates to its upstream
	// with an API key held as a secret reference; empty when no tools were seeded.
	KeyedConnection string
	// AgentConnection is the agent connection to the mock agent runtime.
	AgentConnection string
	Tools           []string
	// Tenant is the seeded home tenant directory record id.
	Tenant string
	// Skill is the seeded starter shared skill id.
	Skill string
	// SharedAgent is the seeded starter shared agent id.
	SharedAgent string
	// AccessPolicy is the seeded mode: "audit" starter access policy id.
	AccessPolicy string
	// Budget is the seeded starter budget id when quota mode is enabled.
	Budget string
	// ClientRegistration is the seeded starter ClientPlex registration id.
	ClientRegistration string
	// MemoryNamespace is the seeded starter MemPlex namespace id.
	MemoryNamespace string
}

// DefaultModel is the model wired for each provider unless overridden.
func DefaultModel(provider string) string {
	switch provider {
	case "openai":
		return "gpt-4o-mini"
	case "anthropic":
		return "claude-haiku-4-5"
	case "gemini":
		return "gemini-3.1-flash-lite"
	}
	return MockModel
}

// ClaudeCodeBetas are the anthropic-beta values Claude Code 2.1.322 sent on
// /v1/messages when observed on 2026-11-10 (capture of a headless turn), plus
// the long-standing ones it has used before. The gateway refuses a beta the
// surface does not list, so a development surface lists them or the real
// client's first request fails with 400. A beta a later Claude Code adds has to
// be added to the surface's provider.anthropic_betas.
func ClaudeCodeBetas() []string {
	return []string{
		"claude-code-20250219", "interleaved-thinking-2025-05-14", "fine-grained-tool-streaming-2025-05-14",
		"token-efficient-tools-2025-02-19", "context-management-2025-06-27", "advanced-tool-use-2025-11-20",
		"effort-2025-11-24", "per-turn-control-2026-07-01", "mid-conversation-tool-changes-2026-07-01",
		"thinking-token-count-2026-05-13",
	}
}

// SurfaceSpec builds the model-surface spec for a provider. origin is the
// upstream (the mock URL for "mock").
func SurfaceSpec(id, provider, origin, model string) (map[string]any, string, error) {
	return surfaceSpec(id, provider, origin, model, false)
}

// MockSurfaceSpec builds the surface of a MockSurfaces entry: the named
// provider's native operations against the local mock origin, authenticated
// with the throwaway mock credential.
func MockSurfaceSpec(m MockSurface, origin string) (map[string]any, error) {
	spec, _, err := surfaceSpec(m.Surface, m.Provider, origin, m.Model, true)
	return spec, err
}

func surfaceSpec(id, provider, origin, model string, mock bool) (map[string]any, string, error) {
	var (
		providerBlock map[string]any
		protocol      string
		opIDs         []string
		auth          map[string]any
		providerID    string
	)
	switch provider {
	case "mock":
		providerID, protocol, opIDs = modelapi.ProviderOpenAICompatible, modelapi.ProtocolOpenAIChat, []string{"compat.chat-completions"}
		providerBlock = map[string]any{"id": providerID, "usage_semantics": modelapi.UsageSemanticsOpenAI, "stream_usage": "inject"}
		auth = map[string]any{"type": "none"}
	case "openai":
		providerID, protocol, opIDs = modelapi.ProviderOpenAI, modelapi.ProtocolOpenAIChat, []string{"openai.v1.chat-completions"}
		providerBlock = map[string]any{"id": providerID, "stream_usage": "inject"}
		if mock {
			protocol, opIDs = modelapi.ProtocolOpenAIResponses, []string{"openai.v1.responses"}
			providerBlock = map[string]any{"id": providerID}
		}
		auth = map[string]any{"type": "bearer", "secret_ref": ProviderSecretRef}
	case "anthropic":
		providerID, protocol, opIDs = modelapi.ProviderAnthropic, modelapi.ProtocolAnthropicMessages, []string{"anthropic.messages", "anthropic.messages-count-tokens"}
		providerBlock = map[string]any{"id": providerID, "anthropic_version": "2023-06-01", "anthropic_betas": ClaudeCodeBetas()}
		auth = map[string]any{"type": "api_key", "in": "header", "name": "x-api-key", "secret_ref": ProviderSecretRef}
	case "gemini":
		providerID, protocol, opIDs = modelapi.ProviderGeminiDeveloper, modelapi.ProtocolGoogleGenAI, []string{"gemini.models.generateContent", "gemini.models.streamGenerateContent", "gemini.models.countTokens"}
		providerBlock = map[string]any{"id": providerID}
		auth = map[string]any{"type": "api_key", "in": "header", "name": "x-goog-api-key", "secret_ref": ProviderSecretRef}
	default:
		return nil, "", fmt.Errorf("unknown provider %q", provider)
	}
	ops, err := modelapi.SelectProviderOperations(providerID, opIDs...)
	if err != nil {
		return nil, "", err
	}
	if mock {
		auth["secret_ref"] = MockSecretRef
	}
	return map[string]any{
		"surface": map[string]any{"id": id, "protocol": protocol, "origin": origin, "models": []string{model}, "operations": ops, "provider": providerBlock},
		"auth":    auth,
	}, protocol, nil
}

// ToolConnectionSpec builds a stateless MCP tool connection to endpoint.
func ToolConnectionSpec(id, endpoint string, tools []string, auth map[string]any, policy map[string]any) map[string]any {
	if auth == nil {
		auth = map[string]any{"type": "none"}
	}
	spec := map[string]any{
		"id": id, "resource_url": endpoint,
		"execution": map[string]any{"id": id, "endpoint": endpoint, "credential_mode": "connection-auth", "allowed_tools": tools, "protocol_version": "2025-06-18", "mode": "stateless-json"},
		"auth":      auth,
	}
	if policy != nil {
		spec["tools"] = policy
	}
	return spec
}

// MockPrice is a placeholder price for the mock model so cost estimation is
// visible locally. The rates are illustrative, not any provider's prices.
func MockPrice(model string) map[string]any {
	return map[string]any{
		"id": model, "model_id": model, "currency": "USD", "scale": 6,
		"meters": map[string]any{
			"input_tokens":  map[string]any{"numerator": 15, "denominator": 100},
			"output_tokens": map[string]any{"numerator": 60, "denominator": 100},
		},
	}
}

// API is a minimal authenticated client for the AIPlex HTTP API.
type API struct {
	URL   string
	Token string
	HTTP  *http.Client
}

// APIError is a non-2xx answer.
type APIError struct {
	Status int
	Body   string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("HTTP %d: %s", e.Status, strings.TrimSpace(e.Body))
}

// Do sends a JSON request and decodes a JSON response into out (when non-nil).
func (a API) Do(ctx context.Context, method, path string, headers map[string]string, body, out any) error {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.URL+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if a.Token != "" {
		req.Header.Set("Authorization", "Bearer "+a.Token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := a.HTTP
	if client == nil {
		// The request carries the developer token: never follow a redirect.
		client = aiplex.NewNoRedirectHTTPClient(30 * time.Second)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode/100 != 2 {
		return &APIError{Status: resp.StatusCode, Body: string(raw)}
	}
	if out != nil && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

// Create PUTs a new resource (If-Match: 0).
func (a API) Create(ctx context.Context, path string, spec any) error {
	return a.Do(ctx, http.MethodPut, path, map[string]string{"If-Match": "0"}, spec, nil)
}

// Upsert creates a seed resource or refreshes only its launcher-owned loopback
// endpoints. Existing policies, credentials, routing, model lists and prices
// survive a persistent restart. Only the built-in IDs below own endpoint fields;
// a resource with another ID is left unchanged.
func (a API) Upsert(ctx context.Context, path string, spec any) error {
	err := a.Create(ctx, path, spec)
	if err == nil {
		return nil
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || (apiErr.Status != http.StatusConflict && apiErr.Status != http.StatusPreconditionFailed) {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL+path, nil)
	if err != nil {
		return err
	}
	if a.Token != "" {
		req.Header.Set("Authorization", "Bearer "+a.Token)
	}
	client := a.HTTP
	if client == nil {
		client = aiplex.NewNoRedirectHTTPClient(30 * time.Second)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if err != nil || len(raw) > 1<<20 {
		return fmt.Errorf("read existing seed %s: bounded resource response required", path)
	}
	if resp.StatusCode/100 != 2 {
		return &APIError{Status: resp.StatusCode, Body: string(raw)}
	}
	var record struct {
		Spec json.RawMessage `json:"spec"`
	}
	if err := json.Unmarshal(raw, &record); err != nil || len(record.Spec) == 0 {
		return fmt.Errorf("read existing seed %s: resource specification missing or invalid", path)
	}
	updated, changed, err := refreshSeedEndpoints(path, record.Spec, spec)
	if err != nil || !changed {
		return err
	}
	etag := strings.TrimSpace(resp.Header.Get("ETag"))
	if etag == "" {
		return fmt.Errorf("refresh existing seed %s: revision missing; no changes written", path)
	}
	return a.Do(ctx, http.MethodPut, path, map[string]string{"If-Match": etag}, updated, nil)
}

// PostSeed creates a POST-only resource (such as shared skills or shared agents).
// When upsert is true, HTTP 409 is treated as already seeded after verifying GET
// succeeds so operator edits, versions, and shares survive restarts intact.
func (a API) PostSeed(ctx context.Context, createPath, checkPath string, spec any, upsert bool) error {
	err := a.Do(ctx, http.MethodPost, createPath, nil, spec, nil)
	if err == nil {
		return nil
	}
	if !upsert {
		return err
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict {
		return err
	}
	return a.Do(ctx, http.MethodGet, checkPath, nil, nil, nil)
}

// PutNewClient creates a ClientPlex registration without an If-Match header
// (matching clientRevision semantics where empty If-Match expects revision 0).
// When upsert is true, HTTP 409 preserves any existing registration untouched.
func (a API) PutNewClient(ctx context.Context, id string, spec any, upsert bool) error {
	path := "/api/v1/clients/registrations/" + id
	err := a.Do(ctx, http.MethodPut, path, nil, spec, nil)
	if err == nil {
		return nil
	}
	if !upsert {
		return err
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict {
		return err
	}
	return a.Do(ctx, http.MethodGet, path, nil, nil, nil)
}

// PersistedStatePath is where aiplex dev --persist keeps its SQLite state.
const PersistedStatePath = "~/.aiplex/dev/aiplex.db"

// refreshSeedEndpoints is an explicit field ownership rule, not a default-spec
// merge. Custom names and records with no ephemeral endpoint are read-only.
func refreshSeedEndpoints(path string, raw json.RawMessage, defaults any) (any, bool, error) {
	var fields [][]string
	modelSurface, agent := false, false
	switch path {
	case "/api/v1/llm/surfaces/" + SeedSurface, "/api/v1/llm/surfaces/" + SeedSurfaceB,
		"/api/v1/llm/surfaces/local-messages", "/api/v1/llm/surfaces/local-responses", "/api/v1/llm/surfaces/local-gemini":
		fields, modelSurface = [][]string{{"surface", "origin"}}, true
	case "/api/v1/mcp/connections/" + SeedConnection, "/api/v1/mcp/connections/" + SeedKeyedConnection:
		fields = [][]string{{"resource_url"}, {"execution", "endpoint"}}
	case "/api/v1/a2a/connections/" + SeedAgentConnection:
		fields, agent = [][]string{{"endpoint"}}, true
	default:
		return nil, false, nil
	}
	decode := func(data []byte) (map[string]any, error) {
		var object map[string]any
		d := json.NewDecoder(bytes.NewReader(data))
		d.UseNumber() // Preserve exact stored integers and future numeric fields.
		err := d.Decode(&object)
		if err == nil && object == nil {
			err = fmt.Errorf("expected a JSON object")
		}
		return object, err
	}
	current, err := decode(raw)
	if err != nil {
		return nil, false, fmt.Errorf("read existing seed %s: invalid specification", path)
	}
	desiredJSON, err := json.Marshal(defaults)
	if err != nil {
		return nil, false, err
	}
	desired, err := decode(desiredJSON)
	if err != nil {
		return nil, false, err
	}
	// Only structural identifiers are compared and printed (protocol, provider
	// id, model names, agent provider); endpoint values are never included.
	incompatible := func(field, stored, selected string) (any, bool, error) {
		return nil, false, fmt.Errorf("seed %s is incompatible with the selected flags: stored %s=%s, selected=%s. Local state is in %s. Restart with the previous flags to copy or edit the resource, or start without --persist. See docs/local-development.md#persistent-restarts. No changes written to this resource", path, field, stored, selected, PersistedStatePath)
	}
	show := func(v any) string {
		switch t := v.(type) {
		case string:
			return t
		case nil:
			return "missing"
		case []any:
			names := make([]string, 0, len(t))
			for _, item := range t {
				if name, ok := item.(string); ok {
					names = append(names, name)
				}
			}
			return "[" + strings.Join(names, " ") + "]"
		}
		return "unreadable"
	}
	if modelSurface {
		for _, keys := range [][]string{{"surface", "protocol"}, {"surface", "provider", "id"}} {
			haveV, wantV := seedField(current, keys), seedField(desired, keys)
			have, hok := haveV.(string)
			want, wok := wantV.(string)
			if !hok || !wok || have != want {
				return incompatible(strings.Join(keys, "."), show(haveV), show(wantV))
			}
		}
		modelsKey := []string{"surface", "models"}
		haveV, wantV := seedField(current, modelsKey), seedField(desired, modelsKey)
		have, hok := haveV.([]any)
		want, wok := wantV.([]any)
		if !hok || !wok {
			return incompatible("surface.models", show(haveV), show(wantV))
		}
		for _, model := range want {
			modelName, ok := model.(string)
			if !ok || modelName == "" {
				return incompatible("surface.models", show(haveV), show(wantV))
			}
			found := false
			for _, candidate := range have {
				if name, ok := candidate.(string); ok && name == modelName {
					found = true
					break
				}
			}
			if !found {
				return incompatible("surface.models", show(haveV), modelName)
			}
		}
	}
	if agent {
		haveV, wantV := seedField(current, []string{"provider"}), seedField(desired, []string{"provider"})
		have, hok := haveV.(string)
		want, wok := wantV.(string)
		if !hok || !wok || have != want {
			return incompatible("provider", show(haveV), show(wantV))
		}
	}
	changed := false
	for _, keys := range fields {
		want, ok := seedField(desired, keys).(string)
		field := strings.Join(keys, ".")
		if !ok {
			return incompatible(field, "n/a", "unreadable")
		}
		u, err := url.Parse(want)
		if err != nil || u.Host == "" {
			return incompatible(field, "n/a", "invalid endpoint")
		}
		ip, ipErr := netip.ParseAddr(u.Hostname())
		if ipErr != nil || !ip.IsLoopback() || u.Scheme != "http" {
			// Real provider origins are not ephemeral launcher endpoints.
			continue
		}
		have, ok := seedField(current, keys).(string)
		if !ok {
			return incompatible(field, "unreadable", "endpoint")
		}
		if have != want {
			owner := current
			for _, key := range keys[:len(keys)-1] {
				owner = owner[key].(map[string]any) // seedField verified the path above.
			}
			owner[keys[len(keys)-1]] = want
			changed = true
		}
	}
	return current, changed, nil
}

func seedField(object map[string]any, keys []string) any {
	var value any = object
	for _, key := range keys {
		parent, ok := value.(map[string]any)
		if !ok {
			return nil
		}
		value = parent[key]
	}
	return value
}

// SeedOptions selects what Seed creates.
type SeedOptions struct {
	Provider string // mock (default), openai, anthropic, gemini
	Model    string // default DefaultModel(Provider)
	NoTools  bool
	// Upsert refreshes only launcher-owned endpoint fields via ETag when
	// restarting against SQLite, preserving every other persisted setting.
	Upsert bool
}

// Seed creates, through the normal resource APIs, the Full-Plex local
// development environment: home tenant, model surfaces and failover route,
// mock tools, native agent connection attached to local, shared skill and
// agent, audit access policy, ClientPlex registration, and starter budget
// (when quota mode is enabled).
func (s *Stack) Seed(ctx context.Context, o SeedOptions) (*Seeded, error) {
	if o.Provider == "" {
		o.Provider = s.opts.Provider
	}
	if o.Provider == "" {
		o.Provider = "mock"
	}
	if o.Model == "" {
		o.Model = DefaultModel(o.Provider)
	}
	api := API{URL: s.APIURL, Token: s.Token}
	put := api.Create
	if o.Upsert {
		put = api.Upsert
	}
	if err := put(ctx, "/api/v1/tenants/"+SeedTenant, tenantSeedSpec()); err != nil {
		return nil, fmt.Errorf("create tenant %s: %w", SeedTenant, err)
	}
	origin := s.ModelsURL
	if o.Provider != "mock" {
		origin, _ = ProviderOrigin(o.Provider)
	}
	surface, protocol, err := SurfaceSpec(SeedSurface, o.Provider, origin, o.Model)
	if err != nil {
		return nil, err
	}
	out := &Seeded{AccessPoint: SeedAccessPoint, Surface: SeedSurface, Provider: o.Provider, Model: o.Model, Protocol: protocol, Tenant: SeedTenant}
	if err = put(ctx, "/api/v1/llm/surfaces/"+SeedSurface, surface); err != nil {
		return nil, fmt.Errorf("create model surface: %w", err)
	}
	apModels := []map[string]any{{"name": o.Model, "surface_ref": SeedSurface, "native_model": o.Model}}
	out.Models = []SeededModel{{Name: o.Model, Surface: SeedSurface, Protocol: protocol}}
	if o.Provider == "mock" {
		if err = s.seedMockCatalog(ctx, put, o.Model, origin, protocol, &apModels, out); err != nil {
			return nil, err
		}
	}
	ap := map[string]any{
		"id": SeedAccessPoint, "display_name": "Local development", "caller_kinds": []string{"user", "agent", "client"},
		"subjects":          map[string]any{},
		"models":            apModels,
		"memory_namespaces": []string{SeedMemoryNamespace},
	}
	if !o.NoTools {
		if err = s.seedTools(ctx, put, ap, out); err != nil {
			return nil, err
		}
	}
	agent := map[string]any{
		"id": SeedAgentConnection, "tenant_id": DevTenant, "provider": "google-agent-runtime", "endpoint": s.AgentURL,
		"resource_id": MockAgentResource, "identity_ref": AgentIdentityRef, "governance_mode": "invocation",
	}
	if err = put(ctx, "/api/v1/a2a/connections/"+SeedAgentConnection, agent); err != nil {
		return nil, fmt.Errorf("create agent connection: %w", err)
	}
	out.AgentConnection = SeedAgentConnection
	ap["agents"] = []map[string]any{{"name": SeedAgentConnection, "connection_ref": SeedAgentConnection}}
	if err = put(ctx, "/api/v1/access-points/"+SeedAccessPoint, ap); err != nil {
		return nil, fmt.Errorf("create access point: %w", err)
	}
	if err = s.seedFullPlexExtras(ctx, api, put, o, protocol, out); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Stack) seedMockCatalog(ctx context.Context, put func(context.Context, string, any) error, model, origin, protocol string, apModels *[]map[string]any, out *Seeded) error {
	if err := put(ctx, "/api/v1/usage/prices/"+model, MockPrice(model)); err != nil {
		return fmt.Errorf("create model price: %w", err)
	}
	out.Price = model
	out.Models[0].Price = model
	specB, _, err := SurfaceSpec(SeedSurfaceB, "mock", s.ModelsBURL, model)
	if err != nil {
		return err
	}
	if err = put(ctx, "/api/v1/llm/surfaces/"+SeedSurfaceB, specB); err != nil {
		return fmt.Errorf("create model surface %s: %w", SeedSurfaceB, err)
	}
	*apModels = append(*apModels, failoverModelSpec(model))
	out.Models = append(out.Models, SeededModel{Name: MockModelHA, Surface: SeedSurface, Protocol: protocol, Price: model})
	for _, m := range MockSurfaces {
		spec, e := MockSurfaceSpec(m, origin)
		if e != nil {
			return e
		}
		if err = put(ctx, "/api/v1/llm/surfaces/"+m.Surface, spec); err != nil {
			return fmt.Errorf("create model surface %s: %w", m.Surface, err)
		}
		if err = put(ctx, "/api/v1/usage/prices/"+m.Model, MockPrice(m.Model)); err != nil {
			return fmt.Errorf("create model price %s: %w", m.Model, err)
		}
		*apModels = append(*apModels, map[string]any{"name": m.Model, "surface_ref": m.Surface, "native_model": m.Model})
		out.Models = append(out.Models, SeededModel{Name: m.Model, Surface: m.Surface, Protocol: m.Wire, Price: m.Model})
	}
	return nil
}

func (s *Stack) seedTools(ctx context.Context, put func(context.Context, string, any) error, ap map[string]any, out *Seeded) error {
	if err := put(ctx, "/api/v1/mcp/connections/"+SeedConnection, ToolConnectionSpec(SeedConnection, s.MCPURL, MockTools, nil, nil)); err != nil {
		return fmt.Errorf("create tool connection: %w", err)
	}
	keyedAuth := map[string]any{"type": "api_key", "in": "header", "name": KeyedMCPHeader, "secret_ref": KeyedSecretRef}
	if err := put(ctx, "/api/v1/mcp/connections/"+SeedKeyedConnection, ToolConnectionSpec(SeedKeyedConnection, s.KeyedMCPURL, MockTools, keyedAuth, nil)); err != nil {
		return fmt.Errorf("create tool connection %s: %w", SeedKeyedConnection, err)
	}
	out.KeyedConnection = SeedKeyedConnection
	ap["tools"] = []map[string]any{{"connection_ref": SeedConnection}}
	out.Connection, out.Tools = SeedConnection, append([]string(nil), MockTools...)
	return nil
}

func (s *Stack) seedFullPlexExtras(ctx context.Context, api API, put func(context.Context, string, any) error, o SeedOptions, protocol string, out *Seeded) error {
	if err := api.PostSeed(ctx, "/api/v1/skills", "/api/v1/skills/"+SeedSkill, skillSeedSpec(), o.Upsert); err != nil {
		return fmt.Errorf("create shared skill %s: %w", SeedSkill, err)
	}
	out.Skill = SeedSkill
	if err := api.PostSeed(ctx, "/api/v1/a2a/shared", "/api/v1/a2a/shared/"+SeedSharedAgent, sharedAgentSeedSpec(o.Model, o.NoTools), o.Upsert); err != nil {
		return fmt.Errorf("create shared agent %s: %w", SeedSharedAgent, err)
	}
	out.SharedAgent = SeedSharedAgent
	if err := put(ctx, "/api/v1/policies/"+SeedAccessPolicy, accessPolicySeedSpec()); err != nil {
		return fmt.Errorf("create access policy %s: %w", SeedAccessPolicy, err)
	}
	out.AccessPolicy = SeedAccessPolicy
	if err := api.PutNewClient(ctx, SeedClientRegistration, clientRegistrationSeedSpec(o.Provider, protocol, o.Model), o.Upsert); err != nil {
		return fmt.Errorf("create client registration %s: %w", SeedClientRegistration, err)
	}
	out.ClientRegistration = SeedClientRegistration
	if err := s.seedMemoryNamespace(ctx, api, o.Upsert, out); err != nil {
		return err
	}
	if s.opts.Quota {
		if err := put(ctx, "/api/v1/budgets/"+SeedBudget, budgetSeedSpec(s.IssuerURL, s.opts.QuotaTariff)); err != nil {
			return fmt.Errorf("create budget %s: %w", SeedBudget, err)
		}
		out.Budget = SeedBudget
	}
	return nil
}

func tenantSeedSpec() map[string]any {
	return map[string]any{
		"id":             SeedTenant,
		"display_name":   "Development",
		"description":    "Local development home tenant seeded by aiplex dev.",
		"status":         "active",
		"isolation_tier": "shared",
		"contact_email":  DevEmail,
		"tags":           map[string]string{"env": "dev", "seeded": "true"},
	}
}

func failoverModelSpec(primaryModel string) map[string]any {
	return map[string]any{
		"name": MockModelHA,
		"backends": []map[string]any{
			{"surface_ref": SeedSurface, "native_model": primaryModel, "priority": 1},
			{"surface_ref": SeedSurfaceB, "native_model": primaryModel, "priority": 2},
		},
		"routing": map[string]any{
			"strategy": "priority",
			"retry":    map[string]any{"max_attempts": 1},
			"breaker":  map[string]any{"failure_threshold": 2, "open_ms": 5000},
		},
	}
}

func skillSeedSpec() map[string]any {
	skillMD := "---\nname: dev-repo-audit\ndescription: Inspect repository status, policies, and safety checks in local development.\nversion: v1\n---\n\n# dev-repo-audit\n\nPerform a read-only local repository audit before running destructive tools:\n\n1. Summarize workspace state without modifying tracked files.\n2. Inspect active access policies, tool annotations, and budget guardrails.\n3. Confirm safety requirements before invoking mutating or destructive operations.\n"
	return map[string]any{
		"id":          SeedSkill,
		"name":        SeedSkill,
		"description": "Starter repository audit skill seeded by aiplex dev for discovery, trust evaluation, and SEP-2640 marketplace inspection.",
		"version":     "v1",
		"notes":       "Seeded local development skill",
		"visibility":  "tenant",
		"tags":        map[string]string{"env": "dev", "seeded": "true", "category": "audit"},
		"triggers":    []string{"repo-audit", "audit"},
		"files": []map[string]any{
			{"path": "SKILL.md", "content": skillMD},
		},
	}
}

func sharedAgentSeedSpec(model string, noTools bool) map[string]any {
	spec := map[string]any{
		"name":            "Dev Local Assistant",
		"description":     "Starter shared assistant wired to the local access point, mock model, and dev-repo-audit skill.",
		"instructions":    "You are the local AIPlex development assistant. Answer concisely and follow dev-repo-audit safety checks.",
		"model":           model,
		"access_point_id": SeedAccessPoint,
		"skill_refs": []map[string]any{
			{"skill_id": SeedSkill, "version": "v1"},
		},
		"tags": map[string]string{"env": "dev", "seeded": "true"},
	}
	if !noTools {
		spec["tool_refs"] = []string{SeedConnection + "__echo", SeedConnection + "__add"}
	}
	return map[string]any{
		"id":         SeedSharedAgent,
		"version":    "v1",
		"notes":      "Seeded local development shared assistant",
		"visibility": "tenant",
		"spec":       spec,
	}
}

func accessPolicySeedSpec() map[string]any {
	return map[string]any{
		"id":             SeedAccessPolicy,
		"description":    "Audit-only starter policy logging calls to destructive MCP tools without blocking local development requests.",
		"scope":          map[string]any{"kind": "tenant"},
		"planes":         []string{"tool"},
		"mode":           "audit",
		"default_effect": "allow",
		"rules": []map[string]any{
			{
				"id":          "audit-destructive-tool-hints",
				"description": "Audit MCP tool calls declared destructive or targeting reset_counter.",
				"planes":      []string{"tool"},
				"effect":      "deny",
				"subjects":    map[string]any{"any": true},
				"targets":     map[string]any{"any": true},
				"when":        `(has(tool.annotations.destructive_hint) && tool.annotations.destructive_hint) || tool.name == "reset_counter"`,
				"message":     "destructive tool invocation recorded by starter audit policy",
			},
		},
	}
}

func clientRegistrationSeedSpec(provider, protocol, model string) map[string]any {
	profileID := "claude-code"
	proto := "anthropic-messages"
	targetModel := "mock-claude"
	if provider != "mock" {
		targetModel = model
		switch protocol {
		case "anthropic-messages":
			profileID, proto = "claude-code", "anthropic-messages"
		case "openai-responses":
			profileID, proto = "codex", "openai-responses"
		case "google-genai":
			profileID, proto = "gemini-cli", "google-genai"
		default:
			profileID, proto = "antigravity", "openai-chat"
		}
	}
	return map[string]any{
		"id":                SeedClientRegistration,
		"profile_id":        profileID,
		"mode":              "gateway",
		"protocol":          proto,
		"destination_ref":   SeedAccessPoint,
		"principal_binding": DevSubject,
		"model_id":          targetModel,
		"allowed_models":    []string{targetModel},
		"auth_mode":         "gateway-key",
		"credential_env":    "AIPLEX_TOKEN",
		"credential_ref":    "aiplex-access-token",
	}
}

func budgetSeedSpec(issuerURL string, tariff bool) map[string]any {
	limit := map[string]any{"unit": "requests", "amount": "1000"}
	if tariff {
		limit = map[string]any{"unit": "cost", "currency": "USD", "amount": "25.00"}
	}
	members := map[string]any{
		"access_points": []string{SeedAccessPoint},
	}
	if issuerURL != "" {
		members["groups"] = []map[string]any{
			{"source": auth.MembershipSource(issuerURL, DevPoolID), "id": DevGroup},
		}
	}
	spec := map[string]any{
		"id":           SeedBudget,
		"display_name": "Dev team daily",
		"limit":        limit,
		"window":       map[string]any{"kind": "calendar", "unit": "day", "time_zone": "UTC"},
		"members":      members,
	}
	if tariff {
		spec["on_unknown_cost"] = "allow_and_flag"
		spec["include_tool_calls"] = true
		spec["include_agent_calls"] = true
	}
	return spec
}

func (s *Stack) seedMemoryNamespace(ctx context.Context, api API, upsert bool, out *Seeded) error {
	nsPath := "/api/v1/memory/namespaces/" + SeedMemoryNamespace
	if err := api.PostSeed(ctx, "/api/v1/memory/namespaces", nsPath, memoryNamespaceSeedSpec(), upsert); err != nil {
		return fmt.Errorf("create memory namespace %s: %w", SeedMemoryNamespace, err)
	}
	out.MemoryNamespace = SeedMemoryNamespace
	welcomePath := nsPath + "/entries/welcome"
	err := api.Do(ctx, http.MethodGet, welcomePath, nil, nil, nil)
	if err == nil {
		return nil
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Status != http.StatusNotFound {
		return fmt.Errorf("check starter memory entry: %w", err)
	}
	if err := api.Do(ctx, http.MethodPut, welcomePath, nil, map[string]any{
		"text": "Welcome to AIPlex MemPlex. Agents and team members share governed notes here via REST or aiplex_memory__* MCP tools.",
		"tags": map[string]string{"source": "devstack"},
	}, nil); err != nil {
		if errors.As(err, &apiErr) && apiErr.Status == http.StatusConflict {
			return nil
		}
		return fmt.Errorf("seed starter memory entry: %w", err)
	}
	return nil
}

func memoryNamespaceSeedSpec() map[string]any {
	return map[string]any{
		"id":           SeedMemoryNamespace,
		"display_name": "Dev team notes",
		"description":  "Starter governed MemPlex namespace seeded by aiplex dev for cross-session notes and semantic search.",
		"visibility":   "tenant",
		"tags":         map[string]string{"source": "devstack"},
	}
}
