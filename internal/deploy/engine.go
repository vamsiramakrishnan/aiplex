package deploy

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/rs/zerolog/log"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
)

// Engine orchestrates deployments across all three planes.
type Engine struct {
	store       registry.DeploymentStore
	k8s         K8sClient
	trustDomain string
	gatewayName string
	options     Options
	routes      *RouteRegistry
}

// NewEngine creates a deploy engine.
func NewEngine(store registry.DeploymentStore, trustDomain string) *Engine {
	return &Engine{
		store:       store,
		k8s:         NewNoOpK8sClient(),
		trustDomain: trustDomain,
		gatewayName: "aiplex-gateway",
		routes:      NewBuiltinRouteRegistry(),
	}
}

// NewEngineWithK8s creates a deploy engine with a real K8s client.
func NewEngineWithK8s(store registry.DeploymentStore, k8s K8sClient, trustDomain, gatewayName string) *Engine {
	return &Engine{
		store:       store,
		k8s:         k8s,
		trustDomain: trustDomain,
		gatewayName: gatewayName,
		routes:      NewBuiltinRouteRegistry(),
	}
}

// WithOptions configures deployment cluster domain, gateway namespace, OAuth
// issuer, and workload port on the engine and its default route registry.
func (e *Engine) WithOptions(opts Options) *Engine {
	e.options = opts
	if e.routes != nil {
		e.routes = NewBuiltinRouteRegistryWithOptions(opts)
	}
	return e
}

// WithRouteRegistry selects the enabled module route generators. Configure the
// engine before serving requests; an empty registry disables all deployment
// planes. The registry is injected rather than modified globally.
func (e *Engine) WithRouteRegistry(routes *RouteRegistry) *Engine {
	e.routes = routes
	return e
}

// Deploy provisions an instance for any plane.
// ErrRuntimeMutation is returned when a deploy attempts to change the
// runtime config of an existing instance with the same logical identity.
// Runtime config is immutable after first deploy because switching the
// engine or store mid-life would orphan the existing journal — undeploy
// and redeploy is the supported path. Pass `force_runtime_change=true`
// in the request config to bypass for ops escape hatches.
var ErrRuntimeMutation = fmt.Errorf("runtime config is immutable after first deploy; undeploy + redeploy to change")

// TenantLabel is the instance label binding a deployed instance to a tenant.
const TenantLabel = "aiplex.tenant"

type tenantContextKey struct{}

// WithTenant attaches a verified tenant identifier to ctx for Deploy.
func WithTenant(ctx context.Context, tenantID string) context.Context {
	return context.WithValue(ctx, tenantContextKey{}, tenantID)
}

// TenantFromContext returns the verified tenant identifier attached with WithTenant.
func TenantFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(tenantContextKey{}).(string)
	return v
}

