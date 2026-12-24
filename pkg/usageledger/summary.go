package usageledger

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/vamsiramakrishnan/aiplex/pkg/pagination"
	"math"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"time"
)

// GroupByFields are the record fields a summary may group by.
var GroupByFields = []string{"plane", "provider", "resource_id", "operation", "model_id", "tool_name", "skill", "resource_digest", "actor_id", "principal_id", "client_id", "access_point_id", "caller_kind", "budget", "status", "source", "error_class", "policy_id", "policy_rule", "usage_bound", "batch", "hook_decision", "harness", "billing_tier", "workflow_loop", "actor_origin"}

const (
	BucketHour = "hour"
	BucketDay  = "day"
	// MaxSummaryRecords bounds the records one summary scans.
	MaxSummaryRecords = 200_000
	// MaxSummaryScanned bounds backend work even when filters match no records.
	MaxSummaryScanned = 250_000
	MaxSummaryPages   = 1024
	// MaxSummaryGroups bounds the groups one summary returns.
	MaxSummaryGroups = 10_000
)

// SummaryQuery groups the records selected by Filter.
type SummaryQuery struct {
	Filter  Filter
	GroupBy []string
	Bucket  string
	// MergeSources adds managed and reported records into the same groups.
	// Without it, a query with no source filter keeps them in separate groups
	// (see Summarize).
	MergeSources bool
	// Feedback, when set, adds the latest feedback totals to every group.
	Feedback FeedbackStore
	// WriteLoss, when set, reports known in-process usage-ledger write
	// failures in Summary.Completeness.
	WriteLoss *WriteLossTracker
}

// SummaryCompleteness reports whether the summary may undercount because of
// known usage-ledger write failures or scan truncation.
type SummaryCompleteness struct {
	Complete           bool  `json:"complete"`
	KnownWriteFailures int64 `json:"known_write_failures"`
}

// Summary aggregates records. Truncated means the scan or group bound was
// reached and the totals cover only the newest records scanned.
type Summary struct {
	RecordsExamined int            `json:"records_examined,omitempty"`
	PagesRead       int            `json:"pages_read,omitempty"`
	ScanLimitReason string         `json:"scan_limit_reason,omitempty"`
	GroupBy         []string       `json:"group_by"`
	Bucket          string         `json:"bucket,omitempty"`
	Groups          []SummaryGroup `json:"groups"`
	RecordsScanned  int64          `json:"records_scanned"`
	Truncated       bool           `json:"truncated"`
	// Completeness reports whether any usage-record writes are known to have
	// failed for the tenant (or whether the scan was truncated).
	Completeness *SummaryCompleteness `json:"completeness,omitempty"`
	// SourceSplit is true when managed and reported records are kept in
	// separate groups (the "source" key was added to group_by).
	SourceSplit bool `json:"source_split,omitempty"`
	// ExcludedCorrelatedReported counts reported records left out because
	// they share a correlation key with a managed record.
	ExcludedCorrelatedReported int64 `json:"excluded_correlated_reported,omitempty"`
	// Notes explain how sources were treated, in plain words.
	Notes []string `json:"notes,omitempty"`
	// LicensedRosterID, LicensedSeatsTotal, and ZeroUsageSeatsCount report
	// zero-usage licensed seat reconciliation when include_zero_usage_seats=true.
	LicensedRosterID    string `json:"licensed_roster_id,omitempty"`
	LicensedSeatsTotal  *int   `json:"licensed_seats_total,omitempty"`
	ZeroUsageSeatsCount *int   `json:"zero_usage_seats_count,omitempty"`
}

