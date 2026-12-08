package routing

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"hash"
	"math"
	"math/big"
	"sort"
	"strconv"
)

// Price is a backend's comparable price under the lowest_cost weighting: the
// weighted cost of InputWeight million input tokens plus OutputWeight
// million output tokens, in Currency. Known is false when no price matched.
type Price struct {
	Known    bool
	Currency string
	Amount   *big.Rat
}

// Choice is one backend in attempt order and why it is there.
type Choice struct {
	Index  int
	Reason string
}

// Choice reasons (recorded on the exchange).
const (
	ReasonPriority         = "priority"
	ReasonWeightedPick     = "weighted_pick"
	ReasonWeightedRest     = "weighted_fallback"
	ReasonLowestCost       = "lowest_cost"
	ReasonPriceUnknown     = "price_unknown"
	ReasonPriceNotComp     = "price_other_currency"
	ReasonExcludedNoCost   = "excluded_price_unknown"
	ReasonAffinityPick     = "affinity_prefix"
	ReasonAffinityFallback = "affinity_fallback"
)

// byPriority returns indexes ordered by priority, then list order.
func byPriority(backends []Backend, indexes []int) []int {
	out := append([]int(nil), indexes...)
	sort.SliceStable(out, func(i, j int) bool { return backends[out[i]].Priority < backends[out[j]].Priority })
	return out
}

// Order returns the attempt order of backends under the strategy, and the
// backends excluded from it (lowest_cost with require_price). random(n)
// returns a value in [0, n).
func Order(e Effective, backends []Backend, prices []Price, random func(int) int) (order []Choice, excluded []Choice) {
	all := make([]int, len(backends))
	for i := range all {
		all[i] = i
	}
	switch e.Strategy {
	case StrategyWeighted:
		total := 0
		for _, b := range backends {
			total += b.EffectiveWeight()
		}
		pick := -1
		if total > 0 {
			r := 0
			if random != nil {
				r = random(total)
			}
			for i, b := range backends {
				if r < b.EffectiveWeight() {
					pick = i
					break
				}
				r -= b.EffectiveWeight()
			}
		}
		if pick >= 0 {
			order = append(order, Choice{pick, ReasonWeightedPick})
		}
		for _, i := range byPriority(backends, all) {
			if i != pick {
				order = append(order, Choice{i, ReasonWeightedRest})
			}
		}
		return order, nil
	case StrategyLowestCost:
		var known, unknown []int
		currency := ""
		for _, i := range byPriority(backends, all) {
			if i < len(prices) && prices[i].Known && prices[i].Amount != nil {
				if currency == "" {
					currency = prices[i].Currency
				}
				if prices[i].Currency == currency {
					known = append(known, i)
					continue
				}
			}
			unknown = append(unknown, i)
		}
		// Stable on priority order: equal prices keep priority order.
		sort.SliceStable(known, func(a, b int) bool { return prices[known[a]].Amount.Cmp(prices[known[b]].Amount) < 0 })
		for _, i := range known {
			order = append(order, Choice{i, ReasonLowestCost})
		}
		for _, i := range unknown {
			reason := ReasonPriceUnknown
			if i < len(prices) && prices[i].Known {
				reason = ReasonPriceNotComp
			}
			if e.RequirePrice {
				excluded = append(excluded, Choice{i, ReasonExcludedNoCost})
				continue
			}
			order = append(order, Choice{i, reason})
		}
		return order, excluded
	}
	for _, i := range byPriority(backends, all) {
		order = append(order, Choice{i, ReasonPriority})
	}
	return order, nil
}

