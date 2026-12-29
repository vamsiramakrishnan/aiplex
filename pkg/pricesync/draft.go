package pricesync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
)

// DraftBatchSize is how many SKUs go into one drafting request.
const DraftBatchSize = 40

// Drafter asks a model, through an AIPlex access point's OpenAI-compatible
// chat endpoint, to propose mapping entries. It sends only public Google
// catalogue text: the SKU id, its description, its unit and the service id.
type Drafter struct {
	HTTP        *http.Client
	BaseURL     string // the AIPlex API URL
	Token       string // the caller's AIPlex token; never logged or returned
	AccessPoint string
	Model       string
}

// DraftSKU is what is sent about one SKU.
type DraftSKU struct {
	SKUID       string `json:"sku_id"`
	Description string `json:"description"`
	Unit        string `json:"unit,omitempty"`
	Service     string `json:"service"`
}

// Proposal is one validated drafted entry.
type Proposal struct {
	SKUID      string
	Model      string
	Provider   string
	Meter      string
	Confidence float64
	Reason     string
}

// DraftResult lists what was proposed and what was dropped, and why.
type DraftResult struct {
	Proposals []Proposal
	Dropped   map[string]string // sku id -> reason
	Failed    []string          // batch errors (no secrets)
}

const draftInstructions = `You map Google Cloud billing SKUs to AI model prices.
For each SKU in the user message, decide which model it prices and which ledger meter.
Answer with ONE JSON object and nothing else, of the form:
{"mappings":[{"sku_id":"...","model":"...","provider":"...","meter":"...","confidence":0.0,"reason":"..."}]}
Rules:
- model is the model id exactly as an API caller sends it (lowercase, dashes), not a display name.
- provider must be one of: %s
- meter must be one of: %s
- Leave out any SKU that is not a per-token price of one model (storage, per-hour, per-character, per-image, grounding, tuning, regional duplicates you are unsure of).
- confidence is between 0 and 1. reason is one short sentence.
- Never invent a SKU id.`

// Draft proposes entries for the given SKUs. A batch whose request fails is
// reported in Failed; its SKUs simply get no proposal.
func (d Drafter) Draft(ctx context.Context, skus []DraftSKU) DraftResult {
	res := DraftResult{Dropped: map[string]string{}}
	for start := 0; start < len(skus); start += DraftBatchSize {
		end := min(start+DraftBatchSize, len(skus))
		batch := skus[start:end]
		content, err := d.ask(ctx, batch)
		if err != nil {
			res.Failed = append(res.Failed, fmt.Sprintf("SKUs %d-%d: %v", start+1, end, err))
			continue
		}
		props, dropped := ParseDraft(content, batch)
		res.Proposals = append(res.Proposals, props...)
		for k, v := range dropped {
			res.Dropped[k] = v
		}
	}
	return res
}

func (d Drafter) ask(ctx context.Context, batch []DraftSKU) (string, error) {
	user, err := json.Marshal(map[string]any{"skus": batch})
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(map[string]any{
		"model":       d.Model,
		"temperature": 0,
		"messages": []map[string]string{
			{"role": "system", "content": fmt.Sprintf(draftInstructions, strings.Join(AllowedProviders(), ", "), strings.Join(AllowedMeters, ", "))},
			{"role": "user", "content": string(user)},
		},
	})
	if err != nil {
		return "", err
	}
	endpoint := strings.TrimSuffix(d.BaseURL, "/") + "/ap/" + url.PathEscape(d.AccessPoint) + "/v1/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if d.Token != "" {
		req.Header.Set("Authorization", "Bearer "+d.Token)
	}
	hc := d.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	// Never follow a redirect: it could carry the token elsewhere.
	nc := *hc
	nc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := nc.Do(req)
	if err != nil {
		return "", errors.New("the access point did not answer")
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", errors.New("could not read the access point's answer")
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the access point answered HTTP %d", resp.StatusCode)
	}
	var reply struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(data, &reply) != nil || len(reply.Choices) == 0 {
		return "", errors.New("the access point's answer is not a chat completion")
	}
	return reply.Choices[0].Message.Content, nil
}

