package api

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// QuotaUnpriced names a model whose calls the plan's price books do not
// price, and why. Their cost stays unknown: a cost budget refuses them, or
// flags them under allow_and_flag. They are never counted as zero.
type QuotaUnpriced struct {
	Resource string `json:"resource"`
	Model    string `json:"model"`
	Reason   string `json:"reason"`
}

// quotaPlanMaxPriceBooks is QuotaPlex's bound on price books in one policy.
const quotaPlanMaxPriceBooks = 64

// usageLedgerProvider is the provider the usage ledger records for a model
// surface's calls. A saved price that names a provider matches only this.
func usageLedgerProvider(s modelapi.Surface) string {
	switch {
	case s.Provider != nil:
		return s.Provider.ID
	case s.IsCloudCodePA():
		return modelapi.ProviderCloudCodePA
	case s.IsBusinessAICode():
		return modelapi.ProviderBusinessAICode
	}
	return s.Publisher
}

// quotaPriceProfiles are the binding profiles whose native counters have a
// reviewed mapping to the usage ledger's price meters (see quotaPriceMeter).
var quotaPriceProfiles = map[string]bool{
	quotaProfileRequests: true, quotaProfileGemini: true, quotaProfileGeminiAgentic: true, quotaProfileInteraction: true,
	quotaProfileOpenAI: true, quotaProfileOpenAIAgentic: true, quotaProfileAnthropic: true, quotaProfileAnthropicAgentic: true,
	quotaProfileBedrockConverse: true, quotaProfileBedrockConverseAgentic: true, quotaProfileVertexOpenAI: true, quotaProfileEmbedding: true,
}

// selectQuotaPrice picks the saved price the usage ledger would apply to a
// standard, non-batch call of the model now, or says why no price book can
// be made from the saved prices.
func selectQuotaPrice(prices []usageledger.Price, model, provider string, now time.Time) (usageledger.Price, string) {
	var applicable []usageledger.Price
	for _, p := range prices {
		if p.ModelID != model || (p.Provider != "" && p.Provider != provider) {
			continue
		}
		if p.EffectiveUntil != nil && !now.Before(*p.EffectiveUntil) {
			continue // ended
		}
		applicable = append(applicable, p)
	}
	if len(applicable) == 0 {
		return usageledger.Price{}, "no saved model-price applies to this model"
	}
	for _, p := range applicable {
		switch {
		case len(p.Tiers) > 0:
			return usageledger.Price{}, fmt.Sprintf("saved price %s has context-length tiers, which a price book cannot express", p.ID)
		case p.Batch != nil || p.ServiceTier != "" || p.ImageSize != "" || p.ImageQuality != "":
			return usageledger.Price{}, fmt.Sprintf("saved price %s has a batch, service tier or image selector, which a price book cannot express", p.ID)
		case p.EffectiveFrom != nil && p.EffectiveFrom.After(now):
			return usageledger.Price{}, fmt.Sprintf("saved price %s takes effect at %s, and a price book cannot start later", p.ID, p.EffectiveFrom.UTC().Format(time.RFC3339))
		case p.EffectiveUntil != nil:
			return usageledger.Price{}, fmt.Sprintf("saved price %s ends at %s, and a price book has no end date", p.ID, p.EffectiveUntil.UTC().Format(time.RFC3339))
		}
	}
	// The ledger's rule: a price that names the provider wins over one that
	// does not; any remaining tie is no price.
	var best []usageledger.Price
	for _, p := range applicable {
		if p.Provider != "" {
			best = append(best, p)
		}
	}
	if len(best) == 0 {
		best = applicable
	}
	if len(best) != 1 {
		return usageledger.Price{}, "several saved prices apply to this model equally, so the ledger cannot choose one either"
	}
	return best[0], ""
}