func validTenantLabelValue(v string) bool {
	if len(v) == 0 || len(v) > 256 {
		return false
	}
	for _, r := range v {
		if r <= 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// ErrInvalidTenantConfig is returned when deploy config attempts to set or
// override aiplex.tenant instead of deriving it from verified identity.
var ErrInvalidTenantConfig = errors.New("aiplex.tenant must match the verified caller tenant and cannot be set from request config")

func checkCallerTenantClaim(verifiedTenant string, raw any) error {
	s, ok := raw.(string)
	if !ok || !validTenantLabelValue(s) || verifiedTenant == "" || s != verifiedTenant {
		return ErrInvalidTenantConfig
	}
	return nil
}

func extractDeployLabelsAndConfig(ctx context.Context, config map[string]any, explicitLabels map[string]string) (map[string]string, map[string]any, error) {
	ctxTenant := TenantFromContext(ctx)
	if ctxTenant != "" && !validTenantLabelValue(ctxTenant) {
		return nil, nil, ErrInvalidTenantConfig
	}
	verifiedTenant := ctxTenant

	labels := map[string]string{}
	for k, v := range explicitLabels {
		if k == "" || v == "" {
			continue
		}
		if k == TenantLabel {
			if !validTenantLabelValue(v) {
				return nil, nil, ErrInvalidTenantConfig
			}
			if ctxTenant != "" && v != ctxTenant {
				return nil, nil, ErrInvalidTenantConfig
			}
			verifiedTenant = v
			continue
		}
		labels[k] = v
	}

	var cleaned map[string]any
	if config != nil {
		cleaned = make(map[string]any, len(config))
		for k, v := range config {
			switch k {
			case TenantLabel:
				if err := checkCallerTenantClaim(verifiedTenant, v); err != nil {
					return nil, nil, err
				}
			case "labels":
				switch m := v.(type) {
				case map[string]string:
					if raw, exists := m[TenantLabel]; exists {
						if err := checkCallerTenantClaim(verifiedTenant, raw); err != nil {
							return nil, nil, err
						}
					}
				case map[string]any:
					if raw, exists := m[TenantLabel]; exists {
						if err := checkCallerTenantClaim(verifiedTenant, raw); err != nil {
							return nil, nil, err
						}
					}
				}
			default:
				cleaned[k] = v
			}
		}
		if len(cleaned) == 0 {
			cleaned = nil
		}
	}

	if verifiedTenant != "" {
		labels[TenantLabel] = verifiedTenant
	}
	if len(labels) == 0 {
		labels = nil
	}
	return labels, cleaned, nil
}

func (e *Engine) Deploy(ctx context.Context, plane models.Plane, templateID string, config map[string]any, owner, displayName string) (*models.Instance, error) {
	return e.DeployWithLabels(ctx, plane, templateID, config, nil, owner, displayName)
}

// DeployWithLabels provisions an instance with optional trusted labels, stamping
// aiplex.tenant strictly from verified context or trusted explicitLabels and
// rejecting unverified or conflicting config tenant claims.
func (e *Engine) DeployWithLabels(ctx context.Context, plane models.Plane, templateID string, config map[string]any, explicitLabels map[string]string, owner, displayName string) (*models.Instance, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	start := time.Now()
	logger := log.Ctx(ctx).With().Str("plane", string(plane)).Str("template", templateID).Logger()

	labels, cleanedConfig, err := extractDeployLabelsAndConfig(ctx, config, explicitLabels)
	if err != nil {
		return nil, err
	}
	template, err := e.resolveDeployTemplate(ctx, plane, templateID, displayName, cleanedConfig)
	if err != nil {
		return nil, err
	}

	instanceID := generateID(templateID)
	namespace := string(plane)
	logger.Info().Str("instance_id", instanceID).Msg("starting deploy")

	var spiffeID string
	if plane != models.PlaneLLMPlex {
		spiffeID = fmt.Sprintf("spiffe://%s/ns/%s/sa/%s", e.trustDomain, namespace, instanceID)
		logger.Info().Str("spiffe_id", spiffeID).Msg("identity provisioned")
	}

	inst := newProvisioningInstance(instanceID, plane, templateID, owner, namespace, spiffeID, templateScopes(plane, template), cleanedConfig, labels, displayName)
	manifests, routes, err := e.prepareManifests(inst, template)
	if err != nil {
		return nil, err
	}
	if err := e.store.PutInstance(ctx, inst); err != nil {
		return nil, fmt.Errorf("failed to persist instance: %w", err)
	}

	if err := e.applyManifests(ctx, "failed to apply", manifests); err != nil {
		return nil, e.failedDeployment(ctx, inst, owner, config, start, err)
	}
	e.discoverCapabilities(logger.WithContext(ctx), inst)
	if err := e.applyManifests(ctx, "failed to apply route", routes); err != nil {
		return nil, e.failedDeployment(ctx, inst, owner, config, start, err)
	}
	if err := e.grantOwnerScopes(ctx, owner, inst.Scopes); err != nil {
		return nil, e.failedDeployment(ctx, inst, owner, config, start, err)
	}

	// Mark as running (in production, this transitions after health check passes)
	inst.Status = models.StatusRunning
	inst.Readiness = e.probeInstanceReadiness(ctx, inst)
	if err := e.store.PutInstance(ctx, inst); err != nil {
		return nil, e.failedDeployment(ctx, inst, owner, config, start, fmt.Errorf("failed to persist deployed instance: %w", err))
	}

	// Record success only after the deployed state is durably saved.
	e.recordHistory(ctx, inst, "deploy", owner, config, start, true, "")

	logger.Info().Dur("duration", time.Since(start)).Msg("deploy complete")
	return inst, nil
}

func (e *Engine) resolveDeployTemplate(ctx context.Context, plane models.Plane, templateID, displayName string, cleanedConfig map[string]any) (*models.Template, error) {
	template, err := e.store.GetTemplate(ctx, templateID)
	if err != nil {
		return nil, fmt.Errorf("template %q not found: %w", templateID, err)
	}
	if !e.routes.Has(plane) {
		return nil, fmt.Errorf("%w: %s", ErrRouteGeneratorMissing, plane)
	}
	if template.Plane != "" && template.Plane != plane {
		return nil, fmt.Errorf("template plane %q does not match requested plane %q", template.Plane, plane)
	}
	// Refuse to change the runtime config of an existing logical instance in place.
	if err := e.checkRuntimeMutation(ctx, plane, templateID, displayName, cleanedConfig); err != nil {
		return nil, err
	}
	return template, nil
}

func newProvisioningInstance(id string, plane models.Plane, templateID, owner, namespace, spiffeID string, scopes []string, config map[string]any, labels map[string]string, displayName string) *models.Instance {
	return &models.Instance{
		ID:          id,
		Plane:       plane,
		TemplateID:  templateID,
		Owner:       owner,
		Namespace:   namespace,
		SpiffeID:    spiffeID,
		Scopes:      scopes,
		Config:      config,
		Labels:      labels,
		Status:      models.StatusProvisioning,
		Replicas:    1,
		DisplayName: displayName,
		DeployedAt:  time.Now(),
		UpdatedAt:   time.Now(),
		DeployedBy:  owner,
		Runtime:     runtimeFromConfig(config),
	}
}

func templateScopes(plane models.Plane, template *models.Template) []string {
	var scopes []string
	switch plane {
	case models.PlaneMCPlex:
		for _, tool := range template.Tools {
			scopes = append(scopes, "mcp:tools:"+tool.Name)
		}
	case models.PlaneA2APlex:
		for _, taskType := range template.TaskTypes {
			scopes = append(scopes, "a2a:task:"+taskType)
		}
	case models.PlaneLLMPlex:
		scopes = []string{"llm:model:" + template.ModelID}
		for _, cap := range template.Capabilities {
			scopes = append(scopes, "llm:capability:"+cap)
		}
	case models.PlaneSkillsPlex:
		for _, skill := range template.Skills {
			scopes = append(scopes, "skill:invoke:"+skill.Name)
		}
		if template.SkillBundle != "" {
			scopes = append(scopes, "skill:bundle:"+template.SkillBundle)
		}
	}
	return scopes
}

func (e *Engine) prepareManifests(inst *models.Instance, template *models.Template) ([]Manifest, []Manifest, error) {
	routes, err := e.routes.Generate(inst, template, e.gatewayName)
	if err != nil {
		return nil, nil, err
	}
	manifests := GenerateManifestsWithOptions(inst, template, e.trustDomain, e.options)
	for _, manifest := range append(append([]Manifest(nil), manifests...), routes...) {
		if _, err := marshalManifest(manifest); err != nil {
			return nil, nil, fmt.Errorf("invalid deployment manifest %s/%s: %w", manifest.Kind, manifest.Name, err)
		}
		if manifest.Shared {
			continue
		}
		inst.Resources = append(inst.Resources, models.ResourceReference{
			APIVersion: manifest.APIVersion, Kind: manifest.Kind,
			Name: manifest.Name, Namespace: manifest.Namespace,
		})
	}
	return manifests, routes, nil
}

func (e *Engine) applyManifests(ctx context.Context, errPrefix string, manifests []Manifest) error {
	for _, m := range manifests {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := e.k8s.Apply(ctx, m); err != nil {
			return fmt.Errorf("%s %s/%s: %w", errPrefix, m.Kind, m.Name, err)
		}
	}
	return nil
}

func (e *Engine) discoverCapabilities(ctx context.Context, inst *models.Instance) {
	discovery, ok := e.k8s.(CapabilityDiscovery)
	if !ok || !discovery.CapabilityDiscoveryEnabled() {
		return
	}
	logger := log.Ctx(ctx)
	clusterDomain := e.options.clusterDomain()
	workloadPort := e.options.workloadPort()
	switch inst.Plane {
	case models.PlaneMCPlex:
		mcpURL := fmt.Sprintf("http://%s.%s.svc.%s:%d/mcp", inst.ID, inst.Namespace, clusterDomain, workloadPort)
		tools, err := DiscoverTools(ctx, mcpURL)
		if err != nil {
			logger.Warn().Err(err).Str("instance", inst.ID).Msg("MCP tool discovery failed — using template scopes")
		} else if len(tools) > 0 {
			discovered := make([]string, len(tools))
			for i, t := range tools {
				discovered[i] = "mcp:tools:" + t.Name
			}
			inst.Scopes = discovered
			logger.Info().Int("count", len(tools)).Msg("discovered MCP tools")
		}
	case models.PlaneSkillsPlex:
		skillsURL := fmt.Sprintf("http://%s.%s.svc.%s:%d/skills", inst.ID, inst.Namespace, clusterDomain, workloadPort)
		skills, err := DiscoverSkills(ctx, skillsURL)
		if err != nil {
			logger.Warn().Err(err).Str("instance", inst.ID).Msg("skills/list discovery failed — using template scopes")
		} else if len(skills) > 0 {
			discovered := make([]string, len(skills))
			for i, s := range skills {
				discovered[i] = "skill:invoke:" + s
			}
			inst.Scopes = discovered
			logger.Info().Int("count", len(skills)).Msg("discovered skills via skills/list")
		}
	case models.PlaneA2APlex:
		agentURL := fmt.Sprintf("http://%s.%s.svc.%s:%d", inst.ID, inst.Namespace, clusterDomain, workloadPort)
		e.discoverA2ACapabilities(ctx, inst, agentURL)
	}
}

func (e *Engine) discoverA2ACapabilities(ctx context.Context, inst *models.Instance, agentURL string) {
	logger := log.Ctx(ctx)
	card, err := DiscoverAgentCard(ctx, agentURL)
	switch {
	case err == nil && len(card.TaskTypes) > 0:
		discovered := make([]string, len(card.TaskTypes))
		for i, tt := range card.TaskTypes {
			discovered[i] = "a2a:task:" + tt.Type
		}
		inst.Scopes = discovered
		logger.Info().Int("count", len(card.TaskTypes)).Msg("discovered A2A task types via Agent Card")
	case errors.Is(err, ErrAgentCardNotFound):
		tasks, ferr := DiscoverTasks(ctx, agentURL)
		if ferr != nil {
			logger.Warn().Err(ferr).Str("instance", inst.ID).
				Msg("A2A Agent Card 404 and tasks/list also failed — using template scopes")
		} else if len(tasks) > 0 {
			discovered := make([]string, len(tasks))
			for i, t := range tasks {
				discovered[i] = "a2a:task:" + t
			}
			inst.Scopes = discovered
			logger.Info().Int("count", len(tasks)).Msg("discovered A2A task types via tasks/list")
		}
	default:
		logger.Warn().Err(err).Str("instance", inst.ID).Msg("A2A discovery failed — using template scopes")
	}
}

func (e *Engine) grantOwnerScopes(ctx context.Context, owner string, instScopes []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	atomic, ok := e.store.(interface {
		ModifyUserScopes(context.Context, string, func([]string) ([]string, error)) error
	})
	if !ok {
		return fmt.Errorf("atomic owner-grant storage is unavailable")
	}
	err := atomic.ModifyUserScopes(ctx, owner, func(scopes []string) ([]string, error) {
		seen := map[string]bool{}
		out := []string{}
		for _, scope := range append(scopes, instScopes...) {
			if !seen[scope] {
				seen[scope] = true
				out = append(out, scope)
			}
		}
		return out, nil
	})
	if err != nil {
		return fmt.Errorf("failed to grant owner scopes: %w", err)
	}
	return nil
}

func (e *Engine) probeInstanceReadiness(ctx context.Context, inst *models.Instance) *models.InstanceReadiness {
	if inst != nil && inst.Plane == models.PlaneLLMPlex {
		return &models.InstanceReadiness{
			State:  models.ReadinessNotChecked,
			Detail: "llmplex routes through gateway; no cluster deployment to probe",
		}
	}
	if prober, ok := e.k8s.(ReadinessProber); ok {
		if r := prober.ProbeReadiness(ctx, inst); r != nil {
			return r
		}
		now := time.Now().UTC()
		return &models.InstanceReadiness{
			State:     models.ReadinessNotReady,
			CheckedAt: &now,
			Detail:    "readiness probe returned no result",
		}
	}
	return &models.InstanceReadiness{
		State:  models.ReadinessNotChecked,
		Detail: "cluster adapter does not support readiness probes",
	}
}

func (e *Engine) failedDeployment(ctx context.Context, inst *models.Instance, owner string, config map[string]any, start time.Time, cause error) error {
	// An interrupted apply may have created resources. The initially persisted
	// inventory remains available for explicit cleanup; this is no rollback claim.
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	now := time.Now().UTC()
	inst.Status = models.StatusFailed
	inst.Readiness = &models.InstanceReadiness{
		State:     models.ReadinessNotReady,
		CheckedAt: &now,
		Detail:    "deployment failed",
	}
	persisted := true
	if err := e.store.PutInstance(cleanup, inst); err != nil {
		persisted = false
		cause = errors.Join(cause, fmt.Errorf("failed to persist deployment failure: %w", err))
	}
	e.recordHistory(cleanup, inst, "deploy", owner, config, start, false, cause.Error())
	if !persisted {
		// The failed state was not stored, so no failed instance can be claimed.
		return cause
	}
	return &FailedDeploymentError{InstanceID: inst.ID, Err: cause}
}

// FailedDeploymentError reports a deploy that failed after its instance was
// stored with status failed. It is returned only when that failed record was
// persisted; failures before persistence return plain errors.
type FailedDeploymentError struct {
	InstanceID string
	Err        error
}

func (e *FailedDeploymentError) Error() string { return e.Err.Error() }
func (e *FailedDeploymentError) Unwrap() error { return e.Err }

// Undeploy tears down an instance.
func (e *Engine) Undeploy(ctx context.Context, instanceID, performer string) error {
	start := time.Now()
	logger := log.Ctx(ctx).With().Str("instance_id", instanceID).Logger()

	inst, err := e.store.GetInstance(ctx, instanceID)
	if err != nil {
		return err
	}

	resources := inst.Resources
	if len(resources) == 0 {
		// Legacy instances predate inventory persistence. Built-in generators
		// remain available for cleanup even when a module is now disabled.
		tmpl, err := e.store.GetTemplate(ctx, inst.TemplateID)
		if err != nil {
			return fmt.Errorf("resolve legacy cleanup template: %w", err)
		}
		cleanupRoutes := e.routes
		if !cleanupRoutes.Has(inst.Plane) {
			cleanupRoutes = NewBuiltinRouteRegistryWithOptions(e.options)
		}
		routes, err := cleanupRoutes.Generate(inst, tmpl, e.gatewayName)
		if err != nil {
			return err
		}
		for _, manifest := range append(GenerateManifestsWithOptions(inst, tmpl, e.trustDomain, e.options), routes...) {
			if manifest.Shared {
				continue
			}
			resources = append(resources, models.ResourceReference{
				APIVersion: manifest.APIVersion, Kind: manifest.Kind,
				Name: manifest.Name, Namespace: manifest.Namespace,
			})
		}
	}
	logger.Info().Msg("starting undeploy")
	var cleanupErrors []error
	// Delete in reverse creation order: routes before their backing workloads.
	for i := len(resources) - 1; i >= 0; i-- {
		resource := resources[i]
		if err := e.k8s.Delete(ctx, resource.APIVersion, resource.Kind, resource.Name, resource.Namespace); err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("delete %s/%s: %w", resource.Kind, resource.Name, err))
		}
	}
	if err := errors.Join(cleanupErrors...); err != nil {
		e.recordHistory(ctx, inst, "undeploy", performer, nil, start, false, err.Error())
		return err
	}

	now := time.Now().UTC()
	inst.Status = models.StatusTerminated
	inst.UpdatedAt = now
	inst.Readiness = &models.InstanceReadiness{
		State:     models.ReadinessNotReady,
		CheckedAt: &now,
		Detail:    "instance terminated",
	}
	if err := e.store.PutInstance(ctx, inst); err != nil {
		return fmt.Errorf("failed to update instance: %w", err)
	}

	e.recordHistory(ctx, inst, "undeploy", performer, nil, start, true, "")

	logger.Info().Dur("duration", time.Since(start)).Msg("undeploy complete")
	return nil
}

