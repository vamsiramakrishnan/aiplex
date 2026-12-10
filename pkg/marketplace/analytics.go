package marketplace

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/agentplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/pagination"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/skillsplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

const (
	defaultAnalyticsScanMaxPages   = 256
	defaultAnalyticsScanMaxRecords = 100_000
	defaultAnalyticsScanMaxScanned = 200_000
)

// AnalyticsOption configures an AnalyticsService.
type AnalyticsOption func(*AnalyticsService)

// WithAnalyticsResources attaches an optional resources.Store used to
// disambiguate shared-agent vs agent-connection when ledger records omit
// provider and version metadata.
func WithAnalyticsResources(store resources.Store) AnalyticsOption {
	return func(s *AnalyticsService) {
		s.resources = store
	}
}

// WithAnalyticsScanLimits overrides the bounded ledger walk budgets.
func WithAnalyticsScanLimits(limits pagination.Limits) AnalyticsOption {
	return func(s *AnalyticsService) {
		if limits.PageSize > 0 && limits.MaxPages > 0 && limits.MaxRecords > 0 && limits.MaxScanned > 0 {
			s.scanLimits = limits
		}
	}
}

// AnalyticsService computes authoritative usage, latency, cost, and version
// regression/improvement deltas over usageledger.Store.
type AnalyticsService struct {
	ledger     usageledger.Store
	resources  resources.Store
	scanLimits pagination.Limits
}