// SummaryGroup totals one group. Token sums only include records where that
// counter was reported; TokensUnknown counts records where it was not, and
// UnknownUsageRecords counts records with no usage at all. Cost holds exact
// per-currency, per-basis totals; UnknownCostRecords counts unpriced records.
type SummaryGroup struct {
	Key map[string]string `json:"key"`
	// Labels holds display labels for identity keys (principal_id,
	// actor_id), taken from the newest record of the group that carried one.
	Labels                 map[string]string `json:"labels,omitempty"`
	BucketStart            *time.Time        `json:"bucket_start,omitempty"`
	Records                int64             `json:"records"`
	Requests               int64             `json:"requests"`
	Errors                 int64             `json:"errors"`
	Denied                 int64             `json:"denied"`
	UnknownStatus          int64             `json:"unknown_status"`
	DistinctPrincipals     int               `json:"distinct_principals"`
	DistinctWorkforceUsers int               `json:"distinct_workforce_users"`
	DistinctActors         int               `json:"distinct_actors"`
	DistinctGroups         *int              `json:"distinct_groups,omitempty"`
	SuccessRate            *float64          `json:"success_rate,omitempty"`
	P50LatencyMS           *int64            `json:"p50_latency_ms,omitempty"`
	P95LatencyMS           *int64            `json:"p95_latency_ms,omitempty"`
	Tokens                 map[string]int64  `json:"tokens"`
	TokensUnknown          map[string]int64  `json:"tokens_unknown"`
	UnknownUsageRecords    int64             `json:"unknown_usage_records"`
	// BoundedUsageRecords counts records whose usage_bound is set; their
	// counters are included in Tokens but are not final. The per-bound counts
	// sum to it.
	BoundedUsageRecords   int64       `json:"bounded_usage_records,omitempty"`
	LowerBoundRecords     int64       `json:"lower_bound_records,omitempty"`
	AmbiguousUsageRecords int64       `json:"ambiguous_usage_records,omitempty"`
	PartialUsageRecords   int64       `json:"partial_usage_records,omitempty"`
	Cost                  []CostTotal `json:"cost"`
	UnknownCostRecords    int64       `json:"unknown_cost_records"`
	// ModalityTokens sums per-modality token splits (subsets of the token
	// totals, never added to them) over records that reported them.
	ModalityTokens map[string]int64 `json:"modality_tokens,omitempty"`
	// Units sums non-token units (milliseconds, image counts); UnitRecords
	// counts the records that reported each. Records that did not report a
	// unit are not counted as zero.
	Units       map[string]int64 `json:"units,omitempty"`
	UnitRecords map[string]int64 `json:"unit_records,omitempty"`
	// BatchRecords counts records of provider batch exchanges.
	BatchRecords int64 `json:"batch_records,omitempty"`
	// CachedResponseRecords counts answers served from the AIPlex response
	// cache (cost basis "cached"): no provider usage, no provider cost.
	CachedResponseRecords int64 `json:"cached_response_records,omitempty"`
	// CacheHitRatio is cache_read_tokens / input_tokens across the group, set
	// only when every record in the group reported both counters (zero unknowns)
	// and input_tokens > 0. Nil (omitted) when unknown.
	CacheHitRatio *float64 `json:"cache_hit_ratio,omitempty"`
	// UncachedInputTokens is input_tokens - cache_read_tokens across the group,
	// set under the same known-counter condition as CacheHitRatio.
	UncachedInputTokens *int64 `json:"uncached_input_tokens,omitempty"`
	// Feedback totals the latest feedback of the group's records, when the
	// summary asked for it.
	Feedback *FeedbackTotals `json:"feedback,omitempty"`
	// GrossCostUSD and NetCostUSD sum exact USD decimal costs over records
	// carrying them; empty when no record in the group reported them (unknown
	// is never zero).
	GrossCostUSD            string               `json:"gross_cost_usd,omitempty"`
	NetCostUSD              string               `json:"net_cost_usd,omitempty"`
	UnknownGrossCostRecords int64                `json:"unknown_gross_cost_records,omitempty"`
	UnknownNetCostRecords   int64                `json:"unknown_net_cost_records,omitempty"`
	Productivity            *SummaryProductivity `json:"productivity,omitempty"`
}

// SummaryProductivity aggregates metadata-only developer productivity metrics
// across a summary group. ToolAcceptanceRate is nil (unknown) whenever
// ToolCallsAccepted + ToolCallsModified + ToolCallsRejected == 0.
type SummaryProductivity struct {
	ToolCallsAccepted  int64    `json:"tool_calls_accepted"`
	ToolCallsModified  int64    `json:"tool_calls_modified"`
	ToolCallsRejected  int64    `json:"tool_calls_rejected"`
	PRCorrelatedEvents int64    `json:"pr_correlated_events"`
	ToolAcceptanceRate *float64 `json:"tool_acceptance_rate,omitempty"`
}

// CostTotal is an exact sum of fixed-point amounts in one currency and basis.
// Amounts of different scales are rescaled to the largest scale without loss.
type CostTotal struct {
	Currency string `json:"currency"`
	Basis    string `json:"basis"`
	Amount   string `json:"amount"`
	Scale    uint8  `json:"scale"`
	Records  int64  `json:"records"`
	// Exact is the unrounded total in minor units as a fraction, set by
	// back-estimation results when Amount was rounded up, so totals of several
	// pages can be added before rounding (see SumCostTotals).
	Exact       string `json:"exact,omitempty"`
	GrossAmount string `json:"gross_amount,omitempty"`
	GrossExact  string `json:"gross_exact,omitempty"`
}

// MarshalJSON adds amount_decimal, the exact decimal form of amount at scale
// (derived; amount and scale stay authoritative).
func (c CostTotal) MarshalJSON() ([]byte, error) {
	type plain CostTotal
	decimal, _ := DecimalString(c.Amount, c.Scale)
	var grossDecimal string
	if c.GrossAmount != "" {
		grossDecimal, _ = DecimalString(c.GrossAmount, c.Scale)
	}
	return json.Marshal(struct {
		plain
		AmountDecimal      string `json:"amount_decimal,omitempty"`
		GrossAmountDecimal string `json:"gross_amount_decimal,omitempty"`
	}{plain(c), decimal, grossDecimal})
}

