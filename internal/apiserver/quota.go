package apiserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/rs/zerolog/log"
	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/modules"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
)

type quotaDeploymentFile struct {
	MembershipAuthority *membershipDeploymentConfig `json:"membership_authority,omitempty"`
	Scheduling          []quotaSchedulingDeployment `json:"scheduling,omitempty"`
	Administration      api.QuotaAdminOptions       `json:"administration,omitempty"`
	Version             string                      `json:"version"`
	Host                api.QuotaHostConfig         `json:"host"`
	ProviderLimits      []providerLimitEvidence     `json:"provider_limits,omitempty"`
	Actors              []quotaplex.Subject         `json:"actors,omitempty"`
	RecoveryInterval    string                      `json:"recovery_interval,omitempty"`
	// UnknownWarnAfter is the age after which an attempt still in the
	// unknown state is logged as a warning. Go duration, 1m to 720h.
	UnknownWarnAfter string `json:"unknown_warn_after,omitempty"`
	// ClientDisconnectSettleAfter optionally settles client-disconnected
	// unknown attempts from observed usage after this grace window (1m to 720h).
	ClientDisconnectSettleAfter string `json:"client_disconnect_settle_after,omitempty"`
	// UnknownAutoExpireAfter optionally settles non-batch unknown attempts
	// from observed usage after this grace window (1m to 720h).
	UnknownAutoExpireAfter string `json:"unknown_auto_expire_after,omitempty"`
}

// defaultUnknownWarnAfter is the documented default of unknown_warn_after.
const defaultUnknownWarnAfter = time.Hour

func firestoreConfiguration(cfg *config.Config) (string, string) {
	project, database := cfg.GCPProject, cfg.FirestoreDB
	if project == "" {
		project = os.Getenv("GCP_PROJECT_ID")
	}
	if project == "" {
		project = os.Getenv("FIRESTORE_PROJECT_ID")
	}
	if _, canonical := os.LookupEnv("FIRESTORE_DATABASE"); !canonical && (database == "" || database == "(default)") {
		if legacy := os.Getenv("FIRESTORE_DATABASE_ID"); legacy != "" {
			database = legacy
		}
	}
	if database == "" {
		database = "(default)"
	}
	return project, database
}

// providerLimitEvidence is an operator attestation of provider-enforced limits,
// not a client request limit or tokenizer estimate. Production deployment must
// verify its source and the exact model/version/account/region before activation.
type providerLimitEvidence struct {
	CombinedTokenBounds   bool                     `json:"combined_token_bounds,omitempty"`
	OverrunFallback       *providerOverrunFallback `json:"overrun_fallback,omitempty"`
	ID                    string                   `json:"id"`
	TenantID              string                   `json:"tenant_id"`
	BindingID             string                   `json:"binding_id"`
	Provider              string                   `json:"provider"`
	Model                 string                   `json:"model"`
	ModelVersion          string                   `json:"model_version"`
	BillingAccount        string                   `json:"billing_account"`
	Region                string                   `json:"region"`
	InputCeiling          int64                    `json:"input_ceiling"`
	CombinedOutputCeiling int64                    `json:"combined_output_ceiling"`
	SourceRef             string                   `json:"source_ref"`
	IssuedAt              time.Time                `json:"issued_at"`
	ExpiresAt             time.Time                `json:"expires_at"`
}

// The same target and validity interval apply to both attestations.
// These full provider limits must hold even when the request cap does not.
type providerOverrunFallback struct {
	InputCeiling          int64  `json:"input_ceiling"`
	CombinedOutputCeiling int64  `json:"combined_output_ceiling"`
	SourceRef             string `json:"source_ref"`
}

// Local indexes compare the exact coordinates. The durable manifest still
// uses the original digest ordering to preserve configuration pins on upgrade.
type quotaTenantKey struct{ tenant, id string }

type declaredProviderLimits struct {
	entries       map[quotaTenantKey]providerLimitEvidence
	digest        string
	tenantDigests map[string]string
}

