package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/deploy"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/internal/secrets"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func llmReadJSON(r *http.Request, out any) error {
	raw, err := io.ReadAll(io.LimitReader(r.Body, (1<<20)+1))
	if err != nil || len(raw) > 1<<20 {
		return fmt.Errorf("bounded JSON required")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(out) != nil || d.Decode(new(any)) != io.EOF {
		return fmt.Errorf("one typed JSON object required")
	}
	return nil
}

var (
	llmDNSLabel      = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$`)
	llmHostLabel     = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
	llmPathSegment   = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	llmHexLabel      = regexp.MustCompile(`^0[xX][0-9A-Fa-f]+$`)
	llmNAT64Prefix   = netip.MustParsePrefix("64:ff9b::/96")
	llmBlockedRanges = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("169.254.0.0/16"),
		netip.MustParsePrefix("100.100.100.200/32"),
		netip.MustParsePrefix("168.63.129.16/32"),
		netip.MustParsePrefix("198.18.0.0/15"),
		netip.MustParsePrefix("240.0.0.0/4"),
		netip.MustParsePrefix("fd00:ec2::254/128"),
		netip.MustParsePrefix("fd20:ce::254/128"),
	}
)

func llmAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func validateProviderBaseURL(raw string) error {
	if raw == "" || len(raw) > 2048 || strings.TrimSpace(raw) != raw || strings.ContainsAny(raw, " \t\r\n\\%?#") {
		return fmt.Errorf("provider base URL must be a clean HTTP(S) endpoint without credentials, query, fragment or percent-encoding")
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return fmt.Errorf("provider base URL contains control characters")
		}
	}
	if !strings.HasPrefix(raw, "https://") && !strings.HasPrefix(raw, "http://") {
		return fmt.Errorf("provider base URL requires canonical lowercase https:// scheme (or http:// on literal loopback)")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(u.Host, "@") || strings.Contains(u.Host, "%") {
		return fmt.Errorf("provider base URL must be an HTTP(S) endpoint without credentials, query or fragment")
	}
	if strings.HasSuffix(u.Host, ":") {
		return fmt.Errorf("provider base URL has an empty port")
	}
	if port := u.Port(); port != "" {
		n, perr := strconv.Atoi(port)
		if perr != nil || n < 1 || n > 65535 || port[0] == '0' {
			return fmt.Errorf("provider base URL has an invalid port")
		}
	}
	host := u.Hostname()
	if host == "" || len(host) > 253 || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") || strings.Contains(host, "..") {
		return fmt.Errorf("provider base URL has an invalid hostname")
	}
	lowerHost := strings.ToLower(host)
	if lowerHost == "metadata.google.internal" || strings.HasSuffix(lowerHost, ".metadata.google.internal") ||
		lowerHost == "metadata.goog" || strings.HasSuffix(lowerHost, ".metadata.goog") ||
		strings.HasSuffix(lowerHost, ".localhost") {
		return fmt.Errorf("provider base URL host is disallowed")
	}
	literalLoopback := false
	if addr, aerr := netip.ParseAddr(host); aerr == nil {
		if strings.HasPrefix(u.Host, "[") && !addr.Is6() {
			return fmt.Errorf("provider base URL brackets a non-IPv6 literal")
		}
		if host == "127.0.0.1" || (host == "::1" && strings.HasPrefix(u.Host, "[::1]")) {
			literalLoopback = true
		}
		check := addr.Unmap()
		fromNAT64 := false
		if check.Is6() && llmNAT64Prefix.Contains(check) {
			b := check.As16()
			check = netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})
			fromNAT64 = true
		}
		if !check.IsValid() || check.IsUnspecified() || check.IsMulticast() || check.IsLinkLocalUnicast() || check.IsLinkLocalMulticast() || (fromNAT64 && check.IsLoopback()) {
			return fmt.Errorf("provider base URL IP address is not allowed")
		}
		for _, pfx := range llmBlockedRanges {
			if pfx.Contains(check) {
				return fmt.Errorf("provider base URL IP address is disallowed")
			}
		}
	} else {
		if strings.HasPrefix(u.Host, "[") || strings.Contains(host, ":") {
			return fmt.Errorf("provider base URL has a malformed IP literal")
		}
		if lowerHost == "localhost" {
			literalLoopback = true
		}
		labels := strings.Split(host, ".")
		for _, label := range labels {
			if !llmHostLabel.MatchString(label) {
				return fmt.Errorf("provider base URL has an invalid hostname")
			}
		}
		last := labels[len(labels)-1]
		if llmAllDigits(last) || llmHexLabel.MatchString(last) {
			return fmt.Errorf("provider base URL has a non-canonical numeric host")
		}
	}
	if u.Scheme == "http" && !literalLoopback {
		return fmt.Errorf("provider base URL requires https:// (plain http:// is allowed only on literal loopback)")
	}
	if u.Path != "" && u.Path != "/" {
		if !strings.HasPrefix(u.Path, "/") || strings.Contains(u.Path, "//") {
			return fmt.Errorf("provider base URL has an invalid path")
		}
		trimmed := strings.TrimSuffix(u.Path, "/")
		for _, seg := range strings.Split(trimmed[1:], "/") {
			if seg == "" || seg == "." || seg == ".." || strings.Contains(seg, "..") || !llmPathSegment.MatchString(seg) {
				return fmt.Errorf("provider base URL has an invalid path segment")
			}
		}
	}
	return nil
}

func llmResourceName(s string) bool {
	if s == "" || len(s) > 253 {
		return false
	}
	for _, label := range strings.Split(s, ".") {
		if len(label) > 63 || !llmDNSLabel.MatchString(label) {
			return false
		}
	}
	return true
}

func (h *LLMHandler) validateProvider(ctx context.Context, p models.ProviderConfig) error {
	if !llmResourceName(p.Provider) || p.SecretRef != "" && !llmResourceName(p.SecretRef) || p.Enabled && p.SecretRef == "" {
		return fmt.Errorf("provider and enabled provider Kubernetes credential reference must be valid resource names")
	}
	if p.BaseURL != "" {
		if err := validateProviderBaseURL(p.BaseURL); err != nil {
			return err
		}
	}
	if len(p.DisplayName) > 512 || len(p.Region) > 128 || len(p.ProjectID) > 256 || strings.ContainsAny(p.DisplayName+p.Region+p.ProjectID, "\x00\r\n") {
		return fmt.Errorf("invalid provider metadata")
	}
	if h.secrets != nil && p.SecretRef != "" {
		// Deployments let the API read only Secret Manager secrets whose ID
		// starts with secrets.IDPrefix (an IAM condition), so any other name
		// would fail as a bare permission error. Refuse it up front instead.
		if !strings.HasPrefix(p.SecretRef, secrets.IDPrefix) {
			return fmt.Errorf("credential reference %q must start with %q: the API may only read Secret Manager secrets with that prefix (Terraform variable api_secret_prefix)", p.SecretRef, secrets.IDPrefix)
		}
		exists, err := h.secrets.Exists(ctx, p.SecretRef)
		if status.Code(err) == codes.PermissionDenied {
			return fmt.Errorf("credential reference %q cannot be checked: the API is not permitted to read it; secrets it reads must start with %q", p.SecretRef, secrets.IDPrefix)
		}
		if err != nil {
			return fmt.Errorf("credential reference validation is unavailable")
		}
		if !exists {
			return fmt.Errorf("credential reference does not exist in configured Secret Manager")
		}
	}
	return nil
}

// Explicit provider registrations constrain new routes. Unregistered providers
// retain legacy operator-managed Kubernetes secret defaults for compatibility.
func (h *LLMHandler) resolveProviders(ctx context.Context, c *models.LLMRouteConfig, providers map[string]models.ProviderConfig) error {
	for i, b := range c.Backends {
		if !b.Enabled {
			continue
		}
		if p, registered := providers[b.Provider]; registered {
			if !p.Enabled {
				return fmt.Errorf("enabled backend uses a disabled registered provider")
			}
			if b.SecretRef == "" {
				c.Backends[i].SecretRef = p.SecretRef
			}
		}
	}
	return nil
}

func (h *LLMHandler) routeManifests(ctx context.Context, c *models.LLMRouteConfig) ([]deploy.Manifest, error) {
	if len(c.Backends) > 128 || len(c.Fallbacks) > 32 {
		return nil, fmt.Errorf("route backend or fallback inventory exceeds supported limits")
	}
	configured, err := h.store.ListProviderConfigs(ctx)
	if err != nil {
		return nil, fmt.Errorf("provider configurations unavailable")
	}
	providers := map[string]models.ProviderConfig{}
	for _, p := range configured {
		providers[p.Provider] = p
	}
	if err := h.resolveProviders(ctx, c, providers); err != nil {
		return nil, err
	}
	fallbacks := map[string]*models.LLMRouteConfig{}
	for _, id := range c.Fallbacks {
		if id == c.ModelID || fallbacks[id] != nil || !llmResourceName("llm-"+id) || id == "" {
			return nil, fmt.Errorf("fallbacks must be distinct valid route model identifiers")
		}
		f, err := h.store.GetRouteConfig(ctx, id)
		if err != nil || f == nil || f.ActivationPending || f.DeletionPending {
			return nil, fmt.Errorf("fallback model requires a saved route configuration")
		}
		copy := *f
		copy.Backends = append([]models.LLMBackend(nil), f.Backends...)
		if err := h.resolveProviders(ctx, &copy, providers); err != nil {
			return nil, err
		}
		fallbacks[id] = &copy
	}
	return deploy.GenerateRoutesWithFallbacksInNamespaceChecked(c, h.gatewayName, h.gatewayNamespace(), fallbacks)
}

func backendNames(c *models.LLMRouteConfig) []string {
	if c == nil {
		return nil
	}
	var names []string
	for _, b := range c.Backends {
		if b.Enabled {
			name, err := deploy.LLMBackendName(c.ModelID, b.Provider, c.BackendNamingVersion)
			if err == nil {
				names = append(names, name)
			}
		}
	}
	return names
}

func sameBackendNames(a, b *models.LLMRouteConfig) bool {
	one, two := backendNames(a), backendNames(b)
	slices.Sort(one)
	slices.Sort(two)
	return slices.Equal(one, two)
}

func ownedRetiredBackend(model, name string) bool {
	return deploy.LLMBackendOwnedByModel(model, name)
}

// Legacy concatenated names are not injective across arbitrary model/provider
// pairs. Preserve deployed names, but refuse collisions with every other saved
// active or retired inventory before writing or deleting a backend.
func (h *LLMHandler) checkBackendOwnership(ctx context.Context, model string, names []string) error {
	routes, err := h.store.ListRouteConfigs(ctx)
	if err != nil {
		return err
	}
	for _, route := range routes {
		if route.ModelID == model {
			continue
		}
		claimed := append(backendNames(&route), route.RetiredBackends...)
		for _, name := range names {
			if slices.Contains(claimed, name) {
				return fmt.Errorf("backend name is claimed by another route")
			}
		}
	}
	return nil
}

func (h *LLMHandler) setRetiredBackends(previous, next *models.LLMRouteConfig) error {
	next.RetiredBackends = nil // caller metadata never supplies deletion authority
	if previous == nil {
		return nil
	}
	active := backendNames(next)
	retired := append(append([]string{}, previous.RetiredBackends...), backendNames(previous)...)
	for _, name := range retired {
		if !ownedRetiredBackend(next.ModelID, name) {
			return fmt.Errorf("saved backend cleanup inventory does not match route ownership")
		}
		if !slices.Contains(active, name) && !slices.Contains(next.RetiredBackends, name) {
			next.RetiredBackends = append(next.RetiredBackends, name)
		}
	}
	return nil
}

func (h *LLMHandler) cleanupBackends(ctx context.Context, previous, next *models.LLMRouteConfig) error {
	var names []string
	if next == nil {
		names = append(append([]string{}, previous.RetiredBackends...), backendNames(previous)...)
	} else {
		names = next.RetiredBackends
	}
	model := previous.ModelID
	if next != nil {
		model = next.ModelID
	}
	if err := h.checkBackendOwnership(ctx, model, names); err != nil {
		return err
	}
	for _, name := range names {
		if !ownedRetiredBackend(model, name) {
			return fmt.Errorf("backend cleanup ownership mismatch")
		}
		if err := h.k8s.Delete(ctx, "aigateway.envoyproxy.io/v1alpha1", "AIServiceBackend", name, h.gatewayNamespace()); err != nil {
			return err
		}
	}
	return nil
}

func (h *LLMHandler) routeNotReferenced(ctx context.Context, id string) error {
	routes, err := h.store.ListRouteConfigs(ctx)
	if err != nil {
		return err
	}
	for _, route := range routes {
		if route.ModelID != id && slices.Contains(route.Fallbacks, id) {
			return fmt.Errorf("route is used as a fallback")
		}
	}
	return nil
}

func (h *LLMHandler) providerNotReferenced(ctx context.Context, id string) error {
	routes, err := h.store.ListRouteConfigs(ctx)
	if err != nil {
		return err
	}
	for _, route := range routes {
		for _, backend := range route.Backends {
			if backend.Provider == id && backend.Enabled {
				return fmt.Errorf("provider is used by enabled route")
			}
		}
		for _, version := range []int{0, 2} {
			name, err := deploy.LLMBackendName(route.ModelID, id, version)
			if err == nil && slices.Contains(route.RetiredBackends, name) {
				return fmt.Errorf("provider is still represented by pending backend cleanup")
			}
		}
	}
	return nil
}

func validLLMPrice(n float64) bool { return n >= 0 && !math.IsNaN(n) && !math.IsInf(n, 0) }

func validateLLMUsage(r models.UsageRecord) error {
	if r.ModelID == "" || r.Provider == "" || len(r.ModelID) > 512 || len(r.Provider) > 128 || len(r.ID) > 512 || len(r.AgentID) > 512 || len(r.UserID) > 1024 || strings.ContainsAny(r.ID, "/\x00\r\n") || strings.ContainsAny(r.ModelID+r.Provider+r.AgentID+r.UserID, "\x00\r\n") {
		return fmt.Errorf("bounded model, provider and report identifiers required")
	}
	if (r.InputTokens != nil && *r.InputTokens < 0) ||
		(r.OutputTokens != nil && *r.OutputTokens < 0) ||
		(r.TotalTokens != nil && *r.TotalTokens < 0) ||
		(r.InputTokens != nil && r.OutputTokens != nil && *r.InputTokens > math.MaxInt64-*r.OutputTokens) ||
		r.LatencyMs < 0 || !validLLMPrice(r.CostUSD) {
		return fmt.Errorf("usage counters and reporting cost must be nonnegative and within range")
	}
	if r.Cost != nil {
		if r.Cost.Currency != "USD" || r.Cost.Basis == usageledger.BasisUnknown || r.Cost.Validate() != nil {
			return fmt.Errorf("reporting cost must be a valid non-unknown USD cost")
		}
		if _, ok := costToRat(r.Cost); !ok {
			return fmt.Errorf("reporting cost must be nonnegative and within range")
		}
	}
	return nil
}

func normalizeBudgetCostField(exact **usageledger.Cost, deprecated *float64) error {
	if *exact != nil {
		if (*exact).Currency != "USD" || (*exact).Basis == usageledger.BasisUnknown || (*exact).Validate() != nil {
			return fmt.Errorf("cost budget must be a valid non-unknown USD cost")
		}
		rat, ok := costToRat(*exact)
		if !ok || rat.Sign() < 0 {
			return fmt.Errorf("cost budget must be nonnegative and within range")
		}
		*deprecated = ratToFloat64(rat)
		return nil
	}
	if *deprecated != 0 {
		if !validLLMPrice(*deprecated) {
			return fmt.Errorf("cost budget must be nonnegative and within range")
		}
		*exact = floatToCostUSD(*deprecated, usageledger.BasisReported)
	}
	return nil
}

func normalizeLLMUsageBudget(b *models.UsageBudget) error {
	if b == nil {
		return nil
	}
	if err := normalizeBudgetCostField(&b.MaxDailyCost, &b.MaxDailyCostUSD); err != nil {
		return err
	}
	if err := normalizeBudgetCostField(&b.MaxMonthlyCost, &b.MaxMonthlyCostUSD); err != nil {
		return err
	}
	if !validLLMPrice(b.AlertThreshold) || b.AlertThreshold > 100 {
		return fmt.Errorf("alert threshold must be between 0 and 100")
	}
	return nil
}

func normalizeLLMUsageRecord(r *models.UsageRecord) {
	if r.Cost != nil {
		r.CostUSD = costToFloat64(r.Cost)
		return
	}
	if r.CostUSD > 0 {
		r.Cost = floatToCostUSD(r.CostUSD, usageledger.BasisReported)
	}
}

func exactTemplateUsageCost(inputTok, outputTok int64, inputPrice, outputPrice float64) (*usageledger.Cost, bool) {
	inStr := strconv.FormatFloat(inputPrice, 'f', -1, 64)
	outStr := strconv.FormatFloat(outputPrice, 'f', -1, 64)
	inRat, okIn := new(big.Rat).SetString(inStr)
	outRat, okOut := new(big.Rat).SetString(outStr)
	if !okIn || !okOut || inRat.Sign() < 0 || outRat.Sign() < 0 {
		return nil, false
	}
	million := big.NewRat(1_000_000, 1)
	inCost := new(big.Rat).Mul(big.NewRat(inputTok, 1), inRat)
	inCost.Quo(inCost, million)
	outCost := new(big.Rat).Mul(big.NewRat(outputTok, 1), outRat)
	outCost.Quo(outCost, million)
	total := new(big.Rat).Add(inCost, outCost)
	return ratToFixedCost(total, 6, "USD", usageledger.BasisEstimated), true
}

func llmUsageCutoff(period string, now time.Time) time.Time {
	switch period {
	case "week":
		return now.Add(-7 * 24 * time.Hour)
	case "month":
		return now.Add(-30 * 24 * time.Hour)
	default:
		return now.Add(-24 * time.Hour)
	}
}

func (h *LLMHandler) populateSummaryExactCost(ctx context.Context, summary *models.UsageSummary) {
	if summary == nil || summary.RequestCount == 0 {
		return
	}
	if summary.TotalCost != nil {
		return
	}
	records, err := h.store.ListUsageRecords(ctx, summary.ModelID, summary.AgentID, llmUsageCutoff(summary.Period, time.Now().UTC()), 0)
	if err == nil && len(records) > 0 {
		sum := new(big.Rat)
		scale := uint8(6)
		hasKnown := false
		for _, rec := range records {
			if rec.Cost != nil {
				if r, ok := costToRat(rec.Cost); ok {
					sum.Add(sum, r)
					if rec.Cost.Scale > scale {
						scale = rec.Cost.Scale
					}
					hasKnown = true
				}
				continue
			}
			if rec.CostUSD > 0 {
				if c := floatToCostUSD(rec.CostUSD, usageledger.BasisReported); c != nil {
					if r, ok := costToRat(c); ok {
						sum.Add(sum, r)
						hasKnown = true
					}
				}
			}
		}
		if hasKnown {
			summary.TotalCost = ratToFixedCost(sum, scale, "USD", usageledger.BasisReported)
			return
		}
	}
	if summary.TotalCostUSD > 0 {
		summary.TotalCost = floatToCostUSD(summary.TotalCostUSD, usageledger.BasisReported)
	}
}

func (h *LLMHandler) usageWarnings(w http.ResponseWriter, r *http.Request, record models.UsageRecord) {
	rc, err := h.store.GetRouteConfig(r.Context(), record.ModelID)
	if errors.Is(err, registry.ErrNotFound) {
		return
	}
	if err != nil || rc == nil {
		w.Header().Set("X-LLM-Reporting-Warning", "configuration_unavailable")
		return
	}
	if b := rc.Budget; b != nil {
		h.checkBudgetPeriodWarning(w, r.Context(), record.ModelID, b, "day")
		h.checkBudgetPeriodWarning(w, r.Context(), record.ModelID, b, "month")
	}
	if limits := rc.RateLimit; limits != nil {
		h.checkRateLimitWarnings(w, r.Context(), record.ModelID, limits)
	}
}

func (h *LLMHandler) checkBudgetPeriodWarning(w http.ResponseWriter, ctx context.Context, modelID string, b *models.UsageBudget, period string) {
	summary, err := h.store.GetUsageSummary(ctx, modelID, "", period)
	if err != nil || summary == nil {
		w.Header().Set("X-LLM-Reporting-Warning", "budget_summary_unavailable")
		return
	}
	h.populateSummaryExactCost(ctx, summary)
	limitUSD, limitCost, label := b.MaxDailyCostUSD, b.MaxDailyCost, "daily"
	if period == "month" {
		limitUSD, limitCost, label = b.MaxMonthlyCostUSD, b.MaxMonthlyCost, "monthly"
	}
	limitRat, okLimit := costOrFloatToRat(limitCost, limitUSD)
	sumRat, okSum := costOrFloatToRat(summary.TotalCost, summary.TotalCostUSD)
	if okLimit && limitRat.Sign() > 0 && okSum {
		if sumRat.Cmp(limitRat) > 0 {
			w.Header().Add("X-Budget-Warning", label+"_cost_exceeded")
		} else if b.AlertThreshold > 0 {
			threshRat, okT := new(big.Rat).SetString(strconv.FormatFloat(b.AlertThreshold, 'f', -1, 64))
			if okT {
				warnAt := new(big.Rat).Mul(limitRat, threshRat)
				warnAt.Quo(warnAt, big.NewRat(100, 1))
				if sumRat.Cmp(warnAt) >= 0 {
					w.Header().Add("X-Budget-Warning", label+"_cost_threshold")
				}
			}
		}
	}
	if period == "day" && b.MaxDailyTokens > 0 && summary.TotalTokens > b.MaxDailyTokens {
		w.Header().Add("X-Budget-Warning", "daily_tokens_exceeded")
	}
}

func costOrFloatToRat(c *usageledger.Cost, f float64) (*big.Rat, bool) {
	if c != nil {
		if r, ok := costToRat(c); ok {
			return r, true
		}
	}
	if f > 0 {
		return new(big.Rat).SetString(strconv.FormatFloat(f, 'f', -1, 64))
	}
	return big.NewRat(0, 1), true
}

func (h *LLMHandler) checkRateLimitWarnings(w http.ResponseWriter, ctx context.Context, modelID string, limits *models.ModelRateLimit) {
	recent, err := h.store.ListUsageRecords(ctx, modelID, "", time.Now().Add(-time.Minute), 0)
	if err != nil {
		w.Header().Set("X-LLM-Reporting-Warning", "rate_summary_unavailable")
		return
	}
	if limits.RequestsPerMinute > 0 && len(recent) > limits.RequestsPerMinute {
		w.Header().Add("X-RateLimit-Warning", "requests_per_minute_exceeded")
	}
	var tokens int64
	for _, usage := range recent {
		if usage.TotalTokens == nil {
			continue
		}
		if *usage.TotalTokens < 0 || *usage.TotalTokens > math.MaxInt64-tokens {
			w.Header().Set("X-LLM-Reporting-Warning", "rate_summary_out_of_range")
			return
		}
		tokens += *usage.TotalTokens
	}
	if limits.TokensPerMinute > 0 && tokens > int64(limits.TokensPerMinute) {
		w.Header().Add("X-RateLimit-Warning", "tokens_per_minute_exceeded")
	}
}