// quotaPriceMeters maps each policy meter a binding counts to the ledger
// price meter that charges the same tokens, the way the ledger prices a
// record (pkg/usageledger Estimate): input_tokens is charged for the input
// left after the priced cache subsets, an unpriced cache read is charged at
// the input rate, and a cache-write TTL without its own price is charged at
// the cache_write_tokens rate (the long TTLs need their own). A counted
// quantity without a price, or a non-zero price the binding cannot count,
// leaves the binding unpriced.
func quotaPriceMeters(b QuotaBinding, p usageledger.Price) (map[string]string, string) {
	if !quotaPriceProfiles[b.Profile] {
		return nil, fmt.Sprintf("the %s profile has no reviewed mapping to saved price meters", b.Profile)
	}
	has := func(meter string) bool { _, ok := p.Meters[meter]; return ok }
	natives := make([]string, 0, len(b.Meters))
	for native := range b.Meters {
		natives = append(natives, native)
	}
	sort.Strings(natives)
	out, counted := map[string]string{}, map[string]bool{}
	for _, native := range natives {
		var meter string
		switch native {
		case "requests":
			if !has(usageledger.MeterRequests) {
				continue // the price charges nothing per request
			}
			meter = usageledger.MeterRequests
		case "uncached_input_tokens":
			meter = usageledger.MeterInput
		case "cached_tokens":
			meter = usageledger.MeterInput
			if has(usageledger.MeterCacheRead) {
				meter = usageledger.MeterCacheRead
			}
		case "input_tokens":
			if has(usageledger.MeterCacheRead) || has(usageledger.MeterCacheWrite) {
				return nil, fmt.Sprintf("saved price %s prices cached input separately, and this operation reports total input only", p.ID)
			}
			meter = usageledger.MeterInput
		case "output_tokens":
			meter = usageledger.MeterOutput
		case "thought_tokens":
			meter = usageledger.MeterReasoning
		case "cache_write_tokens", usageledger.CounterCacheWrite1h, usageledger.CounterCacheWrite12h:
			meter = native
		case usageledger.CounterCacheWrite5m, usageledger.CounterCacheWrite30m:
			meter = usageledger.MeterCacheWrite
			if has(native) {
				meter = native
			}
		default:
			return nil, fmt.Sprintf("the binding counts %s, which has no reviewed price meter", native)
		}
		if !has(meter) {
			return nil, fmt.Sprintf("saved price %s does not price %s, which the binding counts as %s", p.ID, meter, native)
		}
		out[b.Meters[native]], counted[meter] = meter, true
	}
	charged := make([]string, 0, len(p.Meters))
	for meter, rate := range p.Meters {
		if !counted[meter] && rate.Numerator != 0 {
			charged = append(charged, meter)
		}
	}
	if len(charged) > 0 {
		sort.Strings(charged)
		if b.Profile == quotaProfileRequests {
			return nil, fmt.Sprintf("the binding counts requests only, and saved price %s charges %s", p.ID, strings.Join(charged, ", "))
		}
		return nil, fmt.Sprintf("saved price %s charges %s, which the binding does not count", p.ID, strings.Join(charged, ", "))
	}
	if len(out) == 0 {
		return nil, fmt.Sprintf("saved price %s prices nothing the binding counts", p.ID)
	}
	return out, ""
}

// quotaPriceGroup is the bindings one price book applies to: every model
// binding with the same provider, surface and model version, which is what
// admission puts on the target (Target.ModelVersion is the binding's).
type quotaPriceGroup struct {
	match    quotaplex.Match
	bindings []QuotaBinding
	model    string
	price    usageledger.Price
	meters   map[string]string // policy meter -> ledger price meter
	reason   string
}

func quotaMatchesOverlap(a, b quotaplex.Match) bool {
	pairs := [][2]string{{a.Plane, b.Plane}, {a.Provider, b.Provider}, {a.ResourceID, b.ResourceID}, {a.Operation, b.Operation}, {a.PoolID, b.PoolID},
		{a.BillingAccount, b.BillingAccount}, {a.Region, b.Region}, {a.ModelVersion, b.ModelVersion}, {a.AccessPointID, b.AccessPointID}, {a.CallerKind, b.CallerKind}, {a.ClientID, b.ClientID}}
	for _, p := range pairs {
		if p[0] != "" && p[1] != "" && p[0] != p[1] {
			return false
		}
	}
	return true
}