func quotaDigest(value any) string {
	raw, _ := json.Marshal(value)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
func quotaCoordinate(tenant, id string) string { return quotaDigest([]string{tenant, id}) }

func providerLimitRequiresBillingAccount(provider string) bool {
	return provider == "google" || provider == modelapi.ProviderBusinessAICode
}

func providerLimitRequiresRegion(provider string) bool {
	return provider == "google" || provider == "bedrock" || provider == modelapi.ProviderBusinessAICode
}

func newDeclaredProviderLimits(entries []providerLimitEvidence, now time.Time) (*declaredProviderLimits, error) {
	if len(entries) > 256 {
		return nil, fmt.Errorf("too many provider limit attestations")
	}
	copy := append([]providerLimitEvidence(nil), entries...)
	sort.Slice(copy, func(i, j int) bool {
		return quotaCoordinate(copy[i].TenantID, copy[i].BindingID) < quotaCoordinate(copy[j].TenantID, copy[j].BindingID)
	})
	a := &declaredProviderLimits{entries: map[quotaTenantKey]providerLimitEvidence{}, digest: quotaDigest(copy), tenantDigests: map[string]string{}}
	byTenant := map[string][]providerLimitEvidence{}
	for _, e := range copy {
		for _, v := range []string{e.ID, e.TenantID, e.BindingID, e.Provider, e.Model, e.ModelVersion, e.SourceRef} {
			if strings.TrimSpace(v) == "" || strings.TrimSpace(v) != v || len(v) > 4096 || strings.ContainsAny(v, "\x00\r\n") {
				return nil, fmt.Errorf("provider limits require bounded exact provenance coordinates")
			}
		}
		for _, opt := range []struct {
			val string
			req bool
		}{
			{e.BillingAccount, providerLimitRequiresBillingAccount(e.Provider)},
			{e.Region, providerLimitRequiresRegion(e.Provider)},
		} {
			if opt.req && strings.TrimSpace(opt.val) == "" {
				return nil, fmt.Errorf("provider limits require bounded exact provenance coordinates")
			}
			if opt.val != "" && (strings.TrimSpace(opt.val) != opt.val || len(opt.val) > 4096 || strings.ContainsAny(opt.val, "\x00\r\n")) {
				return nil, fmt.Errorf("provider limits require bounded exact provenance coordinates")
			}
		}
		if e.InputCeiling <= 0 || e.CombinedOutputCeiling < 0 || e.IssuedAt.IsZero() || e.IssuedAt.After(now) || !e.ExpiresAt.After(e.IssuedAt) {
			return nil, fmt.Errorf("provider limit evidence has invalid ceilings or validity interval")
		}
		if (e.CombinedTokenBounds || e.OverrunFallback != nil) && (e.Provider != modelapi.ProviderBusinessAICode || e.CombinedOutputCeiling == 0) {
			return nil, fmt.Errorf("combined token bounds and overrun fallback require Business AI Code text limits")
		}
		if f := e.OverrunFallback; f != nil {
			if f.InputCeiling < e.InputCeiling || f.CombinedOutputCeiling < e.CombinedOutputCeiling || f.SourceRef == "" || f.SourceRef == e.SourceRef || strings.TrimSpace(f.SourceRef) != f.SourceRef || len(f.SourceRef) > 4096 || strings.ContainsAny(f.SourceRef, "\x00\r\n") {
				return nil, fmt.Errorf("overrun fallback requires independent provenance and full provider ceilings at least as large as the primary limits")
			}
			frozen := *f
			e.OverrunFallback = &frozen
		}
		key := quotaTenantKey{e.TenantID, e.BindingID}
		if _, ok := a.entries[key]; ok {
			return nil, fmt.Errorf("duplicate provider limit binding")
		}
		a.entries[key] = e
		byTenant[e.TenantID] = append(byTenant[e.TenantID], e)
	}
	for tenant, ordered := range byTenant {
		a.tenantDigests[tenant] = quotaDigest(ordered)
	}
	return a, nil
}

// Keep the original sorted manifest for exact verification of pre-upgrade
// heads. A renewal pins only the affected tenant's evidence going forward.
func (a *declaredProviderLimits) ConfigurationDigest() string { return a.digest }
func (a *declaredProviderLimits) TenantConfigurationDigest(tenant string) string {
	if d, ok := a.tenantDigests[tenant]; ok {
		return d
	}
	return quotaDigest([]providerLimitEvidence(nil))
}

func (e providerLimitEvidence) coversTarget(model string, target quotaplex.Target, at time.Time) bool {
	return !at.Before(e.IssuedAt) && at.Before(e.ExpiresAt) && model == e.Model &&
		target.Provider == e.Provider && target.ModelVersion == e.ModelVersion &&
		target.BillingAccount == e.BillingAccount && target.Region == e.Region
}

func (a *declaredProviderLimits) Bounds(ctx context.Context, r api.QuotaBoundsRequest) (api.QuotaBoundsProof, error) {
	if err := ctx.Err(); err != nil {
		return api.QuotaBoundsProof{}, err
	}
	e, ok := a.entries[quotaTenantKey{r.TenantID, r.BindingID}]
	outputCovered := (e.CombinedOutputCeiling == 0 && r.RequestedOutput == 0) || (e.CombinedOutputCeiling > 0 && r.RequestedOutput > 0 && r.RequestedOutput <= e.CombinedOutputCeiling)
	if !ok || !e.coversTarget(r.Model, r.Target, r.At) || !outputCovered {
		return api.QuotaBoundsProof{}, fmt.Errorf("current provider-enforced limit evidence does not cover this target")
	}
	var native map[string]int64
	if r.RequestedOutput == 0 {
		native = map[string]int64{"input_tokens": e.InputCeiling, "output_tokens": 0}
	} else {
		native = map[string]int64{"uncached_input_tokens": e.InputCeiling, "cached_tokens": e.InputCeiling, "output_tokens": r.RequestedOutput, "thought_tokens": r.RequestedOutput}
	}
	proof := api.QuotaBoundsProof{CombinedTokenBounds: e.CombinedTokenBounds, NativeBounds: native, EvidenceRef: e.ID + ":" + quotaDigest(e), ExpiresAt: e.ExpiresAt, ConfigurationDigest: r.Target.ConfigurationDigest, ModelVersion: e.ModelVersion}
	if f := e.OverrunFallback; f != nil {
		proof.FallbackInput, proof.FallbackOutput = f.InputCeiling, f.CombinedOutputCeiling
	}
	return proof, nil
}

// Simulation supplies a binding with the saved connection's resolved billing
// target. Admission and dispatch still validate the actual request.
func (a *declaredProviderLimits) CoversBinding(b api.QuotaBinding, at time.Time) bool {
	e, ok := a.entries[quotaTenantKey{b.TenantID, b.ID}]
	target := quotaplex.Target{Provider: b.Provider, ModelVersion: b.ModelVersion, BillingAccount: b.BillingAccount, Region: b.Region}
	return ok && e.coversTarget(b.Model, target, at) && e.CombinedOutputCeiling > 0
}

type configuredActorMembership struct {
	actors map[quotaTenantKey]quotaplex.Subject
}

func newConfiguredActorMembership(subjects []quotaplex.Subject, now time.Time) (*configuredActorMembership, error) {
	if len(subjects) > 1024 {
		return nil, fmt.Errorf("too many configured actor snapshots")
	}
	a := &configuredActorMembership{actors: map[quotaTenantKey]quotaplex.Subject{}}
	for _, s := range subjects {
		m := s.Membership
		if s.Kind != "agent" || s.ID != m.SubjectID || quotaplex.ValidateStoreCoordinate(m.TenantID, "actor", s.ID) != nil || quotaplex.ValidateStoreCoordinate(m.TenantID, m.Ref.ID, m.Ref.Version) != nil || m.IssuedAt.IsZero() || m.IssuedAt.After(now) || !m.ExpiresAt.After(now) || !m.ExpiresAt.After(m.IssuedAt) || m.Groups == nil || len(m.Groups) > 1024 {
			return nil, fmt.Errorf("independent actor membership evidence is invalid or expired")
		}
		seen := make(map[quotaplex.GroupRef]bool, len(m.Groups))
		for _, g := range m.Groups {
			if quotaplex.ValidateStoreCoordinate(m.TenantID, g.Source, g.ID) != nil || seen[g] {
				return nil, fmt.Errorf("actor groups require unique source-qualified identities")
			}
			seen[g] = true
		}
		key := quotaTenantKey{m.TenantID, s.ID}
		if _, exists := a.actors[key]; exists {
			return nil, fmt.Errorf("duplicate actor membership snapshot")
		}
		s.Membership.Groups = append([]quotaplex.GroupRef{}, s.Membership.Groups...)
		a.actors[key] = s
	}
	return a, nil
}
func (a *configuredActorMembership) ResolveActor(ctx context.Context, tenant, id string, now time.Time) (quotaplex.Subject, error) {
	if err := ctx.Err(); err != nil {
		return quotaplex.Subject{}, err
	}
	s, ok := a.actors[quotaTenantKey{tenant, id}]
	if !ok || s.Membership.IssuedAt.After(now) || !s.Membership.ExpiresAt.After(now) {
		return quotaplex.Subject{}, fmt.Errorf("independent actor membership unavailable")
	}
	s.Membership.Groups = append([]quotaplex.GroupRef{}, s.Membership.Groups...)
	return s, nil
}

func loadQuotaFile(filename string) (quotaDeploymentFile, error) {
	var cfg quotaDeploymentFile
	f, err := os.Open(filename)
	if err != nil {
		return cfg, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, (4<<20)+1))
	if err != nil || len(raw) > 4<<20 {
		return cfg, fmt.Errorf("quota configuration exceeds its 4MiB bound")
	}
	if err = validateQuotaJSON(raw); err != nil {
		return cfg, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&cfg); err != nil {
		return cfg, fmt.Errorf("invalid quota configuration: %w", err)
	}
	if err = decoder.Decode(new(any)); err != io.EOF {
		return cfg, fmt.Errorf("trailing quota configuration")
	}
	if cfg.Version != quotaplex.Version {
		return cfg, fmt.Errorf("unsupported quota configuration version")
	}
	return cfg, nil
}

