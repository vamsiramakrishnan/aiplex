// Command baic evaluates native reservation sensitivity offline. It deliberately
// cannot send inference, authorize traffic, or certify provider billing.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"math/big"
	"os"

	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

var counters = []string{"uncached_input_tokens", "cached_tokens", "output_tokens", "thought_tokens"}

type scenario struct {
	Name     string                       `json:"name"`
	Bounds   quotaplex.Vector             `json:"bounds"`
	Prices   []quotaplex.UnitPrice        `json:"prices"`
	Observed *egresscallout.ObservedUsage `json:"observed_usage,omitempty"`
}

type result struct {
	Name            string `json:"name"`
	HoldMicros      int64  `json:"hold_micros"`
	ConcurrentHolds int64  `json:"concurrent_holds"`
	SettledMicros   *int64 `json:"settled_micros,omitempty"`
	SerialCalls     *int64 `json:"serial_calls,omitempty"`
	StrandedMicros  *int64 `json:"stranded_micros,omitempty"`
	Status          string `json:"status"`
}

func reservation(s scenario) (int64, map[string]quotaplex.Meter, error) {
	if len(s.Bounds) != len(counters) || len(s.Prices) != len(counters) {
		return 0, nil, errors.New("require four bounds and four prices")
	}
	meters := map[string]quotaplex.Meter{"usd": {ID: "usd", Unit: "money", Currency: "USD", Scale: 6}}
	var total int64
	for _, id := range counters {
		if s.Bounds[id] <= 0 || s.Bounds[id] > math.MaxInt64-total {
			return 0, nil, fmt.Errorf("missing positive bound for %s", id)
		}
		total += s.Bounds[id]
		meters[id] = quotaplex.Meter{ID: id, Unit: "tokens", Billable: true}
	}
	if s.Bounds["cached_tokens"] > s.Bounds["uncached_input_tokens"] {
		return 0, nil, errors.New("full input bound must cover cached input")
	}
	// PriceUsage is the actual QuotaPlex arithmetic, including one rounding
	// operation after summing exact rational micro-dollar quantities.
	seen := map[string]bool{}
	for _, p := range s.Prices {
		if s.Bounds[p.MeterID] <= 0 || p.MoneyMeterID != "usd" || p.Numerator <= 0 || p.Denominator <= 0 || seen[p.MeterID] {
			return 0, nil, errors.New("require one positive USD price per bounded meter")
		}
		seen[p.MeterID] = true
	}
	// Use the same native invariant against discount under-reservation.
	if err := validatePriceOrder(s.Prices); err != nil {
		return 0, nil, err
	}
	hold, err := quotaplex.PriceUsage(s.Bounds, s.Prices, meters)
	if err != nil {
		return 0, nil, fmt.Errorf("price reservation: %w", err)
	}
	if hold["usd"] <= 0 {
		return 0, nil, errors.New("reservation must be positive")
	}
	return hold["usd"], meters, nil
}

func evaluate(s scenario, budget int64) (result, error) {
	r := result{Name: s.Name, Status: "sensitivity_only"}
	if s.Name == "" || budget <= 0 {
		return r, errors.New("require named scenario and positive budget")
	}
	hold, meters, err := reservation(s)
	if err != nil {
		return r, err
	}
	r.HoldMicros = hold
	r.ConcurrentHolds = budget / r.HoldMicros
	if s.Observed == nil {
		return r, nil
	}
	u := s.Observed
	if !u.CompleteBAICTokens() {
		r.Status = "unknown_usage_retain_hold"
		return r, nil
	}
	actual := quotaplex.Vector{"uncached_input_tokens": *u.InputTokens, "cached_tokens": 0, "output_tokens": *u.OutputTokens, "thought_tokens": 0}
	if u.CachedTokens != nil {
		actual["cached_tokens"] = *u.CachedTokens
		actual["uncached_input_tokens"] -= *u.CachedTokens
	}
	if u.ThoughtTokens != nil {
		actual["thought_tokens"] = *u.ThoughtTokens
	}
	cost, err := quotaplex.PriceUsage(actual, s.Prices, meters)
	if err != nil {
		return r, err
	}
	v := cost["usd"]
	r.SettledMicros = &v
	// A full prompt ceiling is a stated evidence requirement, even when a
	// disjoint-counter reservation happens to cover the higher prompt.
	if *u.InputTokens > s.Bounds["uncached_input_tokens"] || v > r.HoldMicros {
		r.Status = "bound_violation"
		return r, nil
	}
	for k, n := range actual {
		if n > s.Bounds[k] {
			r.Status = "bound_violation"
			return r, nil
		}
	}
	if v == 0 {
		r.Status = "zero_cost_no_finite_serial_estimate"
		return r, nil
	}
	var serial int64
	if budget >= r.HoldMicros {
		serial = (budget-r.HoldMicros)/v + 1
	}
	stranded := budget - serial*v
	r.SerialCalls = &serial
	r.StrandedMicros = &stranded
	return r, nil
}

func validatePriceOrder(prices []quotaplex.UnitPrice) error {
	// Use exact rational comparisons, including fractional micro-USD rates.
	var full, cache quotaplex.UnitPrice
	for _, p := range prices {
		switch p.MeterID {
		case "uncached_input_tokens":
			full = p
		case "cached_tokens":
			cache = p
		}
	}
	if rationalLess(full, cache) {
		return errors.New("uncached input price must cover cache price")
	}
	return nil
}

func run(path string, budget int64, w io.Writer) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	b, err := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	if len(b) > 1<<20 {
		return errors.New("scenario file too large")
	}
	var ss []scenario
	if err := decodeScenarios(b, &ss); err != nil {
		return err
	}
	if len(ss) == 0 || len(ss) > 100 {
		return errors.New("require 1–100 scenarios")
	}
	rr := make([]result, 0, len(ss))
	names := map[string]bool{}
	for _, s := range ss {
		if names[s.Name] {
			return errors.New("duplicate scenario name")
		}
		names[s.Name] = true
		r, err := evaluate(s, budget)
		if err != nil {
			return fmt.Errorf("%s: %w", s.Name, err)
		}
		rr = append(rr, r)
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(map[string]any{"mode": "offline_sensitivity_not_qualification", "allowance_micros": budget, "scenarios": rr})
}

func main() {
	path := flag.String("scenarios", "tools/qualification/baic/scenarios.json", "local scenario file")
	budget := flag.Int64("allowance-micros", 200000, "USD allowance in millionths")
	flag.Parse()
	if err := run(*path, *budget, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func rationalLess(a, b quotaplex.UnitPrice) bool {
	return new(big.Rat).SetFrac64(a.Numerator, a.Denominator).Cmp(new(big.Rat).SetFrac64(b.Numerator, b.Denominator)) < 0
}

func decodeScenarios(b []byte, ss *[]scenario) error {
	if err := modelapi.ValidateJSON(b); err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(ss); err != nil {
		return err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return errors.New("trailing scenario data")
	}
	return nil
}
