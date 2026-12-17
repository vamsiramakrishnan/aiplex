package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// FaultPlan is the "faults" section of the thresholds file.
type FaultPlan struct {
	// Requests is the number of model calls and tool calls per profile.
	Requests int            `json:"requests"`
	Profiles []FaultProfile `json:"profiles"`
}

// FaultProfile is one toxiproxy toxic and what the API must do under it.
type FaultProfile struct {
	Name  string `json:"name"`
	Toxic Toxic  `json:"toxic"`
	// Expect is "success" (every call answers 200 with usage recorded) or
	// "error" (every call fails with a well-formed error and its usage is
	// recorded as unknown, never zero). "either" accepts both per call.
	Expect string `json:"expect"`
	// MinP50Millis, when set, proves the toxic was in the path.
	MinP50Millis float64 `json:"min_p50_ms,omitempty"`
}

// Toxic is a toxiproxy toxic definition.
type Toxic struct {
	Type       string         `json:"type"`
	Stream     string         `json:"stream,omitempty"`
	Toxicity   float64        `json:"toxicity,omitempty"`
	Attributes map[string]any `json:"attributes"`
}

type client struct {
	api, token, toxiproxy, proxy string
	http                         *http.Client
}

func (c *client) toxiproxyDo(method, path string, body any) error {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.toxiproxy+path, r)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 300 {
		b, _ := io.ReadAll(res.Body)
		return fmt.Errorf("toxiproxy %s %s: %d %s", method, path, res.StatusCode, b)
	}
	return nil
}

// outcome is one call through the access point.
type outcome struct {
	kind      string // model or tool
	status    int
	latency   time.Duration
	requestID string
	errorCode string
	body      []byte
	err       error
}