// quotaBookContent is a price book without its revision, in a canonical
// order, for comparing what a book charges.
func quotaBookContent(book quotaplex.PriceBook) string {
	prices := append([]quotaplex.UnitPrice(nil), book.Prices...)
	sort.Slice(prices, func(i, j int) bool {
		if prices[i].MeterID != prices[j].MeterID {
			return prices[i].MeterID < prices[j].MeterID
		}
		return prices[i].MoneyMeterID < prices[j].MoneyMeterID
	})
	discounts := append([]quotaplex.ContractDiscount(nil), book.Discounts...)
	for i := range discounts {
		discounts[i].EffectiveFrom = discounts[i].EffectiveFrom.UTC()
		if u := discounts[i].EffectiveUntil; u != nil {
			v := u.UTC()
			discounts[i].EffectiveUntil = &v
		}
	}
	sort.Slice(discounts, func(i, j int) bool { return discounts[i].EffectiveFrom.Before(discounts[j].EffectiveFrom) })
	raw, _ := json.Marshal(struct {
		ID        string
		Match     quotaplex.Match
		Prices    []quotaplex.UnitPrice
		Discounts []quotaplex.ContractDiscount
	}{book.ID, book.Match, prices, discounts})
	return string(raw)
}

// priceQuotaDeployment renders price books from the tenant's saved
// model-price records for the plan's model bindings, so budgets and the usage
// ledger read one price. A model whose price cannot be applied exactly is
// listed in plan.Unpriced and gets no book. Books of the policy that the plan
// does not regenerate are kept as they are; a regenerated book keeps its
// revision while its price is unchanged and gets a higher one when it
// changes.
func priceQuotaDeployment(plan *QuotaDeploymentPlan, policy *quotaplex.Policy, saved quotaPlanResources, now time.Time) {
	q := &quotaPricer{plan: plan, policy: policy, saved: saved, now: now, seen: map[QuotaUnpriced]bool{}, groups: map[string]*quotaPriceGroup{}}
	q.groupBindings()
	q.ensureMoneyMeter()
	ids, taken := q.assignIDs()
	books, removed := q.renderBooks(ids, taken)
	q.assemble(books, removed, ids)
}

// quotaPricer is the state of one priceQuotaDeployment call.
type quotaPricer struct {
	plan   *QuotaDeploymentPlan
	policy *quotaplex.Policy
	saved  quotaPlanResources
	now    time.Time
	seen   map[QuotaUnpriced]bool
	groups map[string]*quotaPriceGroup
	keys   []string // sorted group keys
}

func (q *quotaPricer) report(resource, model, reason string) {
	u := QuotaUnpriced{Resource: resource, Model: model, Reason: reason}
	if !q.seen[u] {
		q.seen[u] = true
		q.plan.Unpriced = append(q.plan.Unpriced, u)
	}
}

// groupBindings groups the model bindings by provider, surface and model
// version, the match of one price book, and picks each group's saved price.
func (q *quotaPricer) groupBindings() {
	surfaces := map[string]ModelConnection{}
	for _, c := range q.saved.Surfaces {
		surfaces[c.Surface.ID] = c
	}
	for _, b := range q.plan.Bindings {
		c, ok := surfaces[b.ResourceID]
		if b.Plane != "llmplex" || !ok {
			continue
		}
		provider := usageLedgerProvider(c.Surface)
		if b.ModelVersion == "" {
			if b.Model != "" { // calls that name no model have no model price
				q.reportUnversioned(b, provider)
			}
			continue
		}
		key := b.Provider + "\x00" + b.ResourceID + "\x00" + b.ModelVersion
		g := q.groups[key]
		if g == nil {
			g = &quotaPriceGroup{match: quotaplex.Match{Plane: "llmplex", Provider: b.Provider, ResourceID: b.ResourceID, ModelVersion: b.ModelVersion}, model: b.Model}
			q.groups[key] = g
		}
		g.bindings = append(g.bindings, b)
		if g.reason == "" {
			q.addToGroup(g, b, provider)
		}
	}
	q.keys = make([]string, 0, len(q.groups))
	for key := range q.groups {
		q.keys = append(q.keys, key)
	}
	sort.Strings(q.keys)
}