// ParseDraft reads a model's answer defensively. Anything that does not parse,
// names a SKU that was not asked about (or one twice), or names a provider or
// meter outside the allowed lists is dropped. It never returns an error: a
// garbage answer just yields no proposals.
func ParseDraft(content string, batch []DraftSKU) ([]Proposal, map[string]string) {
	dropped := map[string]string{}
	asked := map[string]bool{}
	for _, s := range batch {
		asked[s.SKUID] = true
	}
	obj := extractJSONObject(content)
	if obj == "" {
		for id := range asked {
			dropped[id] = "the model's answer held no JSON object"
		}
		return nil, dropped
	}
	var reply struct {
		Mappings []struct {
			SKUID      any `json:"sku_id"`
			Model      any `json:"model"`
			Provider   any `json:"provider"`
			Meter      any `json:"meter"`
			Confidence any `json:"confidence"`
			Reason     any `json:"reason"`
		} `json:"mappings"`
	}
	if err := json.Unmarshal([]byte(obj), &reply); err != nil {
		for id := range asked {
			dropped[id] = "the model's answer is not the requested JSON"
		}
		return nil, dropped
	}
	count := map[string]int{}
	for _, m := range reply.Mappings {
		if id, ok := m.SKUID.(string); ok {
			count[id]++
		}
	}
	var out []Proposal
	for _, m := range reply.Mappings {
		id, _ := m.SKUID.(string)
		if !asked[id] {
			continue // a SKU nobody asked about is ignored, never added
		}
		if count[id] > 1 {
			dropped[id] = "the model answered for this SKU more than once"
			continue
		}
		p, why := validProposal(id, m.Model, m.Provider, m.Meter, m.Confidence, m.Reason)
		if why != "" {
			dropped[id] = why
			continue
		}
		out = append(out, p)
	}
	return out, dropped
}

func validProposal(id string, model, provider, meter, confidence, reason any) (Proposal, string) {
	ms, _ := model.(string)
	ps, _ := provider.(string)
	me, _ := meter.(string)
	cf, isNum := confidence.(float64)
	rs, _ := reason.(string)
	switch {
	case !modelIDRE.MatchString(ms):
		return Proposal{}, "no usable model id"
	case !allowedProvider(ps):
		return Proposal{}, fmt.Sprintf("provider %q is not allowed", clean(ps, 40))
	case !allowedMeter(me):
		return Proposal{}, fmt.Sprintf("meter %q is not allowed", clean(me, 40))
	case !isNum || math.IsNaN(cf) || cf < 0 || cf > 1:
		return Proposal{}, "confidence is not a number between 0 and 1"
	}
	return Proposal{SKUID: id, Model: ms, Provider: ps, Meter: me, Confidence: cf, Reason: clean(rs, 200)}, ""
}

// extractJSONObject returns the outermost {...} of s, after removing a
// Markdown code fence, or "".
func extractJSONObject(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "```json")
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(s, "```")
	i, j := strings.Index(s, "{"), strings.LastIndex(s, "}")
	if i < 0 || j <= i {
		return ""
	}
	return s[i : j+1]
}

// AddProposals adds proposals to the mapping as status proposed, for SKUs the
// mapping does not name yet. It returns how many were added.
func (m *Mapping) AddProposals(props []Proposal, skus map[string]SKU, via string) int {
	n := 0
	for _, p := range props {
		if m.Has(p.SKUID) {
			continue
		}
		note := clean(fmt.Sprintf("drafted by %s, confidence %.2f: %s", via, p.Confidence, p.Reason), 400)
		m.Entries = append(m.Entries, Entry{
			SKUID: p.SKUID, SKUDescription: skus[p.SKUID].Description, Model: p.Model, Provider: p.Provider,
			Meter: p.Meter, Status: StatusProposed, Note: note,
		})
		n++
	}
	return n
}
