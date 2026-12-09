package api

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

type tsIDCursor struct {
	TS int64  `json:"t"`
	ID string `json:"i"`
}

func encodeTSIDCursor(t time.Time, id string) string {
	b, _ := json.Marshal(tsIDCursor{TS: t.UTC().UnixNano(), ID: id})
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeTSIDCursor(raw string) (time.Time, string, error) {
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || len(b) == 0 || len(b) > 1024 {
		return time.Time{}, "", fmt.Errorf("invalid cursor")
	}
	var c tsIDCursor
	if err := json.Unmarshal(b, &c); err != nil || c.ID == "" {
		return time.Time{}, "", fmt.Errorf("invalid cursor")
	}
	return time.Unix(0, c.TS).UTC(), c.ID, nil
}

// sliceAfterCursor returns the subslice after a newest-first cursor (ts, id).
func sliceAfterCursor[T any](items []T, afterTS time.Time, afterID string, tsOf func(T) time.Time, idOf func(T) string) []T {
	if afterID == "" {
		return items
	}
	for i, item := range items {
		if idOf(item) == afterID {
			return items[i+1:]
		}
	}
	for i, item := range items {
		if tsOf(item).Before(afterTS) {
			return items[i:]
		}
	}
	return []T{}
}

func decimalFracDigits(raw string) uint8 {
	s := strings.TrimSpace(raw)
	if idx := strings.IndexAny(s, "eE"); idx >= 0 {
		exp, err := strconv.Atoi(s[idx+1:])
		mantissa := s[:idx]
		frac := 0
		if dot := strings.IndexByte(mantissa, '.'); dot >= 0 {
			frac = len(mantissa) - dot - 1
		}
		if err == nil && frac-exp > 0 {
			if n := frac - exp; n > int(usageledger.MaxScale) {
				return usageledger.MaxScale
			} else {
				return uint8(n)
			}
		}
		return 0
	}
	if dot := strings.IndexByte(s, '.'); dot >= 0 {
		n := len(s) - dot - 1
		if n > int(usageledger.MaxScale) {
			return usageledger.MaxScale
		}
		return uint8(n)
	}
	return 0
}

func ratToFixedCost(r *big.Rat, scale uint8, currency, basis string) *usageledger.Cost {
	if r == nil || r.Sign() < 0 {
		return nil
	}
	if scale > usageledger.MaxScale {
		scale = usageledger.MaxScale
	}
	factor := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(scale)), nil)
	scaled := new(big.Rat).Mul(r, new(big.Rat).SetInt(factor))
	num := new(big.Int).Set(scaled.Num())
	den := scaled.Denom()
	q, rem := new(big.Int).QuoRem(num, den, new(big.Int))
	if rem.Sign() > 0 {
		// Round half up for exact decimal representation within scale.
		twiceRem := new(big.Int).Mul(rem, big.NewInt(2))
		if twiceRem.Cmp(den) >= 0 {
			q.Add(q, big.NewInt(1))
		}
	}
	return &usageledger.Cost{
		Currency: currency,
		Basis:    basis,
		Amount:   q.String(),
		Scale:    scale,
	}
}

func ratToFloat64(r *big.Rat) float64 {
	if r == nil {
		return 0
	}
	f, _ := r.Float64()
	return f
}

func costToRat(c *usageledger.Cost) (*big.Rat, bool) {
	if c == nil || c.Basis == usageledger.BasisUnknown || c.Basis == usageledger.BasisCached {
		return nil, false
	}
	if c.Exact != "" {
		if r, ok := new(big.Rat).SetString(c.Exact); ok && r.Sign() >= 0 {
			scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(c.Scale)), nil)
			return r.Quo(r, new(big.Rat).SetInt(scale)), true
		}
	}
	amt, ok := c.AmountInt()
	if !ok {
		return nil, false
	}
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(c.Scale)), nil)
	return new(big.Rat).SetFrac(amt, scale), true
}

func costToFloat64(c *usageledger.Cost) float64 {
	r, ok := costToRat(c)
	if !ok {
		return 0
	}
	return ratToFloat64(r)
}

func floatToCostUSD(v float64, basis string) *usageledger.Cost {
	if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	raw := strconv.FormatFloat(v, 'f', -1, 64)
	r, ok := new(big.Rat).SetString(raw)
	if !ok || r.Sign() < 0 {
		return nil
	}
	scale := decimalFracDigits(raw)
	if scale < 6 {
		scale = 6
	}
	return ratToFixedCost(r, scale, "USD", basis)
}

func addExactUSDCost(cur *usageledger.Cost, raw string) (*usageledger.Cost, float64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return cur, 0, false
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok || r.Sign() < 0 {
		return cur, 0, false
	}
	scale := decimalFracDigits(s)
	if scale < 6 {
		scale = 6
	}
	total := new(big.Rat).Set(r)
	if cur != nil {
		if cur.Scale > scale {
			scale = cur.Scale
		}
		if prev, ok := costToRat(cur); ok {
			total.Add(total, prev)
		}
	}
	return ratToFixedCost(total, scale, "USD", usageledger.BasisReported), ratToFloat64(r), true
}

func sumCostTotalsByCurrencyBasis(groups []usageledger.SummaryGroup) ([]usageledger.CostTotal, *float64) {
	byBasis := map[string][]usageledger.CostTotal{}
	usd := new(big.Rat)
	usdReported := false
	for _, g := range groups {
		for _, c := range g.Cost {
			byBasis[c.Basis] = append(byBasis[c.Basis], c)
			if c.Currency == "USD" {
				if amount, ok := new(big.Int).SetString(c.Amount, 10); ok {
					scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(c.Scale)), nil)
					usd.Add(usd, new(big.Rat).SetFrac(amount, scale))
					usdReported = true
				}
			}
		}
	}
	if len(byBasis) == 0 {
		if usdReported {
			f, _ := usd.Float64()
			return nil, &f
		}
		return nil, nil
	}
	bases := make([]string, 0, len(byBasis))
	for b := range byBasis {
		bases = append(bases, b)
	}
	sort.Strings(bases)
	var totals []usageledger.CostTotal
	for _, b := range bases {
		totals = append(totals, usageledger.SumCostTotals(byBasis[b])...)
	}
	sort.Slice(totals, func(i, j int) bool {
		if totals[i].Currency != totals[j].Currency {
			return totals[i].Currency < totals[j].Currency
		}
		return totals[i].Basis < totals[j].Basis
	})
	var usdPtr *float64
	if usdReported {
		f, _ := usd.Float64()
		usdPtr = &f
	}
	return totals, usdPtr
}
