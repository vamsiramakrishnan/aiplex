package billingreconcile

import (
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// LagDays is how many of the newest UTC days (today included) are marked
// incomplete: the Cloud Billing export usually lags 24 to 48 hours.
const LagDays = 2

// Row statuses.
const (
	StatusOK               = "ok"
	StatusOutside          = "outside_tolerance"
	StatusUnverified       = "unverified"
	StatusCurrencyMismatch = "currency_mismatch"
	StatusIncomplete       = "incomplete"
)

// Compare bases: the export's cost before credits, or cost plus credits.
const (
	CompareGross = "gross"
	CompareNet   = "net"
)

// Tolerance is either relative to the billed amount or an absolute amount
// in the row's currency.
type Tolerance struct {
	Text     string
	relative *big.Rat
	absolute *big.Rat
}

// ParseTolerance reads "2%" (relative to the billed amount) or "0.50" (an
// absolute amount in the row's currency).
func ParseTolerance(s string) (Tolerance, error) {
	s = strings.TrimSpace(s)
	if pct, ok := strings.CutSuffix(s, "%"); ok {
		r, ok := new(big.Rat).SetString(strings.TrimSpace(pct))
		if !ok || r.Sign() < 0 || r.Cmp(big.NewRat(100, 1)) > 0 {
			return Tolerance{}, errors.New("--tolerance must be a percentage from 0% to 100%, or a non-negative amount")
		}
		return Tolerance{Text: s, relative: r.Quo(r, big.NewRat(100, 1))}, nil
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok || r.Sign() < 0 {
		return Tolerance{}, errors.New("--tolerance must be a percentage from 0% to 100%, or a non-negative amount")
	}
	return Tolerance{Text: s, absolute: r}, nil
}

// Within reports whether |diff| is inside the tolerance for billed.
func (t Tolerance) Within(billed, diff *big.Rat) bool {
	d := new(big.Rat).Abs(diff)
	limit := new(big.Rat)
	switch {
	case t.relative != nil:
		limit.Mul(t.relative, new(big.Rat).Abs(billed))
	case t.absolute != nil:
		limit.Set(t.absolute)
	}
	return d.Cmp(limit) <= 0
}

// LabelValue is how an AIPlex identifier appears as a Cloud Billing label
// value: lowercase letters, digits, underscores and hyphens, at most 63
// characters. Other characters become underscores.
func LabelValue(id string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(id) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
		if b.Len() >= 63 {
			break
		}
	}
	return b.String()
}

// Options control one comparison.
type Options struct {
	Tolerance Tolerance
	Compare   string
	// Now decides which days are incomplete.
	Now time.Time
}

// Row compares one day, access point, surface and currency.
type Row struct {
	Day         string `json:"day"`
	AccessPoint string `json:"access_point"`
	Surface     string `json:"surface"`
	Currency    string `json:"currency"`
	// Billed is the export amount compared (gross cost, or net with credits).
	Billed        string `json:"billed"`
	BilledGross   string `json:"billed_gross"`
	BilledCredits string `json:"billed_credits"`
	LineItems     int64  `json:"line_items"`
	// AIPlexCost is AIPlex's settled plus estimated cost in this currency.
	AIPlexCost      string `json:"aiplex_cost"`
	AIPlexSettled   string `json:"aiplex_settled"`
	AIPlexEstimated string `json:"aiplex_estimated"`
	AIPlexRecords   int64  `json:"aiplex_records"`
	// AIPlexUnknownCostRecords counts records of this day, access point and
	// surface whose cost AIPlex does not know (in any currency). They are not
	// in AIPlexCost.
	AIPlexUnknownCostRecords int64  `json:"aiplex_unknown_cost_records"`
	Difference               string `json:"difference"`
	Status                   string `json:"status"`
	Incomplete               bool   `json:"incomplete"`
	Note                     string `json:"note,omitempty"`
}

// Unattributed is the export cost of the service without AIPlex labels.
type Unattributed struct {
	Day       string `json:"day"`
	Currency  string `json:"currency"`
	Gross     string `json:"gross"`
	Credits   string `json:"credits"`
	LineItems int64  `json:"line_items"`
}

// Total sums the rows of one currency.
type Total struct {
	Currency                 string `json:"currency"`
	Billed                   string `json:"billed"`
	AIPlexCost               string `json:"aiplex_cost"`
	Difference               string `json:"difference"`
	AIPlexUnknownCostRecords int64  `json:"aiplex_unknown_cost_records"`
	// IncludesUnknown is true when some AIPlex records in these rows have
	// unknown cost: AIPlexCost is then a lower bound.
	IncludesUnknown bool `json:"includes_unknown"`
	// IncludesIncomplete is true when some rows are on incomplete days.
	IncludesIncomplete bool   `json:"includes_incomplete"`
	Unattributed       string `json:"unattributed"`
}

// Report is the result of one comparison.
type Report struct {
	Compare        string         `json:"compare"`
	Tolerance      string         `json:"tolerance"`
	IncompleteFrom string         `json:"incomplete_from"`
	Rows           []Row          `json:"rows"`
	Unattributed   []Unattributed `json:"unattributed"`
	Totals         []Total        `json:"totals"`
	// AIPlexUnknownCostRecords counts, over all rows, AIPlex records whose
	// cost is unknown; none of them is in any AIPlex amount.
	AIPlexUnknownCostRecords int64    `json:"aiplex_unknown_cost_records"`
	Failures                 int      `json:"failures"`
	OK                       bool     `json:"ok"`
	Notes                    []string `json:"notes"`
}

type key struct{ day, ap, surface string }

type ledgerSide struct {
	settled, estimated map[string]*big.Rat
	records, unknown   int64
}

type billedSide struct {
	gross, credits map[string]*big.Rat
	items          map[string]int64
}

func addTo(m map[string]*big.Rat, cur string, v *big.Rat) {
	if m[cur] == nil {
		m[cur] = new(big.Rat)
	}
	m[cur].Add(m[cur], v)
}

// LedgerAmount converts a ledger cost total (minor units at a scale) to a
// decimal.
func LedgerAmount(c usageledger.CostTotal) (*big.Rat, error) {
	n, ok := new(big.Rat).SetString(c.Amount)
	if !ok {
		return nil, fmt.Errorf("ledger amount %q is not a number", c.Amount)
	}
	den := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(c.Scale)), nil)
	return n.Quo(n, new(big.Rat).SetInt(den)), nil
}