func (q *quotaPricer) reportUnversioned(b QuotaBinding, provider string) {
	price, reason := selectQuotaPrice(q.saved.Prices, b.Model, provider, q.now)
	if reason == "" {
		if _, reason = quotaPriceMeters(b, price); reason == "" {
			reason = "the binding has no model_version, so a price book cannot tell this model's calls from the surface's other calls"
		}
	}
	q.report(b.ResourceID, b.Model, reason)
}

func (q *quotaPricer) addToGroup(g *quotaPriceGroup, b QuotaBinding, provider string) {
	if b.Model != g.model || b.Model == "" {
		g.reason = fmt.Sprintf("the bindings of model version %s do not all name the same model", b.ModelVersion)
		return
	}
	if g.price.ID == "" {
		if g.price, g.reason = selectQuotaPrice(q.saved.Prices, b.Model, provider, q.now); g.reason != "" {
			return
		}
	}
	meters, reason := quotaPriceMeters(b, g.price)
	switch {
	case reason != "":
		g.reason = fmt.Sprintf("binding %s: %s", b.ID, reason)
	case g.meters == nil:
		g.meters = meters
	case !sameStringMap(g.meters, meters):
		g.reason = fmt.Sprintf("the bindings of model version %s map different meters, and one price book applies to all of them", b.ModelVersion)
	}
}

// refuseAll gives every group still priceable the same reason.
func (q *quotaPricer) refuseAll(reason string) {
	for _, key := range q.keys {
		if g := q.groups[key]; g.reason == "" {
			g.reason = reason
		}
	}
}

// ensureMoneyMeter adds a money meter to a policy that has none when every
// price that can be applied shares a currency and scale.
func (q *quotaPricer) ensureMoneyMeter() {
	for _, m := range q.policy.Meters {
		if m.Unit == "money" {
			return
		}
	}
	kinds := map[string]usageledger.Price{}
	for _, key := range q.keys {
		if g := q.groups[key]; g.reason == "" {
			kinds[fmt.Sprintf("%s at scale %d", g.price.Currency, g.price.Scale)] = g.price
		}
	}
	switch len(kinds) {
	case 0:
	case 1:
		for _, p := range kinds {
			id := strings.ToLower(p.Currency)
			if _, taken := q.policy.Meters[id]; taken {
				q.plan.Warnings = append(q.plan.Warnings, fmt.Sprintf("no price book was rendered: the policy's meter %q is not a money meter", id))
				q.refuseAll(fmt.Sprintf("the policy's meter %q is not a money meter", id))
				return
			}
			meters := make(map[string]quotaplex.Meter, len(q.policy.Meters)+1)
			for k, v := range q.policy.Meters {
				meters[k] = v
			}
			meters[id] = quotaplex.Meter{ID: id, Unit: "money", Currency: p.Currency, Scale: p.Scale}
			q.policy.Meters = meters
		}
	default:
		names := make([]string, 0, len(kinds))
		for name := range kinds {
			names = append(names, name)
		}
		sort.Strings(names)
		q.refuseAll(fmt.Sprintf("saved prices use several currencies or scales (%s), and the policy has no money meter to choose one", strings.Join(names, ", ")))
	}
}

// moneyOf is the policy's one money meter in the price's currency and scale.
func (q *quotaPricer) moneyOf(p usageledger.Price) (string, string) {
	var found []string
	for id, m := range q.policy.Meters {
		if m.Unit == "money" && m.Currency == p.Currency && m.Scale == p.Scale {
			found = append(found, id)
		}
	}
	switch len(found) {
	case 1:
		return found[0], ""
	case 0:
		return "", fmt.Sprintf("saved price %s is in %s at scale %d, and the policy has no money meter in that currency and scale", p.ID, p.Currency, p.Scale)
	}
	return "", fmt.Sprintf("the policy has several money meters in %s at scale %d", p.Currency, p.Scale)
}