// OrderWithAffinity orders backends using stateless weighted Rendezvous
// (Highest Random Weight) hashing when e.AffinityMode == AffinityPrefixHash
// and affinityHash != 0. Eligible non-zero-weight backends are ranked
// deterministically by their HRW score over (affinityHash, backend identity),
// with weight-0 fallback backends appended in priority order at the end.
// When affinity is disabled or affinityHash == 0, it delegates to Order.
func OrderWithAffinity(e Effective, backends []Backend, prices []Price, random func(int) int, affinityHash uint64) (order, excluded []Choice) {
	if e.AffinityMode != AffinityPrefixHash || affinityHash == 0 {
		return Order(e, backends, prices, random)
	}

	eligible := make([]int, 0, len(backends))
	if e.Strategy == StrategyLowestCost && e.RequirePrice {
		all := make([]int, len(backends))
		for i := range all {
			all[i] = i
		}
		currency := ""
		for _, i := range byPriority(backends, all) {
			if i < len(prices) && prices[i].Known && prices[i].Amount != nil {
				if currency == "" {
					currency = prices[i].Currency
				}
				if prices[i].Currency == currency {
					eligible = append(eligible, i)
					continue
				}
			}
			excluded = append(excluded, Choice{Index: i, Reason: ReasonExcludedNoCost})
		}
	} else {
		for i := range backends {
			eligible = append(eligible, i)
		}
	}

	var weighted []int
	var fallbacks []int
	for _, i := range eligible {
		if backends[i].EffectiveWeight() > 0 {
			weighted = append(weighted, i)
		} else {
			fallbacks = append(fallbacks, i)
		}
	}

	if len(weighted) > 0 {
		scores := make(map[int]float64, len(weighted))
		seen := make(map[string]int, len(weighted))
		for _, idx := range weighted {
			b := backends[idx]
			idKey := b.SurfaceRef + "\x00" + b.NativeModel
			occ := seen[idKey]
			seen[idKey] = occ + 1
			u64 := rendezvousBackendHash(affinityHash, b.SurfaceRef, b.NativeModel, occ, b.SurfaceRef == "" && b.NativeModel == "")
			u := (float64(u64>>11) + 0.5) / float64(uint64(1)<<53)
			w := float64(b.EffectiveWeight())
			scores[idx] = -w / math.Log(u)
		}
		sort.SliceStable(weighted, func(a, b int) bool {
			ia, ib := weighted[a], weighted[b]
			sa, sb := scores[ia], scores[ib]
			if sa != sb {
				return sa > sb
			}
			if backends[ia].Priority != backends[ib].Priority {
				return backends[ia].Priority < backends[ib].Priority
			}
			return ia < ib
		})
		for i, idx := range weighted {
			reason := ReasonAffinityFallback
			if i == 0 {
				reason = ReasonAffinityPick
			}
			order = append(order, Choice{Index: idx, Reason: reason})
		}
	}

	for _, idx := range byPriority(backends, fallbacks) {
		order = append(order, Choice{Index: idx, Reason: ReasonAffinityFallback})
	}
	return order, excluded
}

func rendezvousBackendHash(affinityHash uint64, surfaceRef, nativeModel string, occ int, emptyID bool) uint64 {
	h := sha256.New()
	var buf [8]byte
	h.Write([]byte("aiplex.hrw.v1\x00"))
	binary.BigEndian.PutUint64(buf[:], affinityHash)
	h.Write(buf[:])
	binary.BigEndian.PutUint64(buf[:], uint64(len(surfaceRef)))
	h.Write(buf[:])
	h.Write([]byte(surfaceRef))
	binary.BigEndian.PutUint64(buf[:], uint64(len(nativeModel)))
	h.Write(buf[:])
	h.Write([]byte(nativeModel))
	if emptyID || occ > 0 {
		binary.BigEndian.PutUint64(buf[:], uint64(occ))
		h.Write(buf[:])
	}
	sum := h.Sum(nil)
	return binary.BigEndian.Uint64(sum[:8])
}

// boundedHashWriter feeds at most limit bytes into h without retaining any
// input bytes.
type boundedHashWriter struct {
	h         hash.Hash
	remaining int
}

func (w *boundedHashWriter) full() bool { return w.remaining <= 0 }

func (w *boundedHashWriter) writeBytes(p []byte) {
	if w.remaining <= 0 || len(p) == 0 {
		return
	}
	if len(p) > w.remaining {
		p = p[:w.remaining]
	}
	_, _ = w.h.Write(p)
	w.remaining -= len(p)
}

func (w *boundedHashWriter) writeByte(b byte) {
	if w.remaining <= 0 {
		return
	}
	_, _ = w.h.Write([]byte{b})
	w.remaining--
}

var affinityPrefixKeyOrder = []string{
	"system",
	"systemInstruction",
	"system_instruction",
	"instructions",
	"tools",
	"tool_choice",
	"toolConfig",
	"tool_config",
	"messages",
	"contents",
	"input",
	"prompt",
	"prefix",
	"suffix",
}

var affinityIgnoredTopKeys = map[string]bool{
	"model":          true,
	"stream":         true,
	"stream_options": true,
	"aicode":         true,
	"entitlement":    true,
}