// NewAnalyticsService constructs an AnalyticsService backed by ledger.
func NewAnalyticsService(ledger usageledger.Store, opts ...AnalyticsOption) *AnalyticsService {
	s := &AnalyticsService{
		ledger: ledger,
		scanLimits: pagination.Limits{
			PageSize:   usageledger.MaxLimit,
			MaxPages:   defaultAnalyticsScanMaxPages,
			MaxRecords: defaultAnalyticsScanMaxRecords,
			MaxScanned: defaultAnalyticsScanMaxScanned,
		},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

type rowKey struct {
	plane        string
	resourceKind string
	resourceID   string
	version      string
	digest       string
}

type currencySum struct {
	sum   *big.Int
	scale uint8
}

type rowAccumulator struct {
	key                rowKey
	invocations        int64
	okCount            int64
	errorCount         int64
	deniedCount        int64
	reportedCount      int64
	reportedPrincipals map[string]struct{}
	principals         map[string]struct{}
	groups             map[string]struct{}
	latencies          []int64
	costByCurrency     map[string]*currencySum
	costTotals         map[[2]string]*skillCostSum
	unknownCostCount   int64
	firstSeen          time.Time
	act                *skillActivationAccumulator
}

type skillCostSum struct {
	sum     *big.Rat
	scale   uint8
	records int64
}

type skillActivationAccumulator struct {
	reportedActivations        int64
	corroboratedActivations    int64
	corroboratedTraces         map[string]struct{}
	corroboratedPrincipals     map[string]struct{}
	triggerExplicit            int64
	triggerProactive           int64
	triggerNested              int64
	triggerUnknown             int64
	corroboratedExplicit       int64
	corroboratedProactive      int64
	corroboratedNested         int64
	corroboratedTriggerUnknown int64
	pluginInstalled            int64
	pluginLoaded               int64
	redacted                   int64
	seenLLM                    map[string]struct{}
	managedLLMRecords          int64
	tokens                     map[string]int64
	tokensUnknown              map[string]int64
	costs                      map[[2]string]*skillCostSum
	unknownCostRecords         int64
}

func newSkillActivationAccumulator() *skillActivationAccumulator {
	return &skillActivationAccumulator{
		corroboratedTraces:     make(map[string]struct{}),
		corroboratedPrincipals: make(map[string]struct{}),
		seenLLM:                make(map[string]struct{}),
		tokens:                 make(map[string]int64),
		tokensUnknown:          make(map[string]int64),
		costs:                  make(map[[2]string]*skillCostSum),
	}
}

func newRowAccumulator(k rowKey) *rowAccumulator {
	return &rowAccumulator{
		key:                k,
		reportedPrincipals: make(map[string]struct{}),
		principals:         make(map[string]struct{}),
		groups:             make(map[string]struct{}),
		costByCurrency:     make(map[string]*currencySum),
		costTotals:         make(map[[2]string]*skillCostSum),
	}
}

func (a *rowAccumulator) addAuthoritative(r usageledger.Record) {
	a.invocations++
	switch r.Status {
	case usageledger.StatusOK:
		a.okCount++
		if r.PrincipalID != "" {
			a.principals[r.PrincipalID] = struct{}{}
		}
		for _, grp := range r.CallerGroups {
			if grp != "" {
				a.groups[grp] = struct{}{}
			}
		}
	case usageledger.StatusError:
		a.errorCount++
	case usageledger.StatusDenied:
		a.deniedCount++
	}
	if hasKnownLatency(r) {
		a.latencies = append(a.latencies, r.LatencyMS)
	}
	if a.firstSeen.IsZero() || r.StartedAt.Before(a.firstSeen) {
		a.firstSeen = r.StartedAt
	}

	switch r.Cost.Basis {
	case usageledger.BasisCached:
		// Cache hits carry zero provider cost without a currency.
	case usageledger.BasisSettled, usageledger.BasisEstimated, usageledger.BasisReported:
		amt, ok := r.Cost.AmountInt()
		if !ok || !usageledger.ValidCurrency(r.Cost.Currency) {
			a.unknownCostCount++
			return
		}
		a.addKnownCost(r.Cost.Currency, amt, r.Cost.Scale)
		addCostTotal(a.costTotals, r.Cost, amt)
	default:
		a.unknownCostCount++
	}
}

func (a *rowAccumulator) addKnownCost(currency string, amt *big.Int, scale uint8) {
	cs := a.costByCurrency[currency]
	if cs == nil {
		a.costByCurrency[currency] = &currencySum{
			sum:   new(big.Int).Set(amt),
			scale: scale,
		}
		return
	}
	val := new(big.Int).Set(amt)
	if scale > cs.scale {
		cs.sum.Mul(cs.sum, pow10Int(scale-cs.scale))
		cs.scale = scale
	} else if scale < cs.scale {
		val.Mul(val, pow10Int(cs.scale-scale))
	}
	cs.sum.Add(cs.sum, val)
}

func addCostTotal(dst map[[2]string]*skillCostSum, cost usageledger.Cost, amt *big.Int) {
	key := [2]string{cost.Currency, cost.Basis}
	c := dst[key]
	if c == nil {
		c = &skillCostSum{sum: new(big.Rat), scale: cost.Scale}
		dst[key] = c
	}
	val := new(big.Rat).SetInt(amt)
	if cost.Exact != "" {
		if exact, ok := new(big.Rat).SetString(cost.Exact); ok {
			val = exact
		}
	}
	switch {
	case cost.Scale > c.scale:
		c.sum.Mul(c.sum, new(big.Rat).SetInt(pow10Int(cost.Scale-c.scale)))
		c.scale = cost.Scale
	case cost.Scale < c.scale:
		val = new(big.Rat).Mul(val, new(big.Rat).SetInt(pow10Int(c.scale-cost.Scale)))
	}
	c.sum.Add(c.sum, val)
	c.records++
}

func finalizeCostTotals(costsByKey map[[2]string]*skillCostSum) []usageledger.CostTotal {
	if len(costsByKey) == 0 {
		return nil
	}
	costs := make([]usageledger.CostTotal, 0, len(costsByKey))
	for key, c := range costsByKey {
		whole, rem := new(big.Int).QuoRem(c.sum.Num(), c.sum.Denom(), new(big.Int))
		if rem.Sign() > 0 {
			whole.Add(whole, big.NewInt(1))
		}
		costs = append(costs, usageledger.CostTotal{
			Currency: key[0],
			Basis:    key[1],
			Amount:   whole.String(),
			Scale:    c.scale,
			Records:  c.records,
		})
	}
	sort.Slice(costs, func(i, j int) bool {
		if costs[i].Currency == costs[j].Currency {
			return costs[i].Basis < costs[j].Basis
		}
		return costs[i].Currency < costs[j].Currency
	})
	return costs
}

func (a *rowAccumulator) addReportedSkill(r usageledger.Record, count int64, evidence *usageledger.ManagedTraceEvidence) {
	if a.act == nil {
		a.act = newSkillActivationAccumulator()
	}
	switch r.ReportedAttributes["skill_event"] {
	case "plugin_installed":
		a.act.pluginInstalled += count
		return
	case "plugin_loaded":
		a.act.pluginLoaded += count
		return
	}
	a.act.reportedActivations += count
	trigger := r.ReportedAttributes["trigger"]
	switch trigger {
	case "explicit":
		a.act.triggerExplicit += count
	case "proactive":
		a.act.triggerProactive += count
	case "nested":
		a.act.triggerNested += count
	default:
		a.act.triggerUnknown += count
	}
	if r.ReportedAttributes["redacted"] == "true" {
		a.act.redacted += count
	}
	matched, llmRecs := evidence.Match(r)
	if !matched {
		return
	}
	a.act.recordCorroborated(r, count, trigger, llmRecs)
}

func (s *skillActivationAccumulator) recordCorroborated(r usageledger.Record, count int64, trigger string, llmRecs []usageledger.Record) {
	s.corroboratedActivations += count
	switch trigger {
	case "explicit":
		s.corroboratedExplicit += count
	case "proactive":
		s.corroboratedProactive += count
	case "nested":
		s.corroboratedNested += count
	default:
		s.corroboratedTriggerUnknown += count
	}
	if r.TraceID != "" {
		s.corroboratedTraces["t:"+r.TraceID] = struct{}{}
	} else if r.ParentRequestID != "" {
		s.corroboratedTraces["p:"+r.ParentRequestID] = struct{}{}
	}
	if r.PrincipalID != "" {
		s.corroboratedPrincipals[r.PrincipalID] = struct{}{}
	}
	for _, llm := range llmRecs {
		if llm.ID != "" {
			if _, seen := s.seenLLM[llm.ID]; seen {
				continue
			}
			s.seenLLM[llm.ID] = struct{}{}
		}
		s.foldManagedLLM(llm)
	}
}

func (s *skillActivationAccumulator) foldManagedLLM(r usageledger.Record) {
	s.managedLLMRecords++
	counterNames := []string{
		usageledger.CounterInput,
		usageledger.CounterOutput,
		usageledger.CounterCacheRead,
		usageledger.CounterCacheWrite,
		usageledger.CounterReasoning,
		usageledger.CounterTotal,
	}
	if r.Usage == nil {
		for _, name := range counterNames {
			s.tokensUnknown[name]++
		}
	} else {
		vals := map[string]*int64{
			usageledger.CounterInput:      r.Usage.InputTokens,
			usageledger.CounterOutput:     r.Usage.OutputTokens,
			usageledger.CounterCacheRead:  r.Usage.CacheReadTokens,
			usageledger.CounterCacheWrite: r.Usage.CacheWriteTokens,
			usageledger.CounterReasoning:  r.Usage.ReasoningTokens,
			usageledger.CounterTotal:      r.Usage.TotalTokens,
		}
		for _, name := range counterNames {
			v := vals[name]
			if v == nil {
				s.tokensUnknown[name]++
			} else {
				s.tokens[name] += *v
			}
		}
	}
	if r.Cost.Basis == usageledger.BasisCached {
		return
	}
	if r.Cost.Basis != usageledger.BasisSettled && r.Cost.Basis != usageledger.BasisEstimated && r.Cost.Basis != usageledger.BasisReported {
		s.unknownCostRecords++
		return
	}
	amount, ok := r.Cost.AmountInt()
	if !ok || !usageledger.ValidCurrency(r.Cost.Currency) {
		s.unknownCostRecords++
		return
	}
	addCostTotal(s.costs, r.Cost, amount)
}

func (s *skillActivationAccumulator) finalize() *SkillActivationAnalytics {
	if s == nil {
		return nil
	}
	out := &SkillActivationAnalytics{
		ReportedActivations:        s.reportedActivations,
		CorroboratedActivations:    s.corroboratedActivations,
		CorroboratedTraces:         int64(len(s.corroboratedTraces)),
		CorroboratedPrincipals:     int64(len(s.corroboratedPrincipals)),
		TriggerExplicit:            s.triggerExplicit,
		TriggerProactive:           s.triggerProactive,
		TriggerNested:              s.triggerNested,
		TriggerUnknown:             s.triggerUnknown,
		CorroboratedExplicit:       s.corroboratedExplicit,
		CorroboratedProactive:      s.corroboratedProactive,
		CorroboratedNested:         s.corroboratedNested,
		CorroboratedTriggerUnknown: s.corroboratedTriggerUnknown,
		PluginInstalledCount:       s.pluginInstalled,
		PluginLoadedCount:          s.pluginLoaded,
		RedactedCount:              s.redacted,
		ManagedLLMRecords:          s.managedLLMRecords,
		ManagedUnknownCostRecords:  s.unknownCostRecords,
		ManagedCost:                finalizeCostTotals(s.costs),
	}
	if len(s.tokens) > 0 {
		out.ManagedTokens = make(map[string]int64, len(s.tokens))
		for k, v := range s.tokens {
			out.ManagedTokens[k] = v
		}
	}
	if len(s.tokensUnknown) > 0 {
		out.ManagedTokensUnknown = make(map[string]int64, len(s.tokensUnknown))
		for k, v := range s.tokensUnknown {
			out.ManagedTokensUnknown[k] = v
		}
	}
	inputTokens, hasInput := s.tokens[usageledger.CounterInput]
	cacheRead, hasCacheRead := s.tokens[usageledger.CounterCacheRead]
	if s.managedLLMRecords > 0 && hasInput && hasCacheRead &&
		s.tokensUnknown[usageledger.CounterInput] == 0 &&
		s.tokensUnknown[usageledger.CounterCacheRead] == 0 &&
		inputTokens > 0 && cacheRead >= 0 && cacheRead <= inputTokens {
		ratio := float64(cacheRead) / float64(inputTokens)
		uncached := inputTokens - cacheRead
		out.ManagedCacheHitRatio = &ratio
		out.ManagedUncachedInputTokens = &uncached
	}
	return out
}

func (a *rowAccumulator) finalize(includeReported bool) (AnalyticsRow, time.Time) {
	row := AnalyticsRow{
		Plane:            a.key.plane,
		ResourceKind:     a.key.resourceKind,
		ResourceID:       a.key.resourceID,
		Version:          a.key.version,
		Digest:           a.key.digest,
		Invocations:      a.invocations,
		OKCount:          a.okCount,
		ErrorCount:       a.errorCount,
		DeniedCount:      a.deniedCount,
		UniquePrincipals: int64(len(a.principals)),
		UniqueGroups:     int64(len(a.groups)),
		Cost:             finalizeCostTotals(a.costTotals),
		UnknownCostCount: a.unknownCostCount,
	}
	if includeReported {
		rep := a.reportedCount
		row.ReportedCount = &rep
		repPrincipals := int64(len(a.reportedPrincipals))
		row.ReportedUniquePrincipals = &repPrincipals
		if a.key.plane == PlaneSkill && a.act != nil {
			row.Activations = a.act.finalize()
		}
	}
	if knownOutcomes := a.okCount + a.errorCount + a.deniedCount; a.invocations > 0 && knownOutcomes > 0 {
		sr := float64(a.okCount) / float64(knownOutcomes)
		row.SuccessRate = &sr
	}
	if len(a.latencies) > 0 {
		sorted := make([]int64, len(a.latencies))
		copy(sorted, a.latencies)
		sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
		p50 := nearestRankIntPercentile(sorted, 50)
		p95 := nearestRankIntPercentile(sorted, 95)
		row.LatencyP50MS = &p50
		row.LatencyP95MS = &p95
	}
	if len(a.costByCurrency) == 1 {
		for currency, cs := range a.costByCurrency {
			row.Currency = currency
			known := cs.sum.String()
			row.KnownCostMinor = &known
			if a.unknownCostCount == 0 {
				total := known
				row.TotalCostMinor = &total
			}
		}
	}
	return row, a.firstSeen
}

type validatedAnalyticsQuery struct {
	tenantID        string
	ledgerPlane     string
	resourceFilter  string
	since           time.Time
	until           time.Time
	includeReported bool
	limit           int
}

func validateAnalyticsQuery(q AnalyticsQuery) (validatedAnalyticsQuery, error) {
	tenantID := strings.TrimSpace(q.TenantID)
	if tenantID == "" {
		return validatedAnalyticsQuery{}, fmt.Errorf("%w: tenant_id is required", sharing.ErrUnauthorized)
	}
	ledgerPlane, err := normalizeAnalyticsPlane(q.Plane)
	if err != nil {
		return validatedAnalyticsQuery{}, err
	}
	if !q.Since.IsZero() && !q.Until.IsZero() && q.Until.Before(q.Since) {
		return validatedAnalyticsQuery{}, fmt.Errorf("%w: until must not precede since", ErrInvalidQuery)
	}
	if q.Limit < 0 {
		return validatedAnalyticsQuery{}, fmt.Errorf("%w: limit must be non-negative", ErrInvalidQuery)
	}
	limit := q.Limit
	if limit == 0 {
		limit = DefaultLimit
	} else if limit > MaxLimit {
		limit = MaxLimit
	}
	return validatedAnalyticsQuery{
		tenantID:        tenantID,
		ledgerPlane:     ledgerPlane,
		resourceFilter:  strings.TrimSpace(q.ResourceID),
		since:           q.Since,
		until:           q.Until,
		includeReported: q.IncludeReported,
		limit:           limit,
	}, nil
}

func (s *AnalyticsService) resolveRecordKey(
	ctx context.Context,
	tenantID, resourceFilter string,
	r usageledger.Record,
	agentKindCache map[string]string,
) (rowKey, bool, error) {
	if r.TenantID != tenantID {
		return rowKey{}, false, nil
	}
	var mPlane, kind, resID string
	switch r.Plane {
	case usageledger.PlaneSkills:
		mPlane = PlaneSkill
		kind = skillsplex.KindSkill
		resID = firstNonEmpty(r.ResourceID, r.SkillName)
	case usageledger.PlaneMCP:
		mPlane = PlaneTool
		kind = KindToolConnection
		resID = firstNonEmpty(r.ResourceID, r.ToolName)
	case usageledger.PlaneA2A:
		mPlane = PlaneAgent
		resID = r.ResourceID
		if resID != "" {
			var kErr error
			kind, kErr = s.resolveAgentKind(ctx, tenantID, resID, r.Provider, r.ResourceVersion, agentKindCache)
			if kErr != nil {
				return rowKey{}, false, kErr
			}
		}
	case usageledger.PlaneLLM:
		mPlane = PlaneModel
		kind = KindModelSurface
		resID = firstNonEmpty(r.ResourceID, r.ModelID)
	case usageledger.PlaneMemory:
		mPlane = PlaneMemory
		kind = KindMemoryNamespace
		resID = r.ResourceID
	default:
		return rowKey{}, false, nil
	}
	if resID == "" || (resourceFilter != "" && resID != resourceFilter) {
		return rowKey{}, false, nil
	}
	return rowKey{
		plane:        mPlane,
		resourceKind: kind,
		resourceID:   resID,
		version:      r.ResourceVersion,
		digest:       r.ResourceDigest,
	}, true, nil
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// Report aggregates authoritative managed usage and optional advisory reported
// counts over [Since, Until), preserving strict unknown-is-never-zero semantics.
func (s *AnalyticsService) Report(ctx context.Context, q AnalyticsQuery) (AnalyticsReport, error) {
	if err := ctx.Err(); err != nil {
		return AnalyticsReport{}, err
	}
	if s == nil || s.ledger == nil {
		return AnalyticsReport{}, ErrLedgerUnavailable
	}
	vq, err := validateAnalyticsQuery(q)
	if err != nil {
		return AnalyticsReport{}, err
	}

	groups := make(map[rowKey]*rowAccumulator)
	agentKindCache := make(map[string]string)
	getOrCreateAcc := func(k rowKey) *rowAccumulator {
		acc := groups[k]
		if acc == nil {
			acc = newRowAccumulator(k)
			groups[k] = acc
		}
		return acc
	}

	var traceEvidence *usageledger.ManagedTraceEvidence
	if vq.includeReported && (vq.ledgerPlane == "" || vq.ledgerPlane == usageledger.PlaneSkills) {
		traceEvidence = usageledger.NewManagedTraceEvidence()
	}

	scanTruncated, err := s.scanAuthoritativeRecords(ctx, vq, agentKindCache, getOrCreateAcc, traceEvidence)
	if err != nil {
		return AnalyticsReport{}, err
	}

	if traceEvidence != nil {
		evPlanes := []string{usageledger.PlaneLLM}
		if vq.ledgerPlane == usageledger.PlaneSkills {
			evPlanes = append(evPlanes, usageledger.PlaneMCP, usageledger.PlaneA2A)
		}
		evTruncated, evErr := s.collectTraceEvidencePlanes(ctx, vq, evPlanes, traceEvidence)
		if evErr != nil {
			return AnalyticsReport{}, evErr
		}
		scanTruncated = scanTruncated || evTruncated
	}

	if vq.includeReported {
		repTruncated, repErr := s.scanReportedRecords(ctx, vq, agentKindCache, getOrCreateAcc, traceEvidence)
		if repErr != nil {
			return AnalyticsReport{}, repErr
		}
		scanTruncated = scanTruncated || repTruncated
	}

	rows, limitTruncated := finalizeAndPaginateRows(groups, vq.includeReported, vq.limit)
	deltas := computeVersionDeltas(rows)

	return AnalyticsReport{
		Rows:      rows,
		Deltas:    deltas,
		Truncated: scanTruncated || limitTruncated,
	}, nil
}

func (s *AnalyticsService) scanAuthoritativeRecords(
	ctx context.Context,
	vq validatedAnalyticsQuery,
	agentKindCache map[string]string,
	getOrCreateAcc func(rowKey) *rowAccumulator,
	traceEvidence *usageledger.ManagedTraceEvidence,
) (bool, error) {
	authFilter := usageledger.Filter{
		Plane:   vq.ledgerPlane,
		Since:   vq.since,
		Until:   vq.until,
		Sources: []string{usageledger.SourceManaged, usageledger.SourceEgressCallout},
	}
	res, err := usageledger.Walk(ctx, s.ledger, vq.tenantID, usageledger.Query{Filter: authFilter}, s.scanLimits, func(ctx context.Context, records []usageledger.Record) error {
		for _, r := range records {
			if r.TenantID != vq.tenantID || !usageledger.IsAuthoritativeManagedSource(r.Source) {
				continue
			}
			if traceEvidence != nil && r.Plane != usageledger.PlaneLLM {
				traceEvidence.AddManaged(r)
			}
			k, ok, kErr := s.resolveRecordKey(ctx, vq.tenantID, vq.resourceFilter, r, agentKindCache)
			if kErr != nil {
				return kErr
			}
			if ok {
				getOrCreateAcc(k).addAuthoritative(r)
			}
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return !res.Complete, nil
}

func (s *AnalyticsService) collectTraceEvidencePlanes(
	ctx context.Context,
	vq validatedAnalyticsQuery,
	planes []string,
	traceEvidence *usageledger.ManagedTraceEvidence,
) (bool, error) {
	truncated := false
	for _, plane := range planes {
		evFilter := usageledger.Filter{
			Plane:   plane,
			Sources: []string{usageledger.SourceManaged, usageledger.SourceEgressCallout},
		}
		if !vq.since.IsZero() {
			evFilter.Since = vq.since.Add(-time.Hour)
		}
		if !vq.until.IsZero() {
			evFilter.Until = vq.until.Add(time.Hour)
		}
		res, err := usageledger.Walk(ctx, s.ledger, vq.tenantID, usageledger.Query{Filter: evFilter}, s.scanLimits, func(_ context.Context, records []usageledger.Record) error {
			for _, r := range records {
				if r.TenantID != vq.tenantID || r.Plane != plane || !usageledger.IsAuthoritativeManagedSource(r.Source) {
					continue
				}
				traceEvidence.AddManaged(r)
			}
			return nil
		})
		if err != nil {
			return false, err
		}
		if !res.Complete {
			truncated = true
		}
	}
	return truncated, nil
}

func (s *AnalyticsService) scanReportedRecords(
	ctx context.Context,
	vq validatedAnalyticsQuery,
	agentKindCache map[string]string,
	getOrCreateAcc func(rowKey) *rowAccumulator,
	traceEvidence *usageledger.ManagedTraceEvidence,
) (bool, error) {
	repFilter := usageledger.Filter{
		Plane:  vq.ledgerPlane,
		Since:  vq.since,
		Until:  vq.until,
		Source: usageledger.SourceReported,
	}
	res, err := usageledger.Walk(ctx, s.ledger, vq.tenantID, usageledger.Query{Filter: repFilter}, s.scanLimits, func(ctx context.Context, records []usageledger.Record) error {
		for _, r := range records {
			if r.Source != usageledger.SourceReported {
				continue
			}
			k, ok, kErr := s.resolveRecordKey(ctx, vq.tenantID, vq.resourceFilter, r, agentKindCache)
			if kErr != nil {
				return kErr
			}
			if !ok {
				continue
			}
			count := r.Requests
			if count <= 0 {
				count = 1
			}
			acc := getOrCreateAcc(k)
			acc.reportedCount += count
			if r.PrincipalID != "" {
				acc.reportedPrincipals[r.PrincipalID] = struct{}{}
			}
			if k.plane == PlaneSkill {
				acc.addReportedSkill(r, count, traceEvidence)
			}
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return !res.Complete, nil
}

func finalizeAndPaginateRows(groups map[rowKey]*rowAccumulator, includeReported bool, limit int) ([]AnalyticsRow, bool) {
	type finalizedRow struct {
		row       AnalyticsRow
		firstSeen time.Time
	}
	allRows := make([]finalizedRow, 0, len(groups))
	for _, acc := range groups {
		row, firstSeen := acc.finalize(includeReported)
		allRows = append(allRows, finalizedRow{row: row, firstSeen: firstSeen})
	}
	sort.Slice(allRows, func(i, j int) bool {
		a, b := allRows[i], allRows[j]
		if a.row.Plane != b.row.Plane {
			return a.row.Plane < b.row.Plane
		}
		if a.row.ResourceKind != b.row.ResourceKind {
			return a.row.ResourceKind < b.row.ResourceKind
		}
		if a.row.ResourceID != b.row.ResourceID {
			return a.row.ResourceID < b.row.ResourceID
		}
		return compareVersionedRows(a.row.Version, a.row.Digest, a.firstSeen, b.row.Version, b.row.Digest, b.firstSeen) < 0
	})

	limitTruncated := false
	rows := make([]AnalyticsRow, 0, min(len(allRows), limit))
	for i, fr := range allRows {
		if i >= limit {
			limitTruncated = true
			break
		}
		rows = append(rows, fr.row)
	}
	return rows, limitTruncated
}

func computeVersionDeltas(rows []AnalyticsRow) []VersionDelta {
	type assetKey struct {
		plane string
		kind  string
		id    string
	}
	byAsset := make(map[assetKey][]AnalyticsRow)
	for _, row := range rows {
		if (row.Plane == PlaneSkill || row.Plane == PlaneAgent) &&
			row.Invocations > 0 &&
			(row.Version != "" || row.Digest != "") {
			ak := assetKey{plane: row.Plane, kind: row.ResourceKind, id: row.ResourceID}
			byAsset[ak] = append(byAsset[ak], row)
		}
	}
	deltas := []VersionDelta{}
	for ak, vers := range byAsset {
		if len(vers) < 2 {
			continue
		}
		for i := 0; i < len(vers)-1; i++ {
			from, to := vers[i], vers[i+1]
			var srDelta *float64
			if from.SuccessRate != nil && to.SuccessRate != nil {
				d := *to.SuccessRate - *from.SuccessRate
				srDelta = &d
			}
			deltas = append(deltas, VersionDelta{
				AssetID:          ak.id,
				Plane:            ak.plane,
				FromVersion:      from.Version,
				FromDigest:       from.Digest,
				ToVersion:        to.Version,
				ToDigest:         to.Digest,
				FromSuccessRate:  copyFloat64Ptr(from.SuccessRate),
				ToSuccessRate:    copyFloat64Ptr(to.SuccessRate),
				SuccessRateDelta: srDelta,
				FromP95MS:        copyInt64Ptr(from.LatencyP95MS),
				ToP95MS:          copyInt64Ptr(to.LatencyP95MS),
				Notes:            buildDeltaNotes(from, to, srDelta),
			})
		}
	}
	sort.Slice(deltas, func(i, j int) bool {
		if deltas[i].Plane != deltas[j].Plane {
			return deltas[i].Plane < deltas[j].Plane
		}
		if deltas[i].AssetID != deltas[j].AssetID {
			return deltas[i].AssetID < deltas[j].AssetID
		}
		if deltas[i].FromVersion != deltas[j].FromVersion {
			return deltas[i].FromVersion < deltas[j].FromVersion
		}
		return deltas[i].ToVersion < deltas[j].ToVersion
	})
	return deltas
}

func (s *AnalyticsService) resolveAgentKind(
	ctx context.Context,
	tenantID, resourceID, provider, version string,
	cache map[string]string,
) (string, error) {
	if provider == "aiplex-agent" || version != "" {
		return agentplex.KindSharedAgent, nil
	}
	if cached, ok := cache[resourceID]; ok {
		return cached, nil
	}
	if s.resources != nil {
		if _, err := s.resources.Get(ctx, tenantID, agentplex.KindSharedAgent, resourceID); err == nil {
			cache[resourceID] = agentplex.KindSharedAgent
			return agentplex.KindSharedAgent, nil
		} else if !errors.Is(err, resources.ErrNotFound) {
			return "", err
		}
		if _, err := s.resources.Get(ctx, tenantID, agentplex.KindAgentConnection, resourceID); err == nil {
			cache[resourceID] = agentplex.KindAgentConnection
			return agentplex.KindAgentConnection, nil
		} else if !errors.Is(err, resources.ErrNotFound) {
			return "", err
		}
	}
	if provider != "" {
		return agentplex.KindAgentConnection, nil
	}
	return agentplex.KindSharedAgent, nil
}

func normalizeAnalyticsPlane(plane string) (string, error) {
	switch strings.TrimSpace(plane) {
	case "":
		return "", nil
	case PlaneSkill, usageledger.PlaneSkills:
		return usageledger.PlaneSkills, nil
	case PlaneTool, usageledger.PlaneMCP:
		return usageledger.PlaneMCP, nil
	case PlaneAgent, usageledger.PlaneA2A:
		return usageledger.PlaneA2A, nil
	case PlaneModel, usageledger.PlaneLLM:
		return usageledger.PlaneLLM, nil
	case PlaneMemory, usageledger.PlaneMemory:
		return usageledger.PlaneMemory, nil
	default:
		return "", fmt.Errorf("%w: unsupported plane %q", ErrInvalidQuery, plane)
	}
}

func hasKnownLatency(r usageledger.Record) bool {
	return r.LatencyKnown || r.LatencyMS > 0 || (usageledger.IsAuthoritativeManagedSource(r.Source) && r.FinishedAt.After(r.StartedAt))
}

func nearestRankIntPercentile(sorted []int64, pct int) int64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	idx := (pct*n+99)/100 - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= n {
		idx = n - 1
	}
	return sorted[idx]
}

func pow10Int(n uint8) *big.Int {
	return new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(n)), nil)
}

func parseVersionTuple(v string) ([]int, bool) {
	if v == "" {
		return nil, false
	}
	s := v
	if (strings.HasPrefix(s, "v") || strings.HasPrefix(s, "V")) && len(s) > 1 && s[1] >= '0' && s[1] <= '9' {
		s = s[1:]
	}
	parts := strings.Split(s, ".")
	out := make([]int, len(parts))
	for i, p := range parts {
		if p == "" {
			return nil, false
		}
		for _, ch := range p {
			if ch < '0' || ch > '9' {
				return nil, false
			}
		}
		val, err := strconv.Atoi(p)
		if err != nil {
			return nil, false
		}
		out[i] = val
	}
	return out, true
}

func compareVersionedRows(vA, dA string, tA time.Time, vB, dB string, tB time.Time) int {
	pa, okA := parseVersionTuple(vA)
	pb, okB := parseVersionTuple(vB)
	if okA && okB {
		maxLen := len(pa)
		if len(pb) > maxLen {
			maxLen = len(pb)
		}
		for i := 0; i < maxLen; i++ {
			var va, vb int
			if i < len(pa) {
				va = pa[i]
			}
			if i < len(pb) {
				vb = pb[i]
			}
			if va < vb {
				return -1
			}
			if va > vb {
				return 1
			}
		}
	} else if !tA.IsZero() && !tB.IsZero() && !tA.Equal(tB) {
		if tA.Before(tB) {
			return -1
		}
		return 1
	}
	if vA != vB {
		if vA < vB {
			return -1
		}
		return 1
	}
	if dA != dB {
		if dA < dB {
			return -1
		}
		return 1
	}
	return 0
}

func buildDeltaNotes(from, to AnalyticsRow, srDelta *float64) string {
	var parts []string
	if srDelta != nil {
		parts = append(parts, fmt.Sprintf("success_rate %+.4f (%.4f -> %.4f)", *srDelta, *from.SuccessRate, *to.SuccessRate))
	} else {
		parts = append(parts, "success_rate unavailable")
	}
	if from.LatencyP95MS != nil && to.LatencyP95MS != nil {
		diff := *to.LatencyP95MS - *from.LatencyP95MS
		parts = append(parts, fmt.Sprintf("p95_ms %d -> %d (%+dms)", *from.LatencyP95MS, *to.LatencyP95MS, diff))
	} else {
		parts = append(parts, "p95_ms unavailable")
	}
	return strings.Join(parts, "; ")
}