func (e *Engine) recordHistory(ctx context.Context, inst *models.Instance, action, performer string, config map[string]any, start time.Time, success bool, errMsg string) {
	history := &models.DeployHistory{
		ID:          generateID("hist"),
		InstanceID:  inst.ID,
		Action:      action,
		Plane:       inst.Plane,
		TemplateID:  inst.TemplateID,
		Owner:       inst.Owner,
		PerformedBy: performer,
		Config:      config,
		Timestamp:   time.Now(),
		DurationMs:  time.Since(start).Milliseconds(),
		Success:     success,
		Error:       errMsg,
	}
	if err := e.store.AppendHistory(ctx, history); err != nil {
		log.Ctx(ctx).Warn().Err(err).Msg("failed to record deploy history")
	}
}

func generateID(prefix string) string {
	b := make([]byte, 6)
	rand.Read(b)
	return prefix + "-" + hex.EncodeToString(b)
}

// runtimeFromConfig extracts the runtime block from the deploy config map,
// or returns the explicit "no durable runtime" value. Manifest
// generation reads inst.Runtime.Engine (see tapeRuntimeManifests).
//
// Config shape:
//
//	runtime:
//	  engine: tape
//	  durable: true
//	  store: { type: alloydb, secret_ref: tape-store-url }
//	  reactors: { recovery: true, reconciler: true, ... }
//	  outbox: { sink: pubsub, topic: aiplex-tape-events }
func runtimeFromConfig(config map[string]any) models.RuntimeConfig {
	raw, ok := config["runtime"].(map[string]any)
	if !ok {
		return models.NoneRuntime()
	}
	rc := models.RuntimeConfig{
		Engine:     models.RuntimeEngine(asString(raw["engine"])),
		Durable:    asBool(raw["durable"]),
		Replayable: asBool(raw["replayable"]),
	}
	if rc.Engine == "" {
		rc.Engine = models.RuntimeEngineNone
	}
	if s, ok := raw["store"].(map[string]any); ok {
		rc.Store = models.RuntimeStoreConfig{
			Type:      models.RuntimeStoreType(asString(s["type"])),
			SecretRef: asString(s["secret_ref"]),
		}
	}
	if r, ok := raw["reactors"].(map[string]any); ok {
		rc.Reactors = models.RuntimeReactorsConfig{
			Recovery:     asBool(r["recovery"]),
			Reconciler:   asBool(r["reconciler"]),
			Timers:       asBool(r["timers"]),
			Outbox:       asBool(r["outbox"]),
			Compensation: asBool(r["compensation"]),
		}
	}
	if o, ok := raw["outbox"].(map[string]any); ok {
		rc.Outbox = models.RuntimeOutboxConfig{
			Sink:  models.RuntimeOutboxSink(asString(o["sink"])),
			Topic: asString(o["topic"]),
		}
	}
	// retention windows for the compactor + purge reactor.
	// Map int fields tolerantly — YAML decoded via map[string]any
	// surfaces ints as either int or float64 depending on parser.
	if rt, ok := raw["retention"].(map[string]any); ok {
		rc.Retention = models.RuntimeRetention{
			HotDays:          asInt(rt["hot_days"]),
			CompactAfterDays: asInt(rt["compact_after_days"]),
			DeleteAfterDays:  asInt(rt["delete_after_days"]),
			DeleteProjection: asBool(rt["delete_projection"]),
		}
	}
	if rc.Engine == models.RuntimeEngineTape {
		rc.Retention = models.NormaliseRetention(rc.Retention)
	}
	return rc
}