func validateQuotaJSON(raw []byte) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	remaining := 100000
	var value func(int) error
	value = func(depth int) error {
		remaining--
		if depth > 32 || remaining < 0 {
			return fmt.Errorf("quota configuration exceeds complexity bound")
		}
		token, err := d.Token()
		if err != nil {
			return fmt.Errorf("invalid quota JSON")
		}
		delim, nested := token.(json.Delim)
		if !nested {
			return nil
		}
		switch delim {
		case '{':
			keys := map[string]bool{}
			for d.More() {
				key, err := d.Token()
				name, ok := key.(string)
				if err != nil || !ok {
					return fmt.Errorf("invalid quota object")
				}
				canonical := strings.ToLower(name)
				if keys[canonical] {
					return fmt.Errorf("duplicate quota JSON key")
				}
				keys[canonical] = true
				if err = value(depth + 1); err != nil {
					return err
				}
			}
			end, err := d.Token()
			if err != nil || end != json.Delim('}') {
				return fmt.Errorf("invalid quota object")
			}
		case '[':
			for d.More() {
				if err = value(depth + 1); err != nil {
					return err
				}
			}
			end, err := d.Token()
			if err != nil || end != json.Delim(']') {
				return fmt.Errorf("invalid quota array")
			}
		default:
			return fmt.Errorf("invalid quota JSON")
		}
		return nil
	}
	if err := value(0); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return fmt.Errorf("trailing quota JSON")
	}
	return nil
}

type quotaRecoveryRunner interface {
	RunOnce(context.Context, quotaplex.RecoveryPage) (quotaplex.RecoveryReport, error)
	RecoverAttempts(context.Context, quotaplex.RecoveryPage) (quotaplex.RecoveryReport, error)
	ReconcileLoans(context.Context, quotaplex.RecoveryPage) (quotaplex.RecoveryReport, error)
	ReconcileOrganizationAllocations(context.Context, quotaplex.RecoveryPage) (quotaplex.RecoveryReport, error)
}
type quotaWorker struct {
	tenant   string
	recovery quotaRecoveryRunner
	cursors  [4]string
	// scan accumulates the unknown-attempt summary of the current attempts
	// scan across pages; broken records that a page of it failed. unknown is
	// the last complete scan (guarded by quotaRuntime.unknownMu).
	scan    *quotaplex.UnknownExposure
	broken  bool
	unknown *quotaplex.UnknownExposure
	// completedAt is when unknown was published (guarded by unknownMu).
	completedAt time.Time
	// Only the recovery loop writes these. Suppress identical warnings, never scans.
	lastWarning string
	warnedAt    time.Time
}
type quotaFailureWarnKey struct {
	tenant string
	kind   int
}