// PrefixHash computes a pure stateless 64-bit hash over a bounded, normalized
// prefix of body (at most maxBytes bytes). It retains no prompt bytes. Empty or
// whitespace-only bodies return 0.
func PrefixHash(body []byte, maxBytes int) uint64 {
	if len(bytes.TrimSpace(body)) == 0 {
		return 0
	}
	if maxBytes <= 0 {
		maxBytes = DefaultAffinityPrefixBytes
	}
	if maxBytes > MaxAffinityPrefixBytes {
		maxBytes = MaxAffinityPrefixBytes
	}

	h := sha256.New()
	_, _ = h.Write([]byte("aiplex.prefix.v1\x00"))
	bw := &boundedHashWriter{h: h, remaining: maxBytes}

	if obj, ok := decodeJSONObjectForPrefix(body); ok {
		wrotePromptKey := false
		for _, k := range affinityPrefixKeyOrder {
			if val, exists := obj[k]; exists {
				if bw.full() {
					break
				}
				wrotePromptKey = true
				writeCanonicalKeyVal(bw, k, val)
			}
		}
		if !wrotePromptKey {
			keys := make([]string, 0, len(obj))
			for k := range obj {
				if !affinityIgnoredTopKeys[k] {
					keys = append(keys, k)
				}
			}
			if len(keys) == 0 {
				for k := range obj {
					keys = append(keys, k)
				}
			}
			sort.Strings(keys)
			for _, k := range keys {
				if bw.full() {
					break
				}
				writeCanonicalKeyVal(bw, k, obj[k])
			}
		}
	} else {
		hashNormalizedRawPrefix(bw, body)
	}

	sum := h.Sum(nil)
	out := binary.BigEndian.Uint64(sum[:8])
	if out == 0 {
		return 1
	}
	return out
}

func decodeJSONObjectForPrefix(body []byte) (map[string]any, bool) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var root any
	if err := dec.Decode(&root); err != nil {
		return nil, false
	}
	var trailing any
	if dec.Decode(&trailing) == nil {
		return nil, false
	}
	obj, ok := root.(map[string]any)
	return obj, ok && obj != nil
}

func writeCanonicalKeyVal(bw *boundedHashWriter, key string, val any) {
	writeJSONString(bw, key)
	bw.writeByte(':')
	writeCanonicalValue(bw, val)
	bw.writeByte('\x00')
}

func writeJSONString(bw *boundedHashWriter, s string) {
	b, _ := json.Marshal(s)
	bw.writeBytes(b)
}

func writeCanonicalValue(bw *boundedHashWriter, v any) {
	if bw.full() {
		return
	}
	switch x := v.(type) {
	case nil:
		bw.writeBytes([]byte("null"))
	case bool:
		if x {
			bw.writeBytes([]byte("true"))
		} else {
			bw.writeBytes([]byte("false"))
		}
	case json.Number:
		bw.writeBytes([]byte(x.String()))
	case float64:
		bw.writeBytes([]byte(strconv.FormatFloat(x, 'g', -1, 64)))
	case string:
		writeJSONString(bw, x)
	case []any:
		bw.writeByte('[')
		for i, item := range x {
			if bw.full() {
				break
			}
			if i > 0 {
				bw.writeByte(',')
			}
			writeCanonicalValue(bw, item)
		}
		bw.writeByte(']')
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		bw.writeByte('{')
		for i, k := range keys {
			if bw.full() {
				break
			}
			if i > 0 {
				bw.writeByte(',')
			}
			writeJSONString(bw, k)
			bw.writeByte(':')
			writeCanonicalValue(bw, x[k])
		}
		bw.writeByte('}')
	default:
		b, _ := json.Marshal(x)
		bw.writeBytes(b)
	}
}

func hashNormalizedRawPrefix(bw *boundedHashWriter, body []byte) {
	inSpace := true
	pendingSpace := false
	for _, b := range body {
		if bw.full() {
			break
		}
		switch b {
		case ' ', '\t', '\n', '\r':
			if !inSpace {
				pendingSpace = true
				inSpace = true
			}
		default:
			if pendingSpace {
				bw.writeByte(' ')
				pendingSpace = false
				if bw.full() {
					return
				}
			}
			bw.writeByte(b)
			inSpace = false
		}
	}
}