// Compare matches billed rows with ledger summary groups that were grouped
// by access_point_id and resource_id (the surface) in day buckets.
func Compare(billed []BilledRow, ledger []usageledger.SummaryGroup, opts Options) (*Report, error) {
	if opts.Compare != CompareGross && opts.Compare != CompareNet {
		return nil, errors.New("compare must be gross or net")
	}
	if opts.Tolerance.relative == nil && opts.Tolerance.absolute == nil {
		return nil, errors.New("a tolerance is required")
	}
	now := opts.Now.UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	incompleteFrom := today.AddDate(0, 0, -(LagDays - 1)).Format("2006-01-02")
	rep := &Report{Compare: opts.Compare, Tolerance: opts.Tolerance.Text, IncompleteFrom: incompleteFrom, Rows: []Row{}, Unattributed: []Unattributed{}, Totals: []Total{}}

	bills := map[key]*billedSide{}
	unattributed := map[[2]string]*Unattributed{}
	unattrAmount := map[[2]string][2]*big.Rat{}
	for _, b := range billed {
		if b.Unattributed {
			k := [2]string{b.Day, b.Currency}
			if unattributed[k] == nil {
				unattributed[k] = &Unattributed{Day: b.Day, Currency: b.Currency}
				unattrAmount[k] = [2]*big.Rat{new(big.Rat), new(big.Rat)}
			}
			unattrAmount[k][0].Add(unattrAmount[k][0], b.Cost)
			unattrAmount[k][1].Add(unattrAmount[k][1], b.Credits)
			unattributed[k].LineItems += b.LineItems
			continue
		}
		k := key{b.Day, LabelValue(b.AccessPoint), LabelValue(b.Surface)}
		if bills[k] == nil {
			bills[k] = &billedSide{gross: map[string]*big.Rat{}, credits: map[string]*big.Rat{}, items: map[string]int64{}}
		}
		addTo(bills[k].gross, b.Currency, b.Cost)
		addTo(bills[k].credits, b.Currency, b.Credits)
		bills[k].items[b.Currency] += b.LineItems
	}

	sides := map[key]*ledgerSide{}
	for _, g := range ledger {
		if g.BucketStart == nil {
			return nil, errors.New("the usage summary has no day buckets")
		}
		k := key{g.BucketStart.UTC().Format("2006-01-02"), LabelValue(g.Key["access_point_id"]), LabelValue(g.Key["resource_id"])}
		s := sides[k]
		if s == nil {
			s = &ledgerSide{settled: map[string]*big.Rat{}, estimated: map[string]*big.Rat{}}
			sides[k] = s
		}
		s.records += g.Records
		s.unknown += g.UnknownCostRecords
		for _, c := range g.Cost {
			amt, err := LedgerAmount(c)
			if err != nil {
				return nil, err
			}
			switch c.Basis {
			case usageledger.BasisSettled:
				addTo(s.settled, c.Currency, amt)
			case usageledger.BasisEstimated:
				addTo(s.estimated, c.Currency, amt)
			default:
				// Any other basis (reported by a harness) is not AIPlex's
				// own cost: it cannot verify the bill, so it counts with
				// the records whose cost is unknown.
				s.unknown += c.Records
			}
		}
	}

	keys := map[key]bool{}
	for k := range bills {
		keys[k] = true
	}
	for k := range sides {
		keys[k] = true
	}
	ordered := make([]key, 0, len(keys))
	for k := range keys {
		ordered = append(ordered, k)
	}
	sort.Slice(ordered, func(i, j int) bool {
		a, b := ordered[i], ordered[j]
		if a.day != b.day {
			return a.day < b.day
		}
		if a.ap != b.ap {
			return a.ap < b.ap
		}
		return a.surface < b.surface
	})

	type totalAcc struct {
		billed, aiplex, unattr *big.Rat
		unknown                int64
		incomplete             bool
	}
	totals := map[string]*totalAcc{}
	acc := func(cur string) *totalAcc {
		if totals[cur] == nil {
			totals[cur] = &totalAcc{billed: new(big.Rat), aiplex: new(big.Rat), unattr: new(big.Rat)}
		}
		return totals[cur]
	}

	for _, k := range ordered {
		b, s := bills[k], sides[k]
		if b == nil {
			b = &billedSide{gross: map[string]*big.Rat{}, credits: map[string]*big.Rat{}, items: map[string]int64{}}
		}
		if s == nil {
			s = &ledgerSide{settled: map[string]*big.Rat{}, estimated: map[string]*big.Rat{}}
		}
		rep.AIPlexUnknownCostRecords += s.unknown
		currencies := map[string]bool{}
		for c := range b.gross {
			currencies[c] = true
		}
		for c := range s.settled {
			currencies[c] = true
		}
		for c := range s.estimated {
			currencies[c] = true
		}
		curList := make([]string, 0, len(currencies))
		for c := range currencies {
			curList = append(curList, c)
		}
		sort.Strings(curList)
		if len(curList) == 0 {
			// Only unknown-cost records on the AIPlex side and no bill.
			curList = []string{""}
		}
		for _, cur := range curList {
			gross, credits := ratOr(b.gross[cur]), ratOr(b.credits[cur])
			compared := new(big.Rat).Set(gross)
			if opts.Compare == CompareNet {
				compared.Add(compared, credits)
			}
			settled, estimated := ratOr(s.settled[cur]), ratOr(s.estimated[cur])
			aiplex := new(big.Rat).Add(settled, estimated)
			diff := new(big.Rat).Sub(aiplex, compared)
			row := Row{
				Day: k.day, AccessPoint: k.ap, Surface: k.surface, Currency: cur,
				Billed: dec(compared), BilledGross: dec(gross), BilledCredits: dec(credits), LineItems: b.items[cur],
				AIPlexCost: dec(aiplex), AIPlexSettled: dec(settled), AIPlexEstimated: dec(estimated),
				AIPlexRecords: s.records, AIPlexUnknownCostRecords: s.unknown, Difference: dec(diff),
			}
			_, billedHas := b.gross[cur]
			ledgerHas := s.settled[cur] != nil || s.estimated[cur] != nil
			switch {
			case cur != "" && billedHas != ledgerHas && otherCurrency(b.gross, s, cur):
				row.Status = StatusCurrencyMismatch
				row.Note = "the other side is in a different currency; amounts are not converted"
			case s.unknown > 0:
				row.Status = StatusUnverified
				row.Note = "AIPlex has records with unknown cost here; its cost is a lower bound"
			case opts.Tolerance.Within(compared, diff):
				row.Status = StatusOK
			default:
				row.Status = StatusOutside
				switch {
				case !billedHas:
					row.Note = "no labelled export rows: labels missing, the export has not caught up, or the surface is not Vertex AI pay-as-you-go"
				case s.records == 0:
					row.Note = "no AIPlex records for these labels"
				}
			}
			if k.day >= incompleteFrom {
				row.Incomplete = true
				if row.Status != StatusOK {
					row.Note = strings.TrimSuffix("the export may not have caught up; "+row.Note, "; ")
				}
				row.Status = StatusIncomplete
			} else if row.Status != StatusOK {
				rep.Failures++
			}
			if cur != "" {
				t := acc(cur)
				t.billed.Add(t.billed, compared)
				t.aiplex.Add(t.aiplex, aiplex)
				t.unknown += s.unknown
				t.incomplete = t.incomplete || row.Incomplete
			}
			rep.Rows = append(rep.Rows, row)
		}
	}

	ukeys := make([][2]string, 0, len(unattributed))
	for k := range unattributed {
		ukeys = append(ukeys, k)
	}
	sort.Slice(ukeys, func(i, j int) bool {
		if ukeys[i][0] != ukeys[j][0] {
			return ukeys[i][0] < ukeys[j][0]
		}
		return ukeys[i][1] < ukeys[j][1]
	})
	for _, k := range ukeys {
		u := unattributed[k]
		u.Gross, u.Credits = dec(unattrAmount[k][0]), dec(unattrAmount[k][1])
		rep.Unattributed = append(rep.Unattributed, *u)
		t := acc(k[1])
		v := new(big.Rat).Set(unattrAmount[k][0])
		if opts.Compare == CompareNet {
			v.Add(v, unattrAmount[k][1])
		}
		t.unattr.Add(t.unattr, v)
	}

	curs := make([]string, 0, len(totals))
	for c := range totals {
		curs = append(curs, c)
	}
	sort.Strings(curs)
	for _, c := range curs {
		t := totals[c]
		rep.Totals = append(rep.Totals, Total{
			Currency: c, Billed: dec(t.billed), AIPlexCost: dec(t.aiplex), Difference: dec(new(big.Rat).Sub(t.aiplex, t.billed)),
			AIPlexUnknownCostRecords: t.unknown, IncludesUnknown: t.unknown > 0, IncludesIncomplete: t.incomplete, Unattributed: dec(t.unattr),
		})
	}
	rep.OK = rep.Failures == 0
	rep.Notes = []string{
		fmt.Sprintf("The billing export lags 24 to 48 hours: rows from %s on are marked incomplete and never fail the run.", incompleteFrom),
		"Totals in different currencies are kept apart; no amount is converted.",
		"Unattributed is export cost of the service with no AIPlex labels (for example Provisioned Throughput, or calls that did not go through AIPlex); it is not compared.",
	}
	return rep, nil
}

func otherCurrency(billed map[string]*big.Rat, s *ledgerSide, cur string) bool {
	if _, ok := billed[cur]; ok {
		for c := range s.settled {
			if c != cur {
				return true
			}
		}
		for c := range s.estimated {
			if c != cur {
				return true
			}
		}
		return false
	}
	for c := range billed {
		if c != cur {
			return true
		}
	}
	return false
}

func ratOr(r *big.Rat) *big.Rat {
	if r == nil {
		return new(big.Rat)
	}
	return r
}

// dec renders an amount with six decimal places, rounded half away from zero.
func dec(r *big.Rat) string { return r.FloatString(6) }