// ParseGroupBy validates a comma-separated group_by parameter.
func ParseGroupBy(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return []string{}, nil
	}
	allowed := map[string]bool{}
	for _, f := range GroupByFields {
		allowed[f] = true
	}
	seen := map[string]bool{}
	out := []string{}
	for _, part := range strings.Split(raw, ",") {
		field := strings.TrimSpace(part)
		if !allowed[field] && !(strings.HasPrefix(field, TagGroupPrefix) && ValidTagKey(strings.TrimPrefix(field, TagGroupPrefix))) {
			return nil, invalid("group_by field %q is not one of %s or tag:<key>", field, strings.Join(GroupByFields, ","))
		}
		if seen[field] {
			return nil, invalid("group_by field %q repeated", field)
		}
		seen[field] = true
		out = append(out, field)
	}
	return out, nil
}

// ValidateBucket accepts "", "hour" or "day".
func ValidateBucket(bucket string) error {
	switch bucket {
	case "", BucketHour, BucketDay:
		return nil
	}
	return invalid("bucket must be hour or day")
}

func groupValue(r Record, field string) string {
	if v, ok := groupDimensionValue(r, field); ok {
		return v
	}
	if v, ok := groupActorPolicyValue(r, field); ok {
		return v
	}
	if strings.HasPrefix(field, TagGroupPrefix) {
		return r.Tags[strings.TrimPrefix(field, TagGroupPrefix)]
	}
	return ""
}

func groupDimensionValue(r Record, field string) (string, bool) {
	switch field {
	case "budget":
		// A record that drew from several budgets is counted once in each;
		// Aggregator.Add fans out. A record with none groups under "".
		if len(r.BudgetIDs) == 1 {
			return r.BudgetIDs[0], true
		}
		return "", true
	case "plane":
		return r.Plane, true
	case "provider":
		return r.Provider, true
	case "resource_id":
		return r.ResourceID, true
	case "operation":
		return r.Operation, true
	case "model_id":
		return r.ModelID, true
	case "tool_name":
		return r.ToolName, true
	case "skill":
		return r.SkillName, true
	case "resource_digest":
		return r.ResourceDigest, true
	case "harness":
		return r.Harness, true
	case "billing_tier":
		return r.EffectiveBillingTier(), true
	case "workflow_loop":
		return r.EffectiveWorkflowLoop(), true
	case "actor_origin":
		return r.EffectiveActorOrigin(), true
	}
	return "", false
}

func groupActorPolicyValue(r Record, field string) (string, bool) {
	switch field {
	case "actor_id":
		return r.ActorID, true
	case "principal_id":
		return r.PrincipalID, true
	case "client_id":
		return r.ClientID, true
	case "access_point_id":
		return r.AccessPointID, true
	case "caller_kind":
		return r.CallerKind, true
	case "status":
		return r.Status, true
	case "source":
		return r.Source, true
	case "error_class":
		return r.ErrorClass, true
	case "policy_id":
		return r.PolicyID, true
	case "policy_rule":
		return r.PolicyRule, true
	case "usage_bound":
		return r.UsageBound, true
	case "batch":
		return strconv.FormatBool(r.Batch), true
	case "hook_decision":
		return hookDecision(r), true
	}
	return "", false
}

type costAccumulator struct {
	// sum and grossSum are exact, in minor units at scale: records carrying an
	// Exact/GrossExact fraction add it, so rounding happens once on the total.
	sum         *big.Rat
	grossSum    *big.Rat
	hasDiscount bool
	scale       uint8
	records     int64
}

type decimalCostAccumulator struct {
	sum     *big.Rat
	records int64
	scale   int
}

func (d *decimalCostAccumulator) add(raw string) bool {
	if !validNonNegDecimal(raw) || raw == "" {
		return false
	}
	rat, ok := new(big.Rat).SetString(raw)
	if !ok || rat.Sign() < 0 {
		return false
	}
	if d.sum == nil {
		d.sum = new(big.Rat)
	}
	d.sum.Add(d.sum, rat)
	d.records++
	if _, frac, hasDot := strings.Cut(raw, "."); hasDot {
		if n := len(frac); n > d.scale {
			d.scale = n
		}
	}
	return true
}

func (d *decimalCostAccumulator) format() string {
	if d.records == 0 || d.sum == nil {
		return ""
	}
	return d.sum.FloatString(d.scale)
}

