package memplex

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"unicode"

	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
)

// SearchEntries searches live entries in q.Namespace using lexical token overlap
// and optional L2-normalized cosine similarity when q.QueryEmbedding is provided.
// Expired entries are excluded and returned results are bounded to limit <= 50.
func (s *Service) SearchEntries(ctx context.Context, caller sharing.Caller, q SearchQuery) ([]SearchResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	now := s.currentTime()
	if _, _, err := s.loadAndAuthorizeNamespace(ctx, caller, q.Namespace, sharing.VerbRead, now); err != nil {
		return nil, err
	}
	if q.Limit < 0 {
		return nil, fmt.Errorf("%w: limit must be non-negative", ErrInvalid)
	}
	if err := validateBoundedText(q.Prefix, MaxKeyLength, "prefix", false); err != nil {
		return nil, err
	}
	if strings.Contains(q.Prefix, "..") {
		return nil, fmt.Errorf("%w: invalid prefix", ErrInvalid)
	}
	queryEmb, err := ValidateEmbedding(q.QueryEmbedding)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(q.Query) == "" && len(queryEmb) == 0 {
		return nil, fmt.Errorf("%w: query or query_embedding is required", ErrInvalid)
	}

	limit := q.Limit
	if limit == 0 {
		limit = DefaultSearchLimit
	} else if limit > MaxSearchLimit {
		limit = MaxSearchLimit
	}

	queryTokens := tokenizeToSet(q.Query)
	if len(queryTokens) == 0 && len(queryEmb) == 0 {
		return []SearchResult{}, nil
	}

	entries, err := s.collectMatchingLiveEntries(ctx, caller.TenantID, q.Namespace, q.Prefix, q.Tag, q.Tags, now)
	if err != nil {
		return nil, err
	}

	results := make([]SearchResult, 0)
	for _, e := range entries {
		score, ok := scoreSearchCandidate(e, queryTokens, queryEmb)
		if !ok {
			continue
		}
		results = append(results, SearchResult{
			Score: score,
			Entry: e.Clone(),
		})
	}

	sortSearchResults(results)
	if len(results) > limit {
		results = results[:limit]
	}
	return results, nil
}

func scoreSearchCandidate(e *Entry, queryTokens map[string]struct{}, queryEmb []float32) (float64, bool) {
	var lexScore float64
	if len(queryTokens) > 0 {
		lexScore = tokenOverlapScore(queryTokens, entryTokenSet(e))
	}

	var vecScore float64
	hasVec := false
	if len(queryEmb) > 0 && len(e.Embedding) == len(queryEmb) {
		if cos, ok := cosineSimilarity(queryEmb, e.Embedding); ok {
			vecScore = clamp01((cos + 1.0) / 2.0)
			hasVec = true
		}
	}

	switch {
	case len(queryTokens) > 0 && len(queryEmb) > 0:
		if lexScore == 0 && !hasVec {
			return 0, false
		}
		if hasVec {
			return 0.5*lexScore + 0.5*vecScore, true
		}
		return 0.5 * lexScore, true
	case len(queryTokens) > 0:
		if lexScore == 0 {
			return 0, false
		}
		return lexScore, true
	default:
		if !hasVec || vecScore <= 0 {
			return 0, false
		}
		return vecScore, true
	}
}

func sortSearchResults(results []SearchResult) {
	sort.Slice(results, func(i, j int) bool {
		if results[i].Score != results[j].Score {
			return results[i].Score > results[j].Score
		}
		if !results[i].Entry.UpdatedAt.Equal(results[j].Entry.UpdatedAt) {
			return results[i].Entry.UpdatedAt.After(results[j].Entry.UpdatedAt)
		}
		return results[i].Entry.Key < results[j].Entry.Key
	})
}

func tokenizeToSet(s string) map[string]struct{} {
	if s == "" {
		return nil
	}
	tokens := make(map[string]struct{})
	addTokensFromString(tokens, s)
	return tokens
}

func addTokensFromString(dst map[string]struct{}, s string) {
	if s == "" {
		return
	}
	start := -1
	for i, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if start < 0 {
				start = i
			}
		} else if start >= 0 {
			tok := strings.ToLower(s[start:i])
			if tok != "" {
				dst[tok] = struct{}{}
			}
			start = -1
		}
	}
	if start >= 0 {
		tok := strings.ToLower(s[start:])
		if tok != "" {
			dst[tok] = struct{}{}
		}
	}
}

func entryTokenSet(e *Entry) map[string]struct{} {
	tokens := make(map[string]struct{})
	addTokensFromString(tokens, e.Key)
	addTokensFromString(tokens, e.Text)
	for k, v := range e.Tags {
		addTokensFromString(tokens, k)
		addTokensFromString(tokens, v)
	}
	if len(e.Value) > 0 {
		var decoded any
		dec := json.NewDecoder(bytes.NewReader(e.Value))
		dec.UseNumber()
		if dec.Decode(&decoded) == nil {
			collectJSONTokens(tokens, decoded, 0)
		}
	}
	return tokens
}

func collectJSONTokens(dst map[string]struct{}, v any, depth int) {
	if depth > 16 {
		return
	}
	switch x := v.(type) {
	case string:
		addTokensFromString(dst, x)
	case json.Number:
		addTokensFromString(dst, x.String())
	case bool:
		if x {
			dst["true"] = struct{}{}
		} else {
			dst["false"] = struct{}{}
		}
	case []any:
		for _, item := range x {
			collectJSONTokens(dst, item, depth+1)
		}
	case map[string]any:
		for k, val := range x {
			addTokensFromString(dst, k)
			collectJSONTokens(dst, val, depth+1)
		}
	}
}

func tokenOverlapScore(queryTokens, docTokens map[string]struct{}) float64 {
	if len(queryTokens) == 0 || len(docTokens) == 0 {
		return 0
	}
	matches := 0
	for tok := range queryTokens {
		if _, ok := docTokens[tok]; ok {
			matches++
		}
	}
	if matches == 0 {
		return 0
	}
	recall := float64(matches) / float64(len(queryTokens))
	unionSize := len(queryTokens) + len(docTokens) - matches
	jaccard := float64(matches) / float64(unionSize)
	return clamp01(0.8*recall + 0.2*jaccard)
}

func cosineSimilarity(a, b []float32) (float64, bool) {
	if len(a) == 0 || len(a) != len(b) {
		return 0, false
	}
	var dot, normA, normB float64
	for i := range a {
		fa := float64(a[i])
		fb := float64(b[i])
		if math.IsNaN(fa) || math.IsInf(fa, 0) || math.IsNaN(fb) || math.IsInf(fb, 0) {
			return 0, false
		}
		dot += fa * fb
		normA += fa * fa
		normB += fb * fb
	}
	if normA <= 0 || normB <= 0 {
		return 0, false
	}
	denom := math.Sqrt(normA) * math.Sqrt(normB)
	if denom <= 0 || math.IsNaN(denom) || math.IsInf(denom, 0) {
		return 0, false
	}
	cos := dot / denom
	if cos < -1 {
		cos = -1
	} else if cos > 1 {
		cos = 1
	}
	return cos, true
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}