type quotaFailureWarnState struct {
	digest   string
	warnedAt time.Time
}

type quotaRuntime struct {
	limits          *declaredProviderLimits
	limitWarnings   map[quotaTenantKey]string
	alertSink       alerts.EventSink
	failureWarnings map[quotaFailureWarnKey]quotaFailureWarnState
	healthMu        sync.Mutex
	limitsEvaluated bool
	expiredLimits   int64
	expiringLimits  int64
	pendingFailures map[quotaFailureWarnKey]int64
	mu              sync.Mutex
	host            *api.QuotaHost
	workers         []quotaWorker
	interval        time.Duration
	cancel          context.CancelFunc
	done            chan struct{}
	running         bool
	administration  api.QuotaAdminOptions
	warnAfter       time.Duration
	unknownMu       sync.Mutex
	// clock is time.Now unless a test replaces it.
	clock func() time.Time
}

func (m *quotaRuntime) now() time.Time {
	if m.clock != nil {
		return m.clock()
	}
	return time.Now()
}

// lastCompleteScanAge is how long ago the tenant's figures were published,
// or "never". The caller holds no lock.
func (m *quotaRuntime) lastCompleteScanAge(w *quotaWorker) string {
	m.unknownMu.Lock()
	at := w.completedAt
	m.unknownMu.Unlock()
	if at.IsZero() {
		return "never"
	}
	return m.now().Sub(at).Round(time.Second).String()
}

func configureQuota(ctx context.Context, cfg *config.Config, store registry.Store, h *api.ConnectedHandler) (*quotaRuntime, error) {
	enabled := false
	for _, name := range cfg.EnabledModules {
		if name == "quotaplex" {
			enabled = true
		}
	}
	if !enabled {
		if cfg.QuotaFile != "" {
			return nil, fmt.Errorf("quota configuration requires the quotaplex module")
		}
		return nil, nil
	}
	if cfg.QuotaFile == "" {
		return nil, fmt.Errorf("quotaplex requires AIPLEX_QUOTA_FILE")
	}
	spec, err := loadQuotaFile(cfg.QuotaFile)
	if err != nil {
		return nil, err
	}
	interval := 5 * time.Second
	if spec.RecoveryInterval != "" {
		interval, err = time.ParseDuration(spec.RecoveryInterval)
		if err != nil || interval < time.Second || interval > time.Hour {
			return nil, fmt.Errorf("quota recovery interval must be between 1s and 1h")
		}
	}
	warnAfter := defaultUnknownWarnAfter
	if spec.UnknownWarnAfter != "" {
		warnAfter, err = time.ParseDuration(spec.UnknownWarnAfter)
		if err != nil || warnAfter < time.Minute || warnAfter > 720*time.Hour {
			return nil, fmt.Errorf("quota unknown_warn_after must be between 1m and 720h")
		}
	}
	disconnectAfter := cfg.QuotaClientDisconnectSettleAfter
	if disconnectAfter == 0 && spec.ClientDisconnectSettleAfter != "" {
		disconnectAfter, err = time.ParseDuration(spec.ClientDisconnectSettleAfter)
		if err != nil || disconnectAfter < time.Minute || disconnectAfter > 720*time.Hour {
			return nil, fmt.Errorf("quota client_disconnect_settle_after must be between 1m and 720h")
		}
	}
	unknownExpireAfter := cfg.QuotaUnknownAutoExpireAfter
	if unknownExpireAfter == 0 && spec.UnknownAutoExpireAfter != "" {
		unknownExpireAfter, err = time.ParseDuration(spec.UnknownAutoExpireAfter)
		if err != nil || unknownExpireAfter < time.Minute || unknownExpireAfter > 720*time.Hour {
			return nil, fmt.Errorf("quota unknown_auto_expire_after must be between 1m and 720h")
		}
	}
	var quotaStore quotaplex.Store
	if durable, ok := store.(interface{ QuotaStore() quotaplex.Store }); ok {
		quotaStore = durable.QuotaStore()
	} else if cfg.DevelopmentMode {
		quotaStore = quotaplex.NewMemoryStore()
	} else {
		return nil, fmt.Errorf("production quotaplex requires a shared durable quota store")
	}
	limits, err := newDeclaredProviderLimits(spec.ProviderLimits, time.Now())
	if err != nil {
		return nil, err
	}
	var actors api.QuotaActorResolver
	if len(spec.Actors) > 0 {
		actors, err = newConfiguredActorMembership(spec.Actors, time.Now())
		if err != nil {
			return nil, err
		}
	}
	var options []api.QuotaHostOption
	if h != nil && h.Alerts != nil {
		options = append(options, api.WithQuotaAlertSink(h.Alerts))
	}
	membershipResolver, err := configuredMembership(spec.MembershipAuthority, h, spec.Host.Tenants)
	if err != nil {
		return nil, err
	}
	if membershipResolver != nil {
		options = append(options, api.WithQuotaMembershipResolver(membershipResolver))
	}
	var scheduled *quotaScheduledAdmission
	if len(spec.Scheduling) > 0 {
		scheduled, err = newQuotaScheduledAdmission(spec.Scheduling)
		if err != nil {
			return nil, err
		}
		options = append(options, api.WithQuotaAdmissionController(scheduled))
	}
	host, err := api.NewQuotaHost(ctx, spec.Host, quotaStore, time.Now, actors, limits, options...)
	if err != nil {
		return nil, err
	}
	if scheduled != nil {
		if err = scheduled.initialize(ctx, host.Engines(), spec.Host.Tenants); err != nil {
			return nil, err
		}
	}
	var sink alerts.EventSink
	if h != nil {
		sink = h.Alerts
	}
	runtime := &quotaRuntime{host: host, limits: limits, alertSink: sink, interval: interval, administration: spec.Administration, warnAfter: warnAfter}
	engines := host.Engines()
	names := make([]string, 0, len(engines))
	for tenant := range engines {
		names = append(names, tenant)
	}
	sort.Strings(names)
	for _, tenant := range names {
		worker, err := quotaplex.NewRecovery(engines[tenant], nil)
		if err != nil {
			return nil, err
		}
		if disconnectAfter > 0 || unknownExpireAfter > 0 {
			worker.SetAutoResolution(disconnectAfter, unknownExpireAfter, telemetry.Metrics().RecordQuotaAutoReconciled)
		}
		runtime.workers = append(runtime.workers, quotaWorker{tenant: tenant, recovery: worker})
	}
	h.Quota = host
	h.QuotaDiagnostics = runtime.Diagnostics
	h.AttachBudgets()
	telemetry.Metrics().ObserveQuotaUnknown(runtime.unknownMetrics)
	telemetry.Metrics().ObserveQuotaHealth(runtime.healthMetrics)
	return runtime, nil
}