func (q *quotaPricer) assignIDs() (ids map[string]string, taken map[string]bool) {
	ids = map[string]string{} // group key -> book id
	taken = map[string]bool{}
	for _, key := range q.keys {
		g := q.groups[key]
		id := quotaPlanID("price", g.match.ResourceID, g.model)
		if g.model == "" || taken[id] {
			id = quotaPlanID("price", g.match.ResourceID, g.model, g.match.ModelVersion)
		}
		ids[key], taken[id] = id, true
	}
	return ids, taken
}

func (q *quotaPricer) renderBooks(ids map[string]string, taken map[string]bool) (books map[string]quotaplex.PriceBook, removed map[string]string) {
	base := map[string]quotaplex.PriceBook{}
	for _, book := range q.policy.PriceBooks {
		base[book.ID] = book
	}
	books = map[string]quotaplex.PriceBook{}
	removed = map[string]string{}
	for _, key := range q.keys {
		g, id := q.groups[key], ids[key]
		book := q.renderBook(g, id, base, taken)
		if g.reason != "" {
			q.report(g.match.ResourceID, g.model, g.reason)
			if _, ok := base[id]; ok {
				removed[id] = g.reason
			}
			continue
		}
		book.Revision = q.policy.Revision
		if existing, ok := base[id]; ok {
			if quotaBookContent(existing) == quotaBookContent(book) {
				book = existing
			} else if existing.Revision >= book.Revision {
				book.Revision = existing.Revision + 1
			}
		}
		books[id] = book
	}
	return books, removed
}

// renderBook converts a group's price into a book, or sets g.reason.
func (q *quotaPricer) renderBook(g *quotaPriceGroup, id string, base map[string]quotaplex.PriceBook, taken map[string]bool) quotaplex.PriceBook {
	var book quotaplex.PriceBook
	if g.reason != "" {
		return book
	}
	money, reason := q.moneyOf(g.price)
	if g.reason = reason; reason != "" {
		return book
	}
	meterMap := make(map[string]string, len(g.meters))
	for policyMeter, ledgerMeter := range g.meters {
		meterMap[policyMeter] = ledgerMeter
	}
	book, err := QuotaPriceBookFromModelPrice(id, 1, g.match, g.price, money, meterMap)
	if err != nil {
		g.reason = fmt.Sprintf("saved price %s cannot be converted: %v", g.price.ID, err)
		return book
	}
	for other, existing := range base {
		if other != id && !taken[other] && quotaMatchesOverlap(existing.Match, g.match) {
			g.reason = fmt.Sprintf("price book %s of the policy already matches these calls", other)
			break
		}
	}
	return book
}

// assemble keeps the policy's other books, adds the generated ones up to the
// limit and sorts what the plan reports.
func (q *quotaPricer) assemble(books map[string]quotaplex.PriceBook, removed, ids map[string]string) {
	var out []quotaplex.PriceBook
	for _, book := range q.policy.PriceBooks {
		if _, regenerated := books[book.ID]; regenerated {
			continue
		}
		if reason, gone := removed[book.ID]; gone {
			q.plan.Warnings = append(q.plan.Warnings, fmt.Sprintf("price book %s is left out: %s", book.ID, reason))
			continue
		}
		out = append(out, book)
	}
	generated := make([]string, 0, len(books))
	for id := range books {
		generated = append(generated, id)
	}
	sort.Strings(generated)
	for _, id := range generated {
		if len(out) >= quotaPlanMaxPriceBooks {
			for _, key := range q.keys {
				if ids[key] == id {
					q.report(q.groups[key].match.ResourceID, q.groups[key].model, fmt.Sprintf("the policy holds at most %d price books", quotaPlanMaxPriceBooks))
				}
			}
			continue
		}
		out = append(out, books[id])
		q.plan.PriceBooks = append(q.plan.PriceBooks, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	q.policy.PriceBooks = out
	sort.Slice(q.plan.Unpriced, func(i, j int) bool {
		a, b := q.plan.Unpriced[i], q.plan.Unpriced[j]
		if a.Resource != b.Resource {
			return a.Resource < b.Resource
		}
		if a.Model != b.Model {
			return a.Model < b.Model
		}
		return a.Reason < b.Reason
	})
}

func sameStringMap(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