type groupAccumulator struct {
	group          SummaryGroup
	costs          map[[2]string]*costAccumulator
	grossCost      decimalCostAccumulator
	netCost        decimalCostAccumulator
	feedback       feedbackAccumulator
	okCount        int64
	accepted       int64
	modified       int64
	rejected       int64
	prCorrelated   int64
	prodEvents     int64
	principals     map[string]struct{}
	workforceUsers map[string]struct{}
	actors         map[string]struct{}
	groupsKnown    bool
	groups         map[string]struct{}
	latencies      []int64
}

func pow10(n uint8) *big.Int { return new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(n)), nil) }

func nearestRankPercentile(sorted []int64, p float64) int64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(math.Ceil(p*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

func newCostAccumulator(scale uint8) *costAccumulator {
	return &costAccumulator{sum: new(big.Rat), grossSum: new(big.Rat), scale: scale}
}

func (c *costAccumulator) addCost(netAmt *big.Int, netExact, grossAmount, grossExact string, costScale uint8) {
	netVal := new(big.Rat).SetInt(netAmt)
	if netExact != "" {
		if exact, ok := new(big.Rat).SetString(netExact); ok {
			netVal = exact
		}
	}
	grossVal := netVal
	if grossAmount != "" {
		if gAmt, ok := new(big.Int).SetString(grossAmount, 10); ok {
			c.hasDiscount = true
			grossVal = new(big.Rat).SetInt(gAmt)
			if grossExact != "" {
				if gExact, ok := new(big.Rat).SetString(grossExact); ok {
					grossVal = gExact
				}
			}
		}
	}
	switch {
	case costScale > c.scale:
		factor := new(big.Rat).SetInt(pow10(costScale - c.scale))
		c.sum.Mul(c.sum, factor)
		c.grossSum.Mul(c.grossSum, factor)
		c.scale = costScale
	case costScale < c.scale:
		factor := new(big.Rat).SetInt(pow10(c.scale - costScale))
		netVal = new(big.Rat).Mul(netVal, factor)
		grossVal = new(big.Rat).Mul(grossVal, factor)
	}
	c.sum.Add(c.sum, netVal)
	c.grossSum.Add(c.grossSum, grossVal)
	c.records++
}

func (c *costAccumulator) total(currency, basis string, includeExact bool) CostTotal {
	out := CostTotal{
		Currency: currency,
		Basis:    basis,
		Amount:   ceilRat(c.sum).String(),
		Scale:    c.scale,
		Records:  c.records,
	}
	if includeExact && !c.sum.IsInt() {
		out.Exact = c.sum.String()
	}
	if c.hasDiscount {
		out.GrossAmount = ceilRat(c.grossSum).String()
		if includeExact && !c.grossSum.IsInt() {
			out.GrossExact = c.grossSum.String()
		}
	}
	return out
}

func (g *groupAccumulator) add(r Record) error {
	s := &g.group
	s.Records++
	if s.Requests > math.MaxInt64-r.Requests {
		return fmt.Errorf("request total overflows")
	}
	s.Requests += r.Requests
	g.addStatusAndActors(r)
	if err := g.addUsageAndTokens(r); err != nil {
		return err
	}
	if err := g.addUnits(r); err != nil {
		return err
	}
	if err := g.addFinOpsAndProductivity(r); err != nil {
		return err
	}
	g.addCost(r)
	return nil
}

func (g *groupAccumulator) addStatusAndActors(r Record) {
	s := &g.group
	switch r.Status {
	case StatusOK:
		g.okCount++
	case StatusError:
		s.Errors++
	case StatusDenied:
		s.Denied++
	case StatusUnknown:
		s.UnknownStatus++
	}
	if r.PrincipalID != "" {
		g.principals[r.PrincipalID] = struct{}{}
		if r.CallerKind == "user" || r.CallerKind == "client" {
			g.workforceUsers[r.PrincipalID] = struct{}{}
		}
	}
	if r.ActorID != "" {
		g.actors[r.ActorID] = struct{}{}
	}
	if r.CallerGroups != nil {
		g.groupsKnown = true
		for _, grp := range r.CallerGroups {
			if grp != "" {
				g.groups[grp] = struct{}{}
			}
		}
	}
	if r.LatencyKnown || r.LatencyMS > 0 || (IsAuthoritativeManagedSource(r.Source) && r.FinishedAt.After(r.StartedAt)) {
		g.latencies = append(g.latencies, r.LatencyMS)
	}
}

func (g *groupAccumulator) addUsageAndTokens(r Record) error {
	s := &g.group
	if !r.Usage.Known() {
		s.UnknownUsageRecords++
	}
	switch r.UsageBound {
	case UsageLowerBound:
		s.LowerBoundRecords++
		s.BoundedUsageRecords++
	case UsageAmbiguous:
		s.AmbiguousUsageRecords++
		s.BoundedUsageRecords++
	case UsagePartial:
		s.PartialUsageRecords++
		s.BoundedUsageRecords++
	}
	for _, name := range TokenCounters {
		v := r.Usage.Counter(name)
		if v == nil {
			s.TokensUnknown[name]++
			continue
		}
		if s.Tokens[name] > math.MaxInt64-*v {
			return fmt.Errorf("token total overflows")
		}
		s.Tokens[name] += *v
	}
	return nil
}

func (g *groupAccumulator) addCost(r Record) {
	s := &g.group
	if r.Cost.Basis == BasisCached {
		s.CachedResponseRecords++
		return
	}
	if r.Cost.Basis != BasisSettled && r.Cost.Basis != BasisEstimated && r.Cost.Basis != BasisReported {
		s.UnknownCostRecords++
		return
	}
	amount, ok := r.Cost.AmountInt()
	if !ok {
		s.UnknownCostRecords++
		return
	}
	key := [2]string{r.Cost.Currency, r.Cost.Basis}
	c := g.costs[key]
	if c == nil {
		c = newCostAccumulator(r.Cost.Scale)
		g.costs[key] = c
	}
	c.addCost(amount, r.Cost.Exact, r.Cost.GrossAmount, r.Cost.GrossExact, r.Cost.Scale)
}

func bucketStart(t time.Time, bucket string) time.Time {
	t = t.UTC()
	switch bucket {
	case BucketHour:
		return t.Truncate(time.Hour)
	case BucketDay:
		return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	}
	return time.Time{}
}

// Aggregator summarizes records that already passed the filter.
type Aggregator struct {
	query     SummaryQuery
	groups    map[string]*groupAccumulator
	scanned   int64
	truncated bool
	// trackFeedback adds feedback totals to every group (AddWithFeedback).
	trackFeedback bool
}

func NewAggregator(q SummaryQuery) *Aggregator {
	return &Aggregator{query: q, groups: map[string]*groupAccumulator{}}
}

// Add folds one record into its group. Grouping by budget counts a record in
// the group of every budget it drew from, so budget groups overlap by design
// (a child's spend is also its ancestors' spend) and do not sum to the total.
func (a *Aggregator) Add(r Record) error { return a.AddWithFeedback(r, nil) }

// AddWithFeedback folds one record and its latest feedback (nil: none) into
// its group. Feedback totals are kept only when the summary asked for them.
func (a *Aggregator) AddWithFeedback(r Record, fb *Feedback) error {
	a.scanned++
	for _, f := range a.query.GroupBy {
		if f == "budget" && len(r.BudgetIDs) > 1 {
			for _, id := range r.BudgetIDs {
				one := r
				one.BudgetIDs = []string{id}
				if err := a.fold(one, fb); err != nil {
					return err
				}
			}
			return nil
		}
	}
	return a.fold(r, fb)
}

func (a *Aggregator) fold(r Record, fb *Feedback) error {
	key := make([]string, 0, len(a.query.GroupBy)+1)
	values := map[string]string{}
	for _, field := range a.query.GroupBy {
		v := groupValue(r, field)
		values[field] = v
		key = append(key, field+"="+v)
	}
	var start *time.Time
	if a.query.Bucket != "" {
		b := bucketStart(r.StartedAt, a.query.Bucket)
		start = &b
		key = append(key, "@"+b.Format(time.RFC3339))
	}
	joined := strings.Join(key, "\x00")
	g := a.groups[joined]
	if g == nil {
		if len(a.groups) >= MaxSummaryGroups {
			a.truncated = true
			return nil
		}
		g = &groupAccumulator{
			group:          SummaryGroup{Key: values, BucketStart: start, Tokens: map[string]int64{}, TokensUnknown: map[string]int64{}, Cost: []CostTotal{}},
			costs:          map[[2]string]*costAccumulator{},
			principals:     map[string]struct{}{},
			workforceUsers: map[string]struct{}{},
			actors:         map[string]struct{}{},
			groups:         map[string]struct{}{},
		}
		a.groups[joined] = g
	}
	for field, label := range map[string]string{"principal_id": r.PrincipalDisplay, "actor_id": r.ActorDisplay} {
		if _, grouped := values[field]; grouped && label != "" {
			if g.group.Labels == nil {
				g.group.Labels = map[string]string{}
			}
			if _, set := g.group.Labels[field]; !set {
				g.group.Labels[field] = label
			}
		}
	}
	if a.trackFeedback {
		g.feedback.add(fb)
	}
	return g.add(r)
}

// Result returns groups ordered by bucket then key values.
func (a *Aggregator) Result() Summary {
	out := Summary{GroupBy: append([]string{}, a.query.GroupBy...), Bucket: a.query.Bucket, Groups: []SummaryGroup{}, RecordsScanned: a.scanned, Truncated: a.truncated}
	for _, g := range a.groups {
		group := g.group
		if a.trackFeedback {
			group.Feedback = g.feedback.result()
		}
		group.DistinctPrincipals = len(g.principals)
		group.DistinctWorkforceUsers = len(g.workforceUsers)
		group.DistinctActors = len(g.actors)
		if g.groupsKnown {
			dg := len(g.groups)
			group.DistinctGroups = &dg
		}
		if attempts := g.okCount + group.Errors + group.Denied; attempts > 0 {
			sr := float64(g.okCount) / float64(attempts)
			group.SuccessRate = &sr
		}
		if len(g.latencies) > 0 {
			lat := make([]int64, len(g.latencies))
			copy(lat, g.latencies)
			sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
			p50 := nearestRankPercentile(lat, 0.50)
			p95 := nearestRankPercentile(lat, 0.95)
			group.P50LatencyMS = &p50
			group.P95LatencyMS = &p95
		}
		inputTokens, hasInput := group.Tokens[CounterInput]
		cacheRead, hasCacheRead := group.Tokens[CounterCacheRead]
		if hasInput && hasCacheRead &&
			group.TokensUnknown[CounterInput] == 0 &&
			group.TokensUnknown[CounterCacheRead] == 0 &&
			inputTokens > 0 && cacheRead >= 0 && cacheRead <= inputTokens {
			ratio := float64(cacheRead) / float64(inputTokens)
			uncached := inputTokens - cacheRead
			group.CacheHitRatio = &ratio
			group.UncachedInputTokens = &uncached
		}
		for key, c := range g.costs {
			group.Cost = append(group.Cost, c.total(key[0], key[1], false))
		}
		sort.Slice(group.Cost, func(i, j int) bool {
			if group.Cost[i].Currency == group.Cost[j].Currency {
				return group.Cost[i].Basis < group.Cost[j].Basis
			}
			return group.Cost[i].Currency < group.Cost[j].Currency
		})
		g.finalizeFinOps(&group)
		out.Groups = append(out.Groups, group)
	}
	sort.Slice(out.Groups, func(i, j int) bool {
		x, y := out.Groups[i], out.Groups[j]
		if x.BucketStart != nil && y.BucketStart != nil && !x.BucketStart.Equal(*y.BucketStart) {
			return x.BucketStart.Before(*y.BucketStart)
		}
		for _, field := range a.query.GroupBy {
			if x.Key[field] != y.Key[field] {
				return x.Key[field] < y.Key[field]
			}
		}
		return false
	})
	return out
}

func (g *groupAccumulator) addFinOpsAndProductivity(r Record) error {
	if !g.grossCost.add(r.GrossCostUSD) && r.Cost.Basis != BasisCached {
		g.group.UnknownGrossCostRecords++
	}
	if !g.netCost.add(r.NetCostUSD) && r.Cost.Basis != BasisCached {
		g.group.UnknownNetCostRecords++
	}
	p := r.Productivity
	if p == nil {
		return nil
	}
	if p.ToolCallsAccepted != nil {
		if g.accepted > math.MaxInt64-*p.ToolCallsAccepted {
			return fmt.Errorf("accepted tool call total overflows")
		}
		g.accepted += *p.ToolCallsAccepted
		if *p.ToolCallsAccepted > 0 {
			g.prodEvents++
		}
	}
	if p.ToolCallsModified != nil {
		if g.modified > math.MaxInt64-*p.ToolCallsModified {
			return fmt.Errorf("modified tool call total overflows")
		}
		g.modified += *p.ToolCallsModified
		if *p.ToolCallsModified > 0 {
			g.prodEvents++
		}
	}
	if p.ToolCallsRejected != nil {
		if g.rejected > math.MaxInt64-*p.ToolCallsRejected {
			return fmt.Errorf("rejected tool call total overflows")
		}
		g.rejected += *p.ToolCallsRejected
		if *p.ToolCallsRejected > 0 {
			g.prodEvents++
		}
	}
	if p.PRCorrelationID != "" {
		if g.prCorrelated > math.MaxInt64-1 {
			return fmt.Errorf("pr correlated total overflows")
		}
		g.prCorrelated++
		g.prodEvents++
	}
	return nil
}

func (g *groupAccumulator) finalizeFinOps(group *SummaryGroup) {
	group.GrossCostUSD = g.grossCost.format()
	group.NetCostUSD = g.netCost.format()
	if g.prodEvents == 0 {
		return
	}
	sp := &SummaryProductivity{
		ToolCallsAccepted:  g.accepted,
		ToolCallsModified:  g.modified,
		ToolCallsRejected:  g.rejected,
		PRCorrelatedEvents: g.prCorrelated,
	}
	if g.accepted > 0 || g.modified > 0 || g.rejected > 0 {
		denom := float64(g.accepted) + float64(g.modified) + float64(g.rejected)
		rate := float64(g.accepted) / denom
		sp.ToolAcceptanceRate = &rate
	}
	group.Productivity = sp
}

// Summarize pages through the store newest first and aggregates up to
// MaxSummaryRecords records.
//
// Managed records (access point exchanges) and reported records (harness
// telemetry) can describe the same request, so they are never added together
// silently:
//
//   - With no source filter, the "source" key is added to the grouping so the
//     two are separate groups, and reported records that share a correlation
//     key with a managed record (see CorrelationKeys) are left out and counted
//     in ExcludedCorrelatedReported.
//   - With source=reported the query asked for them; every reported record is
//     included, correlated or not.
//   - With MergeSources the groups are combined, still leaving out the
//     correlated reported records. Reported records with no key in common with
//     a managed record may still describe requests that are also counted as
//     managed; the notes say so.
type summaryPlan struct {
	budgetManaged        bool
	includesReported     bool
	explicitReportedOnly bool
	split                bool
	runCorrelation       bool
}

func prepareSummaryPlan(q SummaryQuery) (SummaryQuery, summaryPlan, error) {
	if err := ValidateBucket(q.Bucket); err != nil {
		return q, summaryPlan{}, err
	}
	if q.GroupBy == nil {
		q.GroupBy = []string{}
	}
	if _, err := ParseGroupBy(strings.Join(q.GroupBy, ",")); err != nil {
		return q, summaryPlan{}, err
	}
	var plan summaryPlan
	for _, f := range q.GroupBy {
		if f == "budget" && q.Filter.Source == "" && len(q.Filter.Sources) == 0 {
			// Budgets are drawn only by authoritative managed exchanges
			// (managed and egress_callout): reported records (for example
			// OTLP-ingested) never drew from one, so a summary by budget
			// counts authoritative managed records only.
			plan.budgetManaged = true
		}
	}
	if plan.budgetManaged {
		q.Filter.Sources = []string{SourceManaged, SourceEgressCallout}
	}
	source := q.Filter.Source
	plan.includesReported = source == SourceReported || (source == "" && (len(q.Filter.Sources) == 0 || hasSource(q.Filter.Sources, SourceReported)))
	plan.explicitReportedOnly = source == SourceReported || (source == "" && len(q.Filter.Sources) == 1 && q.Filter.Sources[0] == SourceReported)
	multipleSources := source == "" && (len(q.Filter.Sources) == 0 || (len(q.Filter.Sources) > 1 && plan.includesReported))
	plan.split = multipleSources && !q.MergeSources && !plan.budgetManaged
	if plan.split && !hasSource(q.GroupBy, "source") {
		q.GroupBy = append(append([]string{}, q.GroupBy...), "source")
	}
	// Reported records draw from no budget, so a budget filter leaves none to
	// compare with the managed ones.
	plan.runCorrelation = plan.includesReported && !plan.explicitReportedOnly && q.Filter.BudgetID == ""
	return q, plan, nil
}

func Summarize(ctx context.Context, store Store, tenant string, q SummaryQuery) (Summary, error) {
	q, plan, err := prepareSummaryPlan(q)
	if err != nil {
		return Summary{}, err
	}
	var managed *ManagedKeys
	keysTruncated := false
	var correlationWork pagination.Result
	if plan.runCorrelation {
		if managed, correlationWork, err = managedKeys(ctx, store, tenant, q.Filter); err != nil {
			return Summary{}, err
		}
		keysTruncated = !correlationWork.Complete
	}
	agg := NewAggregator(q)
	agg.trackFeedback = q.Feedback != nil
	var excluded int64
	sawReported := false
	result, err := Walk(ctx, store, tenant, Query{Filter: q.Filter}, summaryWalkLimits(), func(ctx context.Context, records []Record) error {
		pageExcluded, pageReported, pageErr := summarizePage(ctx, agg, tenant, q, plan, managed, records)
		excluded += pageExcluded
		if pageReported {
			sawReported = true
		}
		return pageErr
	})
	if err != nil {
		return Summary{}, err
	}
	agg.truncated = agg.truncated || !result.Complete || keysTruncated
	return buildSummaryResult(agg, tenant, q, plan, excluded, sawReported, keysTruncated, result, correlationWork), nil
}

func summarizePage(ctx context.Context, agg *Aggregator, tenant string, q SummaryQuery, plan summaryPlan, managed *ManagedKeys, records []Record) (int64, bool, error) {
	kept, pageExcluded, pageReported := correlateSummaryPage(records, plan.budgetManaged, plan.runCorrelation, managed)
	var latest map[string]Feedback
	if q.Feedback != nil && len(kept) > 0 {
		ids := make([]string, len(kept))
		for i, r := range kept {
			ids[i] = r.ID
		}
		var err error
		if latest, err = q.Feedback.Latest(ctx, tenant, ids); err != nil {
			return 0, false, err
		}
	}
	for _, r := range kept {
		var fb *Feedback
		if f, ok := latest[r.ID]; ok {
			fb = &f
		}
		if err := agg.AddWithFeedback(r, fb); err != nil {
			return 0, false, err
		}
	}
	return pageExcluded, pageReported, nil
}

func buildSummaryResult(agg *Aggregator, tenant string, q SummaryQuery, plan summaryPlan, excluded int64, sawReported, keysTruncated bool, result, correlationWork pagination.Result) Summary {
	out := agg.Result()
	knownFailures := q.WriteLoss.Count(tenant)
	out.Completeness = &SummaryCompleteness{
		Complete:           knownFailures == 0 && !out.Truncated,
		KnownWriteFailures: knownFailures,
	}
	out.SourceSplit = plan.split
	out.ExcludedCorrelatedReported = excluded
	out.Notes = summaryNotes(plan.explicitReportedOnly, plan.split, q.MergeSources, sawReported || excluded > 0, keysTruncated, plan.runCorrelation)
	if plan.budgetManaged {
		out.Notes = append(out.Notes, "Grouped by budget: only authoritative managed records (managed and egress_callout) are counted, because reported records never draw from a budget.")
	}
	out.RecordsExamined, out.PagesRead, out.ScanLimitReason = result.Scanned+correlationWork.Scanned, result.Pages+correlationWork.Pages, result.Reason
	if keysTruncated && out.ScanLimitReason == "" {
		out.ScanLimitReason = "correlation_" + correlationWork.Reason
	}
	return out
}

func correlateSummaryPage(records []Record, budgetManaged, runCorrelation bool, managed *ManagedKeys) (kept []Record, excluded int64, sawReported bool) {
	var exactMatched []bool
	if runCorrelation {
		exactMatched = make([]bool, len(records))
		for i, r := range records {
			if budgetManaged && !IsAuthoritativeManagedSource(r.Source) {
				continue
			}
			if managed.CorrelatesExact(r) {
				exactMatched[i] = true
			}
		}
	}
	kept = make([]Record, 0, len(records))
	for i, r := range records {
		if budgetManaged && !IsAuthoritativeManagedSource(r.Source) {
			continue
		}
		if runCorrelation && (exactMatched[i] || managed.CorrelatesTrace(r)) {
			excluded++
			continue
		}
		if r.Source == SourceReported {
			sawReported = true
		}
		kept = append(kept, r)
	}
	return kept, excluded, sawReported
}

// ceilRat rounds a nonnegative rational up to an integer.
func ceilRat(r *big.Rat) *big.Int {
	whole, rem := new(big.Int).QuoRem(r.Num(), r.Denom(), new(big.Int))
	if rem.Sign() > 0 {
		whole.Add(whole, big.NewInt(1))
	}
	return whole
}

// correlationWindow widens the managed-key scan beyond the summary window so
// a managed record that started just before a reported one is still seen.
const correlationWindow = time.Hour

// managedKeys collects the correlation keys of authoritative managed records
// (managed and egress_callout) in the summary's window and visibility.
func managedKeys(ctx context.Context, store Store, tenant string, f Filter) (*ManagedKeys, pagination.Result, error) {
	keys := NewManagedKeys()
	scan := Filter{
		Sources:     []string{SourceManaged, SourceEgressCallout},
		Plane:       f.Plane,
		PrincipalID: f.PrincipalID,
		Visibility:  f.Visibility,
	}
	if !f.Since.IsZero() {
		scan.Since = f.Since.Add(-correlationWindow)
	}
	if !f.Until.IsZero() {
		scan.Until = f.Until.Add(correlationWindow)
	}
	result, err := Walk(ctx, store, tenant, Query{Filter: scan}, summaryWalkLimits(), func(ctx context.Context, records []Record) error {
		for _, r := range records {
			keys.AddManaged(r)
		}
		return nil
	})
	return keys, result, err
}

func hasSource(sources []string, target string) bool {
	for _, s := range sources {
		if s == target {
			return true
		}
	}
	return false
}

func summaryNotes(reportedOnly, split, merged, reported, keysTruncated, runCorrelation bool) []string {
	var notes []string
	switch {
	case reportedOnly:
		notes = append(notes, "Reported records are included whether or not a managed record describes the same request; do not add these totals to managed totals.")
	case split && reported:
		notes = append(notes, "Managed and reported records are separate groups and are not added together. Reported records that share a trace, client request id or request id with a managed record are left out.")
	case merged && reported:
		notes = append(notes, "Managed and reported records are combined. Reported records that share no correlation key with a managed record may describe requests that are also counted as managed.")
	}
	if keysTruncated && runCorrelation {
		notes = append(notes, "The managed records scanned for correlation were truncated, so some correlated reported records may be included.")
	}
	return notes
}

func summaryWalkLimits() pagination.Limits {
	return pagination.Limits{PageSize: MaxLimit, MaxPages: MaxSummaryPages, MaxRecords: MaxSummaryRecords, MaxScanned: MaxSummaryScanned}
}