func asInt(v any) int {
	switch t := v.(type) {
	case int:
		return t
	case int32:
		return int(t)
	case int64:
		return int(t)
	case float64:
		return int(t)
	case string:
		var n int
		_, _ = fmt.Sscanf(t, "%d", &n)
		return n
	}
	return 0
}

func asString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func asBool(v any) bool {
	if b, ok := v.(bool); ok {
		return b
	}
	return false
}

// checkRuntimeMutation enforces that runtime config is
// immutable on the natural key (plane, template, display_name). If an
// existing instance matches and its persisted Runtime differs from the
// incoming spec, refuse with ErrRuntimeMutation. `force_runtime_change:
// true` in the config map bypasses for ops escape hatches.
func (e *Engine) checkRuntimeMutation(ctx context.Context, plane models.Plane, templateID, displayName string, config map[string]any) error {
	if force, _ := config["force_runtime_change"].(bool); force {
		return nil
	}
	existing, err := e.store.ListInstances(ctx, plane)
	if err != nil {
		return fmt.Errorf("resolve existing runtime configuration: %w", err)
	}
	want := runtimeFromConfig(config)
	for _, inst := range existing {
		if inst.TemplateID != templateID {
			continue
		}
		if inst.DisplayName != displayName {
			continue
		}
		if inst.Status == models.StatusTerminated || inst.Status == models.StatusFailed {
			continue
		}
		if runtimeEqual(inst.Runtime, want) {
			return nil
		}
		return fmt.Errorf("%w (instance %q already deployed with engine=%q; want engine=%q)",
			ErrRuntimeMutation, inst.ID, inst.Runtime.Engine, want.Engine)
	}
	return nil
}

// runtimeEqual compares two RuntimeConfig values for deploy-intent
// equality. Slice and map fields use the loose definition: same keys
// and same values, order-independent for reactors / outbox / store.
func runtimeEqual(a, b models.RuntimeConfig) bool {
	if a.Engine != b.Engine || a.Durable != b.Durable || a.Replayable != b.Replayable {
		return false
	}
	if a.Store != b.Store {
		return false
	}
	if a.Reactors != b.Reactors {
		return false
	}
	if a.Outbox != b.Outbox {
		return false
	}
	if a.Engine == models.RuntimeEngineTape {
		return models.NormaliseRetention(a.Retention) == models.NormaliseRetention(b.Retention)
	}
	return a.Retention == b.Retention
}