func (*quotaRuntime) Descriptor() modules.Descriptor { return quotaModuleDescriptor() }

// quotaModuleDescriptor remains discoverable when QuotaPlex is disabled; the
// presence of metadata does not register, configure, or mount the module.
func quotaModuleDescriptor() modules.Descriptor {
	return modules.Descriptor{
		Name: "quotaplex", Version: "0.3.0", ContractVersion: modules.ContractVersion,
		Capabilities: []string{"quota.managed-model", "quota.managed-tool", "quota.managed-agent", "quota.terminal-outbox", "quota.recovery", "quota.administration", "quota.scheduling"},
		Navigation:   []modules.Navigation{{Path: "/quotaplex", Title: "QuotaPlex"}},
		Dependencies: []modules.Dependency{{Name: "identity", ContractVersion: modules.ContractVersion}},
		APIPrefixes:  []string{"/api/v1/quota"},
		Commands: []modules.Command{
			{Name: "quota", Description: "Inspect attempts and administer quota policy"},
			{Name: "budgets", Description: "Manage team and project budgets"},
		},
	}
}
func (m *quotaRuntime) Start(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := m.host.Ready(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.running {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	workerCtx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	m.done = make(chan struct{})
	m.running = true
	go m.run(workerCtx, m.done)
	return nil
}
func (m *quotaRuntime) Ready(ctx context.Context) error {
	m.mu.Lock()
	running := m.running
	m.mu.Unlock()
	if !running {
		return fmt.Errorf("quotaplex runtime is not running")
	}
	return m.host.Ready(ctx)
}
func (m *quotaRuntime) Stop(ctx context.Context) error {
	m.mu.Lock()
	if !m.running {
		m.mu.Unlock()
		return nil
	}
	m.cancel()
	done := m.done
	m.mu.Unlock()
	select {
	case <-done:
		m.mu.Lock()
		if m.done == done {
			m.running = false
		}
		m.mu.Unlock()
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (m *quotaRuntime) run(ctx context.Context, done chan struct{}) {
	defer close(done)
	ticker := time.NewTicker(m.interval)
	defer ticker.Stop()
	for {
		m.pass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// A wall-clock boundary invalidates one attestation, never its manifest.
// This runs on the first recovery pass and across expiry on long-lived replicas.
func (m *quotaRuntime) warnLimitExpiry() {
	if m.limits == nil {
		return
	}
	now := m.now()
	var expired, expiring int64
	for key, e := range m.limits.entries {
		state := "expires soon"
		alertState := "expiring"
		if !now.Before(e.ExpiresAt) {
			state = "expired"
			alertState = "expired"
			expired++
		} else if e.ExpiresAt.Sub(now) <= 7*24*time.Hour {
			expiring++
		} else {
			continue
		}
		if m.limitWarnings[key] == state {
			continue
		}
		if m.limitWarnings == nil {
			m.limitWarnings = make(map[quotaTenantKey]string)
		}
		m.limitWarnings[key] = state
		api.EmitProviderLimitExpiryAlert(m.alertSink, e.TenantID, e.BindingID, alertState, e.ExpiresAt)
		log.Warn().Str("tenant", e.TenantID).Str("binding", e.BindingID).Time("expires_at", e.ExpiresAt.UTC()).
			Str("action", "Verify and renew provider_limits in a new policy revision.").Msg("provider limit evidence " + state)
	}
	m.healthMu.Lock()
	m.limitsEvaluated = true
	m.expiredLimits = expired
	m.expiringLimits = expiring
	m.healthMu.Unlock()
}

func (m *quotaRuntime) recordRecoveryFailures(tenant string, kind int, report quotaplex.RecoveryReport) {
	key := quotaFailureWarnKey{tenant: tenant, kind: kind}
	m.healthMu.Lock()
	if m.pendingFailures == nil {
		m.pendingFailures = make(map[quotaFailureWarnKey]int64)
	}
	if report.Failed <= 0 {
		delete(m.pendingFailures, key)
		m.healthMu.Unlock()
		delete(m.failureWarnings, key)
		return
	}
	m.pendingFailures[key] = int64(report.Failed)
	m.healthMu.Unlock()

	// RecoveryReport samples at most 16 failures. Only aggregate
	// known codes. Never log an event ID or provider evidence.
	versions := make(map[string]int)
	for _, failure := range report.Failures {
		switch failure.Code {
		case "model_version_mismatch", "model_version_missing":
			versions[failure.Code]++
		}
	}
	digest := quotaDigest(struct {
		Failed   int            `json:"failed"`
		Versions map[string]int `json:"versions,omitempty"`
	}{Failed: report.Failed, Versions: versions})
	now := m.now()
	if prev, ok := m.failureWarnings[key]; ok && prev.digest == digest && !now.Before(prev.warnedAt) && now.Sub(prev.warnedAt) < time.Hour {
		return
	}
	if m.failureWarnings == nil {
		m.failureWarnings = make(map[quotaFailureWarnKey]quotaFailureWarnState)
	}
	m.failureWarnings[key] = quotaFailureWarnState{digest: digest, warnedAt: now}
	warn := log.Warn().Str("tenant", tenant).Int("kind", kind).Int("failed", report.Failed)
	if len(versions) > 0 {
		warn.Interface("sampled_version_failures", versions).
			Str("action", "Run aiplex quota inventory terminal-work and compare model_version with provider evidence. Keep holds pending review and do not replay provider calls.")
	}
	warn.Msg("quota recovery has pending failures")
}

func (m *quotaRuntime) healthMetrics() (telemetry.QuotaHealth, bool) {
	if m == nil {
		return telemetry.QuotaHealth{}, false
	}
	now := m.now()
	var expired, expiring int64
	if m.limits != nil {
		for _, e := range m.limits.entries {
			if !now.Before(e.ExpiresAt) {
				expired++
			} else if e.ExpiresAt.Sub(now) <= 7*24*time.Hour {
				expiring++
			}
		}
	}
	m.healthMu.Lock()
	var pending int64
	for _, n := range m.pendingFailures {
		pending += n
	}
	m.healthMu.Unlock()
	return telemetry.QuotaHealth{
		ExpiredProviderLimits:   expired,
		ExpiringProviderLimits:  expiring,
		PendingRecoveryFailures: pending,
	}, true
}

// Diagnostics returns tenant-scoped quota operational warnings for
// GET /api/v1/overview/diagnostics and aiplex doctor.
func (m *quotaRuntime) Diagnostics(ctx context.Context, tenant string) ([]api.OperatorWarning, error) {
	if m == nil || tenant == "" {
		return nil, nil
	}
	var out []api.OperatorWarning
	out = append(out, m.providerLimitDiagnostics(tenant)...)
	quarantineWarnings, err := m.quarantineDiagnostics(ctx, tenant)
	if err != nil {
		return nil, err
	}
	out = append(out, quarantineWarnings...)
	out = append(out, m.unknownAndFailureDiagnostics(ctx, tenant)...)
	return out, nil
}

func (m *quotaRuntime) providerLimitDiagnostics(tenant string) []api.OperatorWarning {
	if m.limits == nil {
		return nil
	}
	now := m.now()
	var entries []providerLimitEvidence
	for _, e := range m.limits.entries {
		if e.TenantID == tenant {
			entries = append(entries, e)
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].BindingID < entries[j].BindingID })
	var out []api.OperatorWarning
	for _, e := range entries {
		exp := e.ExpiresAt.UTC().Format(time.RFC3339)
		if !now.Before(e.ExpiresAt) {
			out = append(out, api.OperatorWarning{
				Code:        "QUOTA_PROVIDER_LIMIT_EXPIRED",
				Severity:    "warning",
				Message:     fmt.Sprintf("provider_limits attestation %q for binding %q expired at %s; quota admission for this binding fails closed until renewed.", e.ID, e.BindingID, exp),
				Remediation: "Verify provider limits and activate renewed provider_limits in a new policy revision.",
			})
		} else if e.ExpiresAt.Sub(now) <= 7*24*time.Hour {
			out = append(out, api.OperatorWarning{
				Code:        "QUOTA_PROVIDER_LIMIT_EXPIRING",
				Severity:    "warning",
				Message:     fmt.Sprintf("provider_limits attestation %q for binding %q expires at %s.", e.ID, e.BindingID, exp),
				Remediation: "Verify and renew provider_limits in a new policy revision before expiry.",
			})
		}
	}
	return out
}

func (m *quotaRuntime) quarantineDiagnostics(ctx context.Context, tenant string) ([]api.OperatorWarning, error) {
	if m.host == nil {
		return nil, nil
	}
	items, err := m.host.ListActiveQuarantines(ctx, tenant)
	if err != nil {
		return nil, err
	}
	sort.Slice(items, func(i, j int) bool { return items[i].BindingID < items[j].BindingID })
	out := make([]api.OperatorWarning, 0, len(items))
	for _, q := range items {
		if q.State == "using_full_provider_limits" {
			out = append(out, api.OperatorWarning{
				Code:        "QUOTA_BINDING_FALLBACK",
				Severity:    "warning",
				Message:     fmt.Sprintf("Quota binding %q fell back to full provider limits (%s) at %s; per-call reservations are larger until a new policy revision is activated.", q.BindingID, q.Reason, q.At.UTC().Format(time.RFC3339)),
				Remediation: "Verify provider limits and activate updated provider_limits in a new policy revision.",
			})
			continue
		}
		detail := q.Reason
		if q.ObservedModelVersion != "" {
			detail = fmt.Sprintf("%s; observed model_version %q", q.Reason, q.ObservedModelVersion)
		}
		out = append(out, api.OperatorWarning{
			Code:        "QUOTA_BINDING_QUARANTINED",
			Severity:    "warning",
			Message:     fmt.Sprintf("Quota binding %q is quarantined (%s) since %s; calls through this binding fail closed.", q.BindingID, detail, q.At.UTC().Format(time.RFC3339)),
			Remediation: "Verify provider evidence and activate corrected provider_limits or model_version in a new policy revision.",
		})
	}
	return out, nil
}

func (m *quotaRuntime) unknownAndFailureDiagnostics(ctx context.Context, tenant string) []api.OperatorWarning {
	var out []api.OperatorWarning
	var scan *quotaplex.UnknownExposure
	m.unknownMu.Lock()
	for i := range m.workers {
		if m.workers[i].tenant == tenant && m.workers[i].unknown != nil {
			cp := *m.workers[i].unknown
			scan = &cp
			break
		}
	}
	m.unknownMu.Unlock()
	if scan != nil {
		age, known := scan.OldestAge()
		if scan.Attempts > 0 && (!known || age > m.warnAfter) {
			oldest := "unknown"
			if known {
				oldest = age.Round(time.Second).String()
			}
			out = append(out, api.OperatorWarning{
				Code:        "QUOTA_UNKNOWN_ATTEMPTS_AGING",
				Severity:    "warning",
				Message:     fmt.Sprintf("%d quota attempt(s) remain in the unknown state holding budget (oldest age: %s, threshold: %s).", scan.Attempts, oldest, m.warnAfter),
				Remediation: fmt.Sprintf("Run aiplex quota inventory attempts --older-than %s and reconcile resolved attempts.", m.warnAfter),
			})
		}
	} else if m.host != nil {
		if engine := m.host.Engines()[tenant]; engine != nil {
			if page, err := engine.InventoryUnknown(ctx, tenant, m.warnAfter, "", 20); err == nil && len(page.Records) > 0 {
				suffix := ""
				if !page.Done {
					suffix = "+"
				}
				out = append(out, api.OperatorWarning{
					Code:        "QUOTA_UNKNOWN_ATTEMPTS_AGING",
					Severity:    "warning",
					Message:     fmt.Sprintf("%d%s quota attempt(s) in the unknown state exceed %s and continue holding budget.", len(page.Records), suffix, m.warnAfter),
					Remediation: fmt.Sprintf("Run aiplex quota inventory attempts --older-than %s and reconcile resolved attempts.", m.warnAfter),
				})
			}
		}
	}
	m.healthMu.Lock()
	var pending int64
	for key, count := range m.pendingFailures {
		if key.tenant == tenant {
			pending += count
		}
	}
	m.healthMu.Unlock()
	if pending > 0 {
		out = append(out, api.OperatorWarning{
			Code:        "QUOTA_RECOVERY_PENDING_FAILURES",
			Severity:    "warning",
			Message:     fmt.Sprintf("Quota recovery reported %d pending failure(s) for tenant %q.", pending, tenant),
			Remediation: "Run aiplex quota inventory terminal-work to inspect stuck terminal settlements.",
		})
	}
	return out
}

func (m *quotaRuntime) pass(ctx context.Context) {
	m.warnLimitExpiry()
	for i := range m.workers {
		w := &m.workers[i]
		operations := []func(context.Context, quotaplex.RecoveryPage) (quotaplex.RecoveryReport, error){w.recovery.RunOnce, w.recovery.RecoverAttempts, w.recovery.ReconcileLoans, w.recovery.ReconcileOrganizationAllocations}
		for kind, operation := range operations {
			if ctx.Err() != nil {
				return
			}
			bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
			report, err := operation(bounded, quotaplex.RecoveryPage{TenantID: w.tenant, AfterID: w.cursors[kind], Limit: 32})
			cancel()
			if report.Done {
				w.cursors[kind] = ""
			} else if report.Scanned > 0 && report.NextAfterID != "" && quotaplex.ValidateStoreCoordinate(w.tenant, "checkpoint", report.NextAfterID) == nil {
				w.cursors[kind] = report.NextAfterID
			}
			if kind == 1 {
				m.observeUnknown(w, report, err)
			}
			m.recordRecoveryFailures(w.tenant, kind, report)
			if err != nil {
				log.Error().Str("tenant", w.tenant).Int("kind", kind).Msg("quota recovery pass failed")
			}
		}
	}
}

// observeUnknown accumulates one attempts page into the tenant's scan. When
// the scan completes it becomes the tenant's published summary and, if the
// oldest unknown attempt is older than warnAfter (or its age or some records
// cannot be read), warn on changes and at least hourly while it persists.
// Do not publish incomplete scans. They could understate the exposure.
func (m *quotaRuntime) observeUnknown(w *quotaWorker, report quotaplex.RecoveryReport, err error) {
	if err != nil || report.Unknown == nil {
		w.broken = true
		// One warning per failed page, that is at most one per tenant and
		// pass, so a scan that never completes is not silent.
		log.Warn().Str("tenant", w.tenant).Str("last_complete_scan", m.lastCompleteScanAge(w)).Msg("quota unknown-attempt scan page failed; the published figures are from the last complete scan")
	} else if w.scan == nil {
		summary := *report.Unknown
		w.scan = &summary
	} else {
		w.scan.Merge(*report.Unknown)
	}
	if !report.Done {
		return
	}
	scan, broken := w.scan, w.broken
	w.scan, w.broken = nil, false
	if broken || scan == nil {
		if err == nil && report.Unknown != nil {
			log.Warn().Str("tenant", w.tenant).Str("last_complete_scan", m.lastCompleteScanAge(w)).Msg("quota unknown-attempt scan did not complete; the previous summary is kept")
		}
		return
	}
	m.unknownMu.Lock()
	w.unknown, w.completedAt = scan, m.now()
	m.unknownMu.Unlock()
	age, known := scan.OldestAge()
	if (scan.Attempts > 0 && (!known || age > m.warnAfter)) || scan.Unreadable > 0 {
		snapshot := *scan
		snapshot.AsOf = time.Time{}
		signature := quotaDigest(snapshot)
		now := m.now()
		if signature == w.lastWarning && !now.Before(w.warnedAt) && now.Sub(w.warnedAt) < time.Hour {
			return
		}
		w.lastWarning, w.warnedAt = signature, now
	} else {
		w.lastWarning = ""
	}
	switch {
	case scan.Attempts > 0 && (!known || age > m.warnAfter):
		oldest := "unknown"
		if known {
			oldest = age.Round(time.Second).String()
		}
		exposure := make([]string, 0, len(scan.Exposure))
		for _, e := range scan.Exposure {
			exposure = append(exposure, e.String())
		}
		log.Warn().Str("tenant", w.tenant).Int("attempts", scan.Attempts).Str("oldest_age", oldest).Str("threshold", m.warnAfter.String()).Int("undated", scan.UndatedAttempts).Int("unreadable", scan.Unreadable).Bool("exposure_complete", scan.Complete()).Strs("exposure", exposure).Msg("quota attempts in the unknown state are older than the warning threshold and still hold budget")
	case scan.Unreadable > 0:
		log.Warn().Str("tenant", w.tenant).Int("unreadable", scan.Unreadable).Int("attempts", scan.Attempts).Msg("quota attempt records could not be read; unknown attempts and their exposure may be understated")
	}
}

// unknownMetrics sums the last complete scan of every tenant. It reports
// nothing until every tenant has completed one, so a missing tenant is never
// shown as zero.
func (m *quotaRuntime) unknownMetrics() (telemetry.QuotaUnknown, bool) {
	m.unknownMu.Lock()
	defer m.unknownMu.Unlock()
	if len(m.workers) == 0 {
		return telemetry.QuotaUnknown{}, false
	}
	var total quotaplex.UnknownExposure
	for i := range m.workers {
		if m.workers[i].unknown == nil {
			return telemetry.QuotaUnknown{}, false
		}
		total.Merge(*m.workers[i].unknown)
	}
	out := telemetry.QuotaUnknown{Attempts: int64(total.Attempts), Undated: int64(total.UndatedAttempts), Unreadable: int64(total.Unreadable)}
	// Each tenant's age is taken at its own scan; the oldest is the largest.
	for i := range m.workers {
		if age, ok := m.workers[i].unknown.OldestAge(); ok && age > out.OldestAge {
			out.OldestAge = age
		}
	}
	out.OldestAgeKnown = total.Attempts > 0 && total.UndatedAttempts == 0
	// The stalest tenant decides how old the figures are.
	now := m.now()
	for i := range m.workers {
		if age := now.Sub(m.workers[i].completedAt); age > out.ScanAge {
			out.ScanAge = age
		}
	}
	for _, e := range total.Exposure {
		known := int64(e.Attempts - e.UncomputedAttempts)
		if known == 0 && e.KnownPart > 0 {
			// A flagged cost can carry a known lower bound (see attemptExposure).
			known = 1
		}
		out.Exposure = append(out.Exposure, telemetry.QuotaExposure{Meter: e.MeterID, Unit: e.Unit, Currency: e.Currency, Scale: int(e.Scale), KnownPart: e.KnownPart, KnownAttempts: known, Complete: e.Quantity != nil, Uncomputed: int64(e.UncomputedAttempts)})
	}
	return out, true
}

func (m *quotaRuntime) mount(r chi.Router, h *api.ConnectedHandler) {
	h.MountQuotaAdministrationWithOptions(r, m.administration)
	r.Get("/quota/attempts/{id}", func(w http.ResponseWriter, r *http.Request) {
		tenant, err := h.Tenant(r)
		if err != nil || tenant == "" {
			api.Error(w, r, 403, "TENANT_REQUIRED", "verified tenant required")
			return
		}
		attempt, status, code := m.visibleAttempt(h, r, tenant, chi.URLParam(r, "id"))
		if status != http.StatusOK {
			message := "quota attempt unavailable"
			if status == http.StatusUnauthorized {
				message = "verified identity required"
			}
			api.Error(w, r, status, code, message)
			return
		}
		api.JSON(w, 200, attempt)
	})
}

// visibleAttempt enforces the same self/actor or tenant grant check for direct reads and explanations.
func (m *quotaRuntime) visibleAttempt(h *api.ConnectedHandler, r *http.Request, tenant, id string) (quotaplex.AttemptInfo, int, string) {
	var empty quotaplex.AttemptInfo
	identity := api.GetWIFIdentity(r.Context())
	if identity == nil {
		return empty, 401, "IDENTITY_REQUIRED"
	}
	engine := m.host.Engines()[tenant]
	if engine == nil {
		return empty, 404, "NOT_FOUND"
	}
	attempt, err := engine.GetAttempt(r.Context(), tenant, id)
	if errors.Is(err, quotaplex.ErrNotFound) {
		return empty, 404, "QUOTA_ATTEMPT_UNAVAILABLE"
	}
	if err != nil {
		return empty, 503, "QUOTA_ATTEMPT_UNAVAILABLE"
	}
	own := attempt.Demand.Context.PrincipalID == identity.PrincipalID || (identity.ActorID != "" && attempt.Demand.Context.ActorID == identity.ActorID)
	if !own && h.AuthorizeCurrent(r, "aiplex:quota:read") != nil {
		return empty, 404, "NOT_FOUND"
	}
	return attempt, 200, ""
}