func (c *client) call(kind string) outcome {
	var req *http.Request
	var err error
	if kind == "model" {
		req, err = modelRequest(c.api, c.token, modelBody)
	} else {
		req, err = http.NewRequest(http.MethodPost, c.api+"/ap/"+accessPoint+"/mcp", strings.NewReader(toolBody))
		if err == nil {
			req.Header = toolHeaders(c.token)
		}
	}
	if err != nil {
		return outcome{kind: kind, err: err}
	}
	start := time.Now()
	res, err := c.http.Do(req)
	if err != nil {
		return outcome{kind: kind, err: err, latency: time.Since(start)}
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	return outcome{kind: kind, status: res.StatusCode, latency: time.Since(start), requestID: res.Header.Get("X-Aiplex-Request-Id"), errorCode: res.Header.Get("X-Aiplex-Error-Code"), body: body, err: err}
}

// usageRecord is the part of a usage record the fault checks read.
type usageRecord struct {
	ID         string                     `json:"id"`
	Plane      string                     `json:"plane"`
	Status     string                     `json:"status"`
	ErrorClass string                     `json:"error_class"`
	HTTPStatus int                        `json:"http_status"`
	Usage      map[string]json.RawMessage `json:"usage"`
	Cost       struct {
		Basis string `json:"basis"`
	} `json:"cost"`
}

func (c *client) records(requestID string) ([]usageRecord, error) {
	req, err := http.NewRequest(http.MethodGet, c.api+"/api/v1/usage/records?request_id="+url.QueryEscape(requestID), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	res, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	var page struct {
		Records []usageRecord `json:"records"`
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("usage records: HTTP %d", res.StatusCode)
	}
	if err := json.NewDecoder(res.Body).Decode(&page); err != nil {
		return nil, err
	}
	return page.Records, nil
}

// wellFormedError checks a failed call. A model call must fail with a 5xx
// gateway status and a JSON error body: the access point's surface shape
// ({"error":{"message","type"}}) or the API's own ({"code","message"}). A
// tool call answers as JSON-RPC: an error object with a numeric code and a
// message, and the X-Aiplex-Error-Code header naming the gateway's reason.
func wellFormedError(o outcome) error {
	if o.err != nil {
		return fmt.Errorf("transport error instead of an answer: %v", o.err)
	}
	if o.kind == "tool" {
		rpc, err := decodeRPC(o.body)
		if err != nil || rpc.Error == nil || rpc.Error.Message == "" {
			return fmt.Errorf("status %d without a JSON-RPC error: %q", o.status, truncate(o.body))
		}
		if o.errorCode == "" {
			return fmt.Errorf("JSON-RPC error without X-Aiplex-Error-Code: %q", truncate(o.body))
		}
		return nil
	}
	if o.status < 500 || o.status > 504 {
		return fmt.Errorf("status %d, want a 5xx gateway error", o.status)
	}
	var e struct {
		Code    json.RawMessage `json:"code"`
		Message string          `json:"message"`
		Error   *struct {
			Message string `json:"message"`
			Type    string `json:"type"`
		} `json:"error"`
	}
	if err := json.Unmarshal(o.body, &e); err != nil {
		return fmt.Errorf("error body is not JSON: %q", truncate(o.body))
	}
	surface := e.Error != nil && e.Error.Message != "" && e.Error.Type != ""
	native := len(e.Code) > 0 && e.Message != ""
	if !surface && !native {
		return fmt.Errorf("error body lacks a message and a type or code: %q", truncate(o.body))
	}
	return nil
}

type rpcAnswer struct {
	Result *struct {
		IsError bool `json:"isError"`
	} `json:"result"`
	Error *struct {
		Code    *int   `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func decodeRPC(body []byte) (rpcAnswer, error) {
	var a rpcAnswer
	err := json.Unmarshal(body, &a)
	if err == nil && a.Error != nil && a.Error.Code == nil {
		a.Error.Message = "" // an error object needs a numeric code
	}
	return a, err
}

// succeeded reports whether a call did what it asked: a 200 model answer, or
// a tool result that is not an error.
func succeeded(o outcome) bool {
	if o.err != nil || o.status != http.StatusOK {
		return false
	}
	if o.kind == "tool" {
		rpc, err := decodeRPC(o.body)
		return err == nil && rpc.Error == nil && rpc.Result != nil && !rpc.Result.IsError
	}
	return true
}

// unknownUsage checks that a failed exchange recorded its usage as unknown:
// a non-ok status, no token counter reported as a number (absent or null is
// unknown; 0 would claim the upstream used nothing) and an unknown cost.
func unknownUsage(r usageRecord) error {
	if r.Status == "ok" {
		return fmt.Errorf("record %s says ok", r.ID)
	}
	for name, raw := range r.Usage {
		if string(raw) != "null" {
			return fmt.Errorf("record %s reports %s=%s for an exchange that failed", r.ID, name, raw)
		}
	}
	if r.Cost.Basis != "unknown" {
		return fmt.Errorf("record %s has cost basis %q, want unknown", r.ID, r.Cost.Basis)
	}
	return nil
}

func knownUsage(r usageRecord) error {
	if r.Status != "ok" {
		return fmt.Errorf("record %s status %q", r.ID, r.Status)
	}
	if r.Plane == "llmplex" {
		if raw, ok := r.Usage["input_tokens"]; !ok || string(raw) == "null" {
			return fmt.Errorf("record %s lost the provider's input tokens", r.ID)
		}
	}
	return nil
}

func faults(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("faults", flag.ContinueOnError)
	path := fs.String("thresholds", "tools/loadtest/thresholds.json", "thresholds file")
	toxiproxy := fs.String("toxiproxy", "http://127.0.0.1:8474", "toxiproxy API")
	proxy := fs.String("proxy", "upstream", "toxiproxy proxy between the API and the fake upstream")
	if err := fs.Parse(args); err != nil {
		return err
	}
	t, err := loadThresholds(*path)
	if err != nil {
		return err
	}
	if t.Faults.Requests <= 0 || len(t.Faults.Profiles) == 0 {
		return errors.New("thresholds file has no fault profiles")
	}
	api, err := apiFromEnv()
	if err != nil {
		return err
	}
	c := &client{api: api.URL, token: api.Token, toxiproxy: strings.TrimRight(*toxiproxy, "/"), proxy: *proxy, http: &http.Client{Timeout: 120 * time.Second}}
	var failures []string
	rw := &reportWriter{w: out}
	rw.println("| Profile | Toxic | Expect | Model statuses | Tool statuses | Model p50 ms | Usage checked | Result |")
	rw.println("| --- | --- | --- | --- | --- | --- | --- | --- |")
	for _, p := range t.Faults.Profiles {
		problems, row, err := c.profile(p, t.Faults.Requests)
		if err != nil {
			return fmt.Errorf("profile %s: %w", p.Name, err)
		}
		result := "pass"
		if len(problems) > 0 {
			result = "FAIL"
			for _, pr := range problems {
				failures = append(failures, p.Name+": "+pr)
			}
		}
		rw.printf("%s %s |\n", row, result)
	}
	if len(failures) > 0 {
		rw.println()
		for _, f := range failures {
			rw.println("- FAILED:", f)
		}
		return errors.Join(fmt.Errorf("%d fault checks failed", len(failures)), rw.err)
	}
	return rw.err
}

func (c *client) profile(p FaultProfile, n int) ([]string, string, error) {
	toxic := map[string]any{"name": p.Name, "type": p.Toxic.Type, "stream": p.Toxic.Stream, "toxicity": p.Toxic.Toxicity, "attributes": p.Toxic.Attributes}
	if p.Toxic.Stream == "" {
		toxic["stream"] = "downstream"
	}
	if p.Toxic.Toxicity == 0 {
		toxic["toxicity"] = 1.0
	}
	if err := c.toxiproxyDo(http.MethodPost, "/proxies/"+c.proxy+"/toxics", toxic); err != nil {
		return nil, "", err
	}
	defer func() { _ = c.toxiproxyDo(http.MethodDelete, "/proxies/"+c.proxy+"/toxics/"+p.Name, nil) }()

	var outcomes []outcome
	for range n {
		outcomes = append(outcomes, c.call("model"), c.call("tool"))
	}
	var problems []string
	statuses := map[string]map[int]int{"model": {}, "tool": {}}
	var modelLatencies []time.Duration
	checked := 0
	for _, o := range outcomes {
		statuses[o.kind][o.status]++
		if o.kind == "model" {
			modelLatencies = append(modelLatencies, o.latency)
		}
		success := succeeded(o)
		expectSuccess := p.Expect == "success" || (p.Expect == "either" && success)
		if expectSuccess && !success {
			problems = append(problems, fmt.Sprintf("%s call failed: status %d err %v body %q", o.kind, o.status, o.err, truncate(o.body)))
			continue
		}
		if !expectSuccess {
			if err := wellFormedError(o); err != nil {
				problems = append(problems, o.kind+": "+err.Error())
				continue
			}
		}
		if o.requestID == "" {
			problems = append(problems, fmt.Sprintf("%s answer %d has no X-Aiplex-Request-Id", o.kind, o.status))
			continue
		}
		recs, err := c.records(o.requestID)
		if err != nil {
			return nil, "", err
		}
		if len(recs) == 0 {
			problems = append(problems, fmt.Sprintf("%s request %s has no usage record", o.kind, o.requestID))
			continue
		}
		check := knownUsage
		if !expectSuccess {
			check = unknownUsage
		}
		for _, r := range recs {
			if err := check(r); err != nil {
				problems = append(problems, o.kind+": "+err.Error())
			}
		}
		checked++
	}
	sort.Slice(modelLatencies, func(i, j int) bool { return modelLatencies[i] < modelLatencies[j] })
	p50 := modelLatencies[len(modelLatencies)/2]
	if p.MinP50Millis > 0 && ms(p50) < p.MinP50Millis {
		problems = append(problems, fmt.Sprintf("model p50 %.1f ms is below %.0f ms: the toxic was not in the path", ms(p50), p.MinP50Millis))
	}
	attrs, _ := json.Marshal(p.Toxic.Attributes)
	row := fmt.Sprintf("| %s | %s %s | %s | %s | %s | %.1f | %d/%d |", p.Name, p.Toxic.Type, attrs, p.Expect,
		formatStatuses(statuses["model"]), formatStatuses(statuses["tool"]), ms(p50), checked, len(outcomes))
	return problems, row, nil
}

func formatStatuses(m map[int]int) string {
	var parts []string
	for code, n := range m {
		parts = append(parts, fmt.Sprintf("%d×%d", code, n))
	}
	sort.Strings(parts)
	return strings.Join(parts, " ")
}

func truncate(b []byte) string {
	if len(b) > 300 {
		return string(b[:300]) + "..."
	}
	return string(b)
}

func stringsReader(s string) io.Reader { return strings.NewReader(s) }
