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
	"github.com/vamsiramakrishnan/aiplex/pkg/accounting"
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

type quotaRuntime struct {
	limits         *declaredProviderLimits
	limitWarnings  map[quotaTenantKey]string
	alertSink      alerts.EventSink
	mu             sync.Mutex
	host           *api.QuotaHost
	replica        *quotaplex.Replica
	workers        []quotaWorker
	interval       time.Duration
	cancel         context.CancelFunc
	done           chan struct{}
	running        bool
	administration api.QuotaAdminOptions
	warnAfter      time.Duration
	figuresMu      sync.Mutex
	// clock is time.Now unless a test replaces it.
	clock func() time.Time
}

func (m *quotaRuntime) now() time.Time {
	if m.clock != nil {
		return m.clock()
	}
	return time.Now()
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
	name, err := os.Hostname()
	if err != nil {
		name = "unknown"
	}
	replica, err := quotaplex.NewReplica(quotaStore, name)
	if err != nil {
		return nil, err
	}
	options = append(options, api.WithQuotaReplica(replica.ID()))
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
	runtime := &quotaRuntime{host: host, replica: replica, limits: limits, alertSink: sink, interval: interval, administration: spec.Administration, warnAfter: warnAfter}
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
	// The other replicas would take the calls of an unregistered one for lost.
	if _, err := m.replica.Renew(ctx); err != nil {
		return fmt.Errorf("register quota replica: %w", err)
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
	case <-ctx.Done():
		return ctx.Err()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.done != done || !m.running {
		return nil
	}
	m.running = false
	// Calls that are still open now end with the process. The other replicas would
	// find out by themselves, only later.
	if err := m.replica.Leave(ctx); err != nil {
		log.Warn().Str("replica", m.replica.ID()).Str("category", accounting.ClassifyQuotaUnavailableError(err)).Msg("quota replica could not sign off; the others give it up when it stops renewing")
	}
	return nil
}

// A wall-clock boundary invalidates one attestation, never its manifest.
// This runs on the first recovery pass and across expiry on long-lived replicas.
func (m *quotaRuntime) warnLimitExpiry() {
	if m.limits == nil {
		return
	}
	now := m.now()
	for key, e := range m.limits.entries {
		state := "expires soon"
		alertState := "expiring"
		if !now.Before(e.ExpiresAt) {
			state = "expired"
			alertState = "expired"
		} else if e.ExpiresAt.Sub(now) > 7*24*time.Hour {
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
	failures, backlog := m.recoveryHealth()
	return telemetry.QuotaHealth{
		ExpiredProviderLimits:   expired,
		ExpiringProviderLimits:  expiring,
		PendingRecoveryFailures: failures,
		Backlog:                 backlog,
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
	out = append(out, m.recoveryDiagnostics(ctx, tenant)...)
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

// recoveryDiagnostics reports what the recovery loop has found but cannot finish.
func (m *quotaRuntime) recoveryDiagnostics(ctx context.Context, tenant string) []api.OperatorWarning {
	unknown, backlog, failures := m.recoveryFigures(tenant)
	var out []api.OperatorWarning
	if aging := m.unknownDiagnostic(ctx, tenant, unknown); aging != "" {
		out = append(out, api.OperatorWarning{
			Code:        "QUOTA_UNKNOWN_ATTEMPTS_AGING",
			Severity:    "warning",
			Message:     aging,
			Remediation: fmt.Sprintf("Run aiplex quota inventory attempts --state unknown --older-than %s and reconcile what is listed. \"Calls without a final usage report\" in the QuotaPlex integration guide describes the settings that end some of them by age.", m.warnAfter),
		})
	}
	if backlog != nil && quotaBacklogLate(backlog) {
		out = append(out, api.OperatorWarning{
			Code:        "QUOTA_SETTLEMENT_BACKLOG",
			Severity:    "warning",
			Message:     fmt.Sprintf("The usage of %d finished call(s) waits to be booked (longest wait: %s); the calls still hold their budget and permits.", backlog.Events, quotaAge(backlog.OldestAge())),
			Remediation: "Run aiplex quota inventory terminal-pending for the events and the reasons why some fail. If none does, check the load and the latency of the database.",
		})
	}
	if failures > 0 {
		out = append(out, api.OperatorWarning{
			Code:        "QUOTA_RECOVERY_PENDING_FAILURES",
			Severity:    "warning",
			Message:     fmt.Sprintf("Quota recovery reported %d pending failure(s) for tenant %q.", failures, tenant),
			Remediation: "Run aiplex quota inventory terminal-pending for usage that cannot be booked. For the rest, the log line \"quota recovery has pending failures\" names the operation and the error codes.",
		})
	}
	return out
}

// unknownDiagnostic describes the attempts that have been unknown for too long, or
// returns "". Before the first complete scan it looks at the first ones itself.
func (m *quotaRuntime) unknownDiagnostic(ctx context.Context, tenant string, scan *quotaplex.UnknownExposure) string {
	if scan != nil {
		if !m.quotaUnknownAging(scan) {
			return ""
		}
		return fmt.Sprintf("%d quota attempt(s) remain in the unknown state holding budget (oldest age: %s, threshold: %s).", scan.Attempts, quotaAge(scan.OldestAge()), m.warnAfter)
	}
	if m.host == nil || m.host.Engines()[tenant] == nil {
		return ""
	}
	page, err := m.host.Engines()[tenant].InventoryUnknown(ctx, tenant, m.warnAfter, "", 20)
	if err != nil || len(page.Records) == 0 {
		return ""
	}
	more := ""
	if !page.Done || page.Unaudited {
		more = "+"
	}
	return fmt.Sprintf("%d%s quota attempt(s) in the unknown state exceed %s and continue holding budget.", len(page.Records), more, m.warnAfter)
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
