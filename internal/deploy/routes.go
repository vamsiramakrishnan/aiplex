package deploy

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"sync"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
)

// RouteGenerator produces the routing resources owned by a module. Generators
// must be safe for concurrent use and must not mutate the supplied resources.
type RouteGenerator func(*models.Instance, *models.Template, string) ([]Manifest, error)

var (
	ErrRouteGeneratorMissing   = errors.New("route generator not registered")
	ErrRouteGeneratorDuplicate = errors.New("route generator already registered")
)

// RouteRegistry is a per-platform registry, rather than process-global mutable
// state. Modules register their route implementation at composition time.
// An empty registry intentionally enables no planes.
type RouteRegistry struct {
	mu         sync.RWMutex
	generators map[models.Plane]RouteGenerator
}

func NewRouteRegistry() *RouteRegistry {
	return &RouteRegistry{generators: make(map[models.Plane]RouteGenerator)}
}

// Register rejects duplicate ownership instead of replacing an existing module.
func (r *RouteRegistry) Register(plane models.Plane, generator RouteGenerator) error {
	if r == nil || strings.TrimSpace(string(plane)) == "" || string(plane) != strings.TrimSpace(string(plane)) || generator == nil {
		return fmt.Errorf("route registration requires a registry, plane, and generator")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.generators == nil {
		r.generators = make(map[models.Plane]RouteGenerator)
	}
	if _, exists := r.generators[plane]; exists {
		return fmt.Errorf("%w: %s", ErrRouteGeneratorDuplicate, plane)
	}
	r.generators[plane] = generator
	return nil
}

func (r *RouteRegistry) Has(plane models.Plane) bool {
	if r == nil {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, exists := r.generators[plane]
	return exists
}

// Generate validates module ownership before invoking a generator. Errors never
// become an apparently successful deployment with no route resources.
func (r *RouteRegistry) Generate(inst *models.Instance, tmpl *models.Template, gatewayName string) ([]Manifest, error) {
	if inst == nil || tmpl == nil {
		return nil, fmt.Errorf("route generation requires an instance and template")
	}
	if tmpl.Plane != "" && tmpl.Plane != inst.Plane {
		return nil, fmt.Errorf("template plane %q does not match instance plane %q", tmpl.Plane, inst.Plane)
	}
	if strings.TrimSpace(gatewayName) == "" {
		return nil, fmt.Errorf("route generation requires a gateway name")
	}
	if r == nil {
		return nil, fmt.Errorf("%w: %s", ErrRouteGeneratorMissing, inst.Plane)
	}
	r.mu.RLock()
	generator, exists := r.generators[inst.Plane]
	r.mu.RUnlock()
	if !exists {
		return nil, fmt.Errorf("%w: %s", ErrRouteGeneratorMissing, inst.Plane)
	}
	manifests, err := generator(inst, tmpl, gatewayName)
	if err != nil {
		return nil, fmt.Errorf("generate %s routes: %w", inst.Plane, err)
	}
	if len(manifests) == 0 {
		return nil, fmt.Errorf("route generator %q returned no resources", inst.Plane)
	}
	for _, manifest := range manifests {
		if manifest.APIVersion == "" || manifest.Kind == "" || manifest.Name == "" || manifest.Namespace == "" || manifest.YAML == "" {
			return nil, fmt.Errorf("route generator %q returned an incomplete resource", inst.Plane)
		}
		if _, err := marshalManifest(manifest); err != nil {
			return nil, fmt.Errorf("route generator %q returned an invalid resource: %w", inst.Plane, err)
		}
	}
	return manifests, nil
}

const (
	defaultGatewayNamespace = "aiplex-system"
	defaultOAuthIssuer      = "https://aiplex.example.com/auth/realms/aiplex"
	defaultClusterDomain    = "cluster.local"
	defaultWorkloadPort     = 8080
)

// Options configures environment-specific Kubernetes and OAuth values for
// deployment manifest and route generation. Zero fields fall back to standard
// AIPlex defaults.
type Options struct {
	GatewayNamespace string
	OAuthIssuer      string
	ClusterDomain    string
	WorkloadPort     int
}

func (o Options) gatewayNamespace() string {
	if ns := strings.TrimSpace(o.GatewayNamespace); ns != "" {
		return ns
	}
	return defaultGatewayNamespace
}

func (o Options) oauthIssuer() string {
	if iss := strings.TrimSpace(o.OAuthIssuer); iss != "" {
		return iss
	}
	return defaultOAuthIssuer
}

func (o Options) clusterDomain() string {
	if dom := strings.Trim(strings.TrimSpace(o.ClusterDomain), "."); dom != "" {
		return dom
	}
	return defaultClusterDomain
}

func (o Options) workloadPort() int {
	if o.WorkloadPort > 0 && o.WorkloadPort <= 65535 {
		return o.WorkloadPort
	}
	return defaultWorkloadPort
}

// NewBuiltinRouteRegistry composes the bundled module route generators. A
// deployment can instead supply a registry containing only enabled modules.
func NewBuiltinRouteRegistry() *RouteRegistry {
	return NewBuiltinRouteRegistryWithOptions(Options{})
}

// NewBuiltinRouteRegistryWithOptions composes the bundled module route
// generators using explicit deployment options.
func NewBuiltinRouteRegistryWithOptions(opts Options) *RouteRegistry {
	r := NewRouteRegistry()
	for _, registration := range []struct {
		plane    models.Plane
		generate RouteGenerator
	}{
		{models.PlaneMCPlex, func(i *models.Instance, _ *models.Template, gateway string) ([]Manifest, error) {
			return mcpRoute(i, gateway, opts)
		}},
		{models.PlaneA2APlex, func(i *models.Instance, _ *models.Template, gateway string) ([]Manifest, error) {
			return httpRoute(i, gateway, opts)
		}},
		{models.PlaneLLMPlex, func(i *models.Instance, t *models.Template, gateway string) ([]Manifest, error) {
			return llmRoute(i, t, gateway, opts)
		}},
		{models.PlaneSkillsPlex, func(i *models.Instance, _ *models.Template, gateway string) ([]Manifest, error) {
			return skillRoute(i, gateway, opts)
		}},
	} {
		// Registrations above are unique constants with non-nil generators.
		if err := r.Register(registration.plane, registration.generate); err != nil {
			panic(err)
		}
	}
	return r
}

// NewRouteRegistryForPlanes enables only the selected bundled modules. Unknown
// names and duplicate selections are configuration errors.
func NewRouteRegistryForPlanes(planes ...models.Plane) (*RouteRegistry, error) {
	return NewRouteRegistryForPlanesWithOptions(Options{}, planes...)
}

// NewRouteRegistryForPlanesWithOptions enables only the selected bundled
// modules using explicit deployment options.
func NewRouteRegistryForPlanesWithOptions(opts Options, planes ...models.Plane) (*RouteRegistry, error) {
	all := NewBuiltinRouteRegistryWithOptions(opts)
	selected := NewRouteRegistry()
	for _, plane := range planes {
		generator, exists := all.generators[plane]
		if !exists {
			return nil, fmt.Errorf("%w: %s", ErrRouteGeneratorMissing, plane)
		}
		if err := selected.Register(plane, generator); err != nil {
			return nil, err
		}
	}
	return selected, nil
}

// GenerateRoute is the compatibility helper for bundled route rendering. New
// integration paths should use RouteRegistry.Generate to retain error details.
// Failure returns no resources, never a partial result.
func GenerateRoute(inst *models.Instance, tmpl *models.Template, gatewayName string) []Manifest {
	routes, _ := NewBuiltinRouteRegistry().Generate(inst, tmpl, gatewayName)
	return routes
}

func validateRouteOptions(opts Options) (string, string, int, error) {
	gwNS := opts.gatewayNamespace()
	if !validRouteName(gwNS) {
		return "", "", 0, fmt.Errorf("invalid gateway namespace %q", gwNS)
	}
	issuer := opts.oauthIssuer()
	if strings.ContainsAny(issuer, "\r\n\x00") {
		return "", "", 0, fmt.Errorf("invalid OAuth issuer")
	}
	return gwNS, issuer, opts.workloadPort(), nil
}

func mcpRoute(inst *models.Instance, gatewayName string, opts Options) ([]Manifest, error) {
	gwNS, issuer, _, err := validateRouteOptions(opts)
	if err != nil {
		return nil, err
	}
	return []Manifest{{
		APIVersion: "aigateway.envoyproxy.io/v1alpha1",
		Kind:       "MCPRoute",
		Name:       "mcp-" + inst.ID,
		Namespace:  inst.Namespace,
		YAML: fmt.Sprintf(`apiVersion: aigateway.envoyproxy.io/v1alpha1
kind: MCPRoute
metadata:
  name: mcp-%s
  namespace: %s
  labels:
    app.kubernetes.io/managed-by: aiplex
    aiplex.io/instance-id: %s
spec:
  parentRefs:
  - name: %s
    namespace: %s
  path: "/mcp/%s"
  backendRefs:
  - name: %s
    namespace: %s
    path: "/mcp"
  securityPolicy:
    oauth:
      issuer: %q
`, inst.ID, inst.Namespace, inst.ID, gatewayName, gwNS, inst.ID, inst.ID, inst.Namespace, issuer),
	}}, nil
}

func httpRoute(inst *models.Instance, gatewayName string, opts Options) ([]Manifest, error) {
	gwNS, _, port, err := validateRouteOptions(opts)
	if err != nil {
		return nil, err
	}
	return []Manifest{{
		APIVersion: "gateway.networking.k8s.io/v1",
		Kind:       "HTTPRoute",
		Name:       "a2a-" + inst.ID,
		Namespace:  inst.Namespace,
		YAML: fmt.Sprintf(`apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata:
  name: a2a-%s
  namespace: %s
  labels:
    app.kubernetes.io/managed-by: aiplex
    aiplex.io/instance-id: %s
spec:
  parentRefs:
  - name: %s
    namespace: %s
  rules:
  - matches:
    - path:
        type: PathPrefix
        value: /a2a/%s
    backendRefs:
    - name: %s
      namespace: %s
      port: %d
`, inst.ID, inst.Namespace, inst.ID, gatewayName, gwNS, inst.ID, inst.ID, inst.Namespace, port),
	}}, nil
}

func skillRoute(inst *models.Instance, gatewayName string, opts Options) ([]Manifest, error) {
	gwNS, _, port, err := validateRouteOptions(opts)
	if err != nil {
		return nil, err
	}
	return []Manifest{{
		APIVersion: "gateway.networking.k8s.io/v1",
		Kind:       "HTTPRoute",
		Name:       "skill-" + inst.ID,
		Namespace:  inst.Namespace,
		YAML: fmt.Sprintf(`apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata:
  name: skill-%s
  namespace: %s
  labels:
    app.kubernetes.io/managed-by: aiplex
    aiplex.io/instance-id: %s
    aiplex.io/plane: skillsplex
spec:
  parentRefs:
  - name: %s
    namespace: %s
  rules:
  - matches:
    - path:
        type: PathPrefix
        value: /skills/%s
    backendRefs:
    - name: %s
      namespace: %s
      port: %d
`, inst.ID, inst.Namespace, inst.ID, gatewayName, gwNS, inst.ID, inst.ID, inst.Namespace, port),
	}}, nil
}

func llmRoute(inst *models.Instance, tmpl *models.Template, gatewayName string, opts Options) ([]Manifest, error) {
	gwNS, _, _, err := validateRouteOptions(opts)
	if err != nil {
		return nil, err
	}
	provider := tmpl.Provider
	if provider == "" {
		provider = "google"
	}
	modelID := tmpl.ModelID
	backendName := inst.ID + "-backend"

	// Default to provider-based secret name
	secretName := provider + "-api-key"

	return []Manifest{
		{
			APIVersion: "aigateway.envoyproxy.io/v1alpha1",
			Kind:       "LLMRoute",
			Name:       "llm-" + inst.ID,
			Namespace:  gwNS,
			YAML: fmt.Sprintf(`apiVersion: aigateway.envoyproxy.io/v1alpha1
kind: LLMRoute
metadata:
  name: llm-%s
  namespace: %s
  labels:
    app.kubernetes.io/managed-by: aiplex
    aiplex.io/instance-id: %s
spec:
  parentRefs:
  - name: %s
    namespace: %s
  rules:
  - matches:
    - headers:
      - name: x-model-id
        value: %s
    backendRefs:
    - name: %s
      weight: 100
`, inst.ID, gwNS, inst.ID, gatewayName, gwNS, modelID, backendName),
		},
		{
			APIVersion: "aigateway.envoyproxy.io/v1alpha1",
			Kind:       "AIServiceBackend",
			Name:       backendName,
			Namespace:  gwNS,
			YAML: fmt.Sprintf(`apiVersion: aigateway.envoyproxy.io/v1alpha1
kind: AIServiceBackend
metadata:
  name: %s
  namespace: %s
  labels:
    app.kubernetes.io/managed-by: aiplex
    aiplex.io/instance-id: %s
spec:
  provider: %s
  model: %s
  apiKey:
    secretRef:
      name: %s
`, backendName, gwNS, inst.ID, provider, modelID, secretName),
		},
	}, nil
}

var routeNamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$`)
var routeScalarPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+-]*$`)

var v2BackendName = regexp.MustCompile(`^llm-[0-9a-f]{16}-[0-9a-f]{32}-backend$`)

// LLMBackendName preserves legacy resources while new route configurations use
// collision-resistant tuple identities. The model tag allows a persisted retired
// inventory to retain its ownership scope after the provider leaves Backends.
func LLMBackendName(model, provider string, version int) (string, error) {
	if model == "" || !validRouteName("llm-"+model) || !validRouteName(provider) {
		return "", fmt.Errorf("invalid model or provider backend identity")
	}
	name := model + "-" + provider + "-backend"
	switch version {
	case 0:
	case 2:
		owner := sha256.Sum256([]byte(model))
		tuple := sha256.Sum256([]byte(model + "\x00" + provider))
		name = "llm-" + hex.EncodeToString(owner[:8]) + "-" + hex.EncodeToString(tuple[:16]) + "-backend"
	default:
		return "", fmt.Errorf("unsupported backend naming version")
	}
	if !validRouteName(name) {
		return "", fmt.Errorf("invalid backend resource name")
	}
	return name, nil
}

// LLMBackendOwnedByModel validates names recovered from server-owned inventory.
// It never makes caller-supplied retired names authoritative.
func LLMBackendOwnedByModel(model, name string) bool {
	if !validRouteName(name) {
		return false
	}
	if v2BackendName.MatchString(name) {
		owner := sha256.Sum256([]byte(model))
		return strings.HasPrefix(name, "llm-"+hex.EncodeToString(owner[:8])+"-")
	}
	return strings.HasPrefix(name, model+"-") && strings.HasSuffix(name, "-backend")
}

// GenerateRoutesFromConfig is the bundled compatibility renderer. Admission
// paths use GenerateRoutesFromConfigChecked to preserve validation errors.
func GenerateRoutesFromConfig(config *models.LLMRouteConfig, gatewayName string) []Manifest {
	manifests, _ := GenerateRoutesFromConfigChecked(config, gatewayName)
	return manifests
}

// GenerateRoutesFromConfigChecked validates external configuration before any
// route is stored or applied. Dynamic scalars cannot inject YAML structure.
func GenerateRoutesFromConfigChecked(config *models.LLMRouteConfig, gatewayName string) ([]Manifest, error) {
	return GenerateRoutesWithFallbacksChecked(config, gatewayName, nil)
}

// GenerateRoutesWithFallbacksChecked resolves ordered fallback model IDs to the
// actual provider backend names owned by their saved route configurations. A
// fallback is never rendered as a guessed, nonexistent model-only backend.
func GenerateRoutesWithFallbacksChecked(config *models.LLMRouteConfig, gatewayName string, fallbacks map[string]*models.LLMRouteConfig) ([]Manifest, error) {
	return GenerateRoutesWithFallbacksInNamespaceChecked(config, gatewayName, "", fallbacks)
}

// GenerateRoutesWithFallbacksInNamespaceChecked renders LLMRoute and
// AIServiceBackend manifests in gatewayNamespace (defaulting to aiplex-system).
func GenerateRoutesWithFallbacksInNamespaceChecked(config *models.LLMRouteConfig, gatewayName, gatewayNamespace string, fallbacks map[string]*models.LLMRouteConfig) ([]Manifest, error) {
	ns := Options{GatewayNamespace: gatewayNamespace}.gatewayNamespace()
	if !validRouteName(ns) {
		return nil, fmt.Errorf("invalid gateway namespace %q", ns)
	}
	if err := validateLLMRouteConfig(config, gatewayName); err != nil {
		return nil, err
	}
	var refs []string
	seen := map[string]bool{}
	for _, id := range config.Fallbacks {
		fallback := fallbacks[id]
		if id == config.ModelID || seen[id] || fallback == nil || fallback.ModelID != id {
			return nil, fmt.Errorf("fallback requires a distinct saved route configuration")
		}
		seen[id] = true
		if err := validateLLMRouteConfig(fallback, gatewayName); err != nil {
			return nil, fmt.Errorf("invalid fallback route configuration")
		}
		for _, backend := range fallback.Backends {
			if backend.Enabled {
				name, err := LLMBackendName(id, backend.Provider, fallback.BackendNamingVersion)
				if err != nil {
					return nil, err
				}
				refs = append(refs, name)
			}
		}
	}
	manifests := renderRoutesFromConfig(config, gatewayName, ns, refs)
	for _, manifest := range manifests {
		if _, err := marshalManifest(manifest); err != nil {
			return nil, fmt.Errorf("invalid generated route: %w", err)
		}
	}
	return manifests, nil
}

func validateLLMRouteConfig(config *models.LLMRouteConfig, gatewayName string) error {
	if config == nil || !validRouteName(gatewayName) || !validRouteName("llm-"+config.ModelID) {
		return fmt.Errorf("invalid route model or gateway name")
	}
	if config.ModelID == "" {
		return fmt.Errorf("model ID is required")
	}
	if len(config.Backends) > 128 || len(config.Fallbacks) > 32 {
		return fmt.Errorf("route backend or fallback inventory exceeds supported limits")
	}
	if config.BackendNamingVersion != 0 && config.BackendNamingVersion != 2 {
		return fmt.Errorf("unsupported backend naming version")
	}
	if config.CacheTTL < 0 || config.RateLimit != nil && (config.RateLimit.RequestsPerMinute < 0 || config.RateLimit.TokensPerMinute < 0) {
		return fmt.Errorf("cache and reporting limits cannot be negative")
	}
	if b := config.Budget; b != nil {
		if b.MaxDailyCostUSD < 0 || b.MaxMonthlyCostUSD < 0 || b.MaxDailyTokens < 0 || b.AlertThreshold < 0 || b.AlertThreshold > 100 || math.IsNaN(b.MaxDailyCostUSD) || math.IsInf(b.MaxDailyCostUSD, 0) || math.IsNaN(b.MaxMonthlyCostUSD) || math.IsInf(b.MaxMonthlyCostUSD, 0) || math.IsNaN(b.AlertThreshold) || math.IsInf(b.AlertThreshold, 0) {
			return fmt.Errorf("invalid reporting budget")
		}
	}
	seen := make(map[string]bool)
	totalWeight := 0
	for _, backend := range config.Backends {
		if !validRouteName(backend.Provider) || !routeScalarPattern.MatchString(backend.ModelID) ||
			(backend.SecretRef != "" && !validRouteName(backend.SecretRef)) || backend.Weight < 0 || backend.Weight > 100 {
			return fmt.Errorf("invalid backend configuration")
		}
		if !backend.Enabled {
			continue
		}
		name, err := LLMBackendName(config.ModelID, backend.Provider, config.BackendNamingVersion)
		if err != nil || seen[name] {
			return fmt.Errorf("duplicate or invalid backend name %q", name)
		}
		seen[name] = true
		totalWeight += backend.Weight
	}
	if len(seen) == 0 || totalWeight != 100 {
		return fmt.Errorf("enabled backend weights must sum to 100")
	}
	for _, fallback := range config.Fallbacks {
		if !validRouteName(fallback + "-backend") {
			return fmt.Errorf("invalid fallback model ID")
		}
	}
	return nil
}

func validRouteName(value string) bool {
	if len(value) == 0 || len(value) > 253 || !routeNamePattern.MatchString(value) {
		return false
	}
	for _, label := range strings.Split(value, ".") {
		if len(label) == 0 || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
	}
	return true
}

// renderRoutesFromConfig creates Envoy LLMRoute + AIServiceBackend manifests
// from a route configuration with weighted backends and fallbacks.
func renderRoutesFromConfig(config *models.LLMRouteConfig, gatewayName, gatewayNamespace string, fallbackRefs []string) []Manifest {
	var manifests []Manifest
	var backendRefs []string

	for _, backend := range config.Backends {
		if !backend.Enabled {
			continue
		}
		backendName, _ := LLMBackendName(config.ModelID, backend.Provider, config.BackendNamingVersion)

		secretName := backend.SecretRef
		if secretName == "" {
			secretName = backend.Provider + "-api-key"
		}

		backendYAML := fmt.Sprintf(`apiVersion: aigateway.envoyproxy.io/v1alpha1
kind: AIServiceBackend
metadata:
  name: %s
  namespace: %s
spec:
  provider: %s
  model: %s
  apiKey:
    secretRef:
      name: %s`, backendName, gatewayNamespace, backend.Provider, backend.ModelID, secretName)

		manifests = append(manifests, Manifest{
			APIVersion: "aigateway.envoyproxy.io/v1alpha1",
			Kind:       "AIServiceBackend",
			Name:       backendName,
			Namespace:  gatewayNamespace,
			YAML:       backendYAML,
		})

		backendRefs = append(backendRefs, fmt.Sprintf("        - name: %s\n          weight: %d", backendName, backend.Weight))
	}

	routeYAML := fmt.Sprintf(`apiVersion: aigateway.envoyproxy.io/v1alpha1
kind: LLMRoute
metadata:
  name: llm-%s
  namespace: %s
spec:
  parentRefs:
    - name: %s
  rules:
    - matches:
        - headers:
            - name: x-model-id
              value: %s
      backendRefs:
%s`, config.ModelID, gatewayNamespace, gatewayName, config.ModelID, strings.Join(backendRefs, "\n"))

	if len(fallbackRefs) > 0 {
		var fallbackLines []string
		for _, fb := range fallbackRefs {
			fallbackLines = append(fallbackLines, fmt.Sprintf("        - name: %s", fb))
		}
		routeYAML += fmt.Sprintf("\n      fallback:\n%s", strings.Join(fallbackLines, "\n"))
	}

	manifests = append([]Manifest{{
		APIVersion: "aigateway.envoyproxy.io/v1alpha1",
		Kind:       "LLMRoute",
		Name:       "llm-" + config.ModelID,
		Namespace:  gatewayNamespace,
		YAML:       routeYAML,
	}}, manifests...)

	return manifests
}
