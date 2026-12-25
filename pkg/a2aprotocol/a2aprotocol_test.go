package a2aprotocol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func TestAgentCardValidationAndLoopback(t *testing.T) {
	valid := AgentCard{
		Name:        "research-agent",
		Description: "Summarizes research documents.\nSupports structured outputs.",
		URL:         "https://agents.example.com/ap/team-1/a2a",
		Version:     "1.2.0",
		Capabilities: AgentCapabilities{
			Streaming: true,
		},
		Skills: []AgentSkill{
			{
				ID:          "summarize",
				Name:        "Summarize",
				Description: "Summarize docs",
				Tags:        []string{"docs", "nlp"},
			},
		},
		DefaultInputModes:  []string{"application/json", "text/plain"},
		DefaultOutputModes: []string{"application/json", "text/plain"},
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid card rejected: %v", err)
	}
	if err := valid.ValidateWith(false); err != nil {
		t.Fatalf("valid card rejected by ValidateWith(false): %v", err)
	}

	urlCases := []struct {
		url    string
		prodOK bool
		loopOK bool
	}{
		{"https://agents.example.com/a2a", true, true},
		{"https://127.0.0.1:8443/ap/dev/a2a", true, true},
		{"http://127.0.0.1:8080/ap/dev/a2a", false, true},
		{"http://localhost:8080/ap/dev/a2a", false, true},
		{"http://[::1]:8080/ap/dev/a2a", false, true},
		{"http://127.0.0.1.nip.io:8080/a2a", false, false},
		{"http://localtest.me:8080/a2a", false, false},
		{"http://0.0.0.0:8080/a2a", false, false},
		{"https://0.0.0.0/a2a", false, false},
		{"http://169.254.169.254/a2a", false, false},
		{"https://169.254.169.254/a2a", false, false},
		{"https://user:secret@agents.example.com/a2a", false, false},
		{"https://user@agents.example.com/a2a", false, false},
		{"https://agents.example.com/a2a?token=abc", false, false},
		{"https://agents.example.com/a2a?", false, false},
		{"https://agents.example.com/a2a#frag", false, false},
		{"https://agents.example.com/a2a#", false, false},
		{"https://agents.example.com/a/../b", false, false},
		{"https://agents.example.com/a//b", false, false},
		{"https://agents.example.com/%2e%2e/b", false, false},
		{"https://[::1%25eth0]:8443/a2a", false, false},
		{"HTTPS://agents.example.com/a2a", false, false},
		{"https://agents.example.com\\@evil.example/a2a", false, false},
		{"ftp://agents.example.com/a2a", false, false},
		{"", false, false},
	}
	for _, tc := range urlCases {
		c := valid
		c.URL = tc.url
		if got := c.Validate() == nil; got != tc.prodOK {
			t.Errorf("Validate(%q) = %v, want %v", tc.url, got, tc.prodOK)
		}
		if got := c.ValidateWith(true) == nil; got != tc.loopOK {
			t.Errorf("ValidateWith(true, %q) = %v, want %v", tc.url, got, tc.loopOK)
		}
	}

	invalidCards := map[string]func(*AgentCard){
		"empty name":            func(c *AgentCard) { c.Name = "" },
		"control char in name":  func(c *AgentCard) { c.Name = "bad\x00name" },
		"untrimmed name":        func(c *AgentCard) { c.Name = " agent " },
		"long name":             func(c *AgentCard) { c.Name = strings.Repeat("a", MaxCardNameBytes+1) },
		"invalid utf8 desc":     func(c *AgentCard) { c.Description = string([]byte{0xff, 0xfe}) },
		"bad version":           func(c *AgentCard) { c.Version = "1.0/../2" },
		"duplicate skill id":    func(c *AgentCard) { c.Skills = append(c.Skills, c.Skills[0]) },
		"invalid skill id":      func(c *AgentCard) { c.Skills[0].ID = "../evil" },
		"duplicate skill tag":   func(c *AgentCard) { c.Skills[0].Tags = []string{"dup", "dup"} },
		"duplicate input mode":  func(c *AgentCard) { c.DefaultInputModes = []string{"text/plain", "text/plain"} },
		"invalid output mode":   func(c *AgentCard) { c.DefaultOutputModes = []string{"bad mode"} },
		"control char in skill": func(c *AgentCard) { c.Skills[0].Name = "x\ny" },
	}
	for name, mutate := range invalidCards {
		c := valid
		c.Skills = append([]AgentSkill(nil), valid.Skills...)
		mutate(&c)
		if err := c.Validate(); err == nil {
			t.Errorf("%s: expected error, got nil", name)
		}
	}
}

func TestBuildAccessPointCardDeterministicAndClean(t *testing.T) {
	inSkills := []AgentSkill{
		{ID: "zeta", Name: "Zeta", Tags: []string{"z", "a"}},
		{ID: "alpha", Name: "Alpha", Description: "First alphabetically", Tags: []string{"m", "b"}},
	}
	card, err := BuildAccessPointCard("https://aiplex.example.com/", "team-ap", inSkills)
	if err != nil {
		t.Fatalf("BuildAccessPointCard failed: %v", err)
	}
	if card.URL != "https://aiplex.example.com/ap/team-ap/a2a" {
		t.Fatalf("unexpected card URL: %q", card.URL)
	}
	if !card.Capabilities.Streaming {
		t.Fatal("expected streaming capability enabled")
	}
	if len(card.Skills) != 2 || card.Skills[0].ID != "alpha" || card.Skills[1].ID != "zeta" {
		t.Fatalf("skills not deterministically sorted: %+v", card.Skills)
	}
	if strings.Join(card.Skills[0].Tags, ",") != "b,m" || strings.Join(card.Skills[1].Tags, ",") != "a,z" {
		t.Fatalf("tags not deterministically sorted: %+v", card.Skills)
	}
	// Caller slices must not be mutated.
	if inSkills[0].ID != "zeta" || inSkills[0].Tags[0] != "z" {
		t.Fatalf("caller skill slice mutated: %+v", inSkills)
	}

	// Empty skills marshals as [] rather than null; loopback allowed only via BuildAccessPointCardWith.
	if _, err := BuildAccessPointCard("http://127.0.0.1:8080", "local-ap", nil); err == nil {
		t.Fatal("loopback HTTP accepted without allowLoopback")
	}
	localCard, err := BuildAccessPointCardWith("http://127.0.0.1:8080", "local-ap", nil, true)
	if err != nil {
		t.Fatalf("BuildAccessPointCardWith failed: %v", err)
	}
	encoded, err := json.Marshal(localCard)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"skills":[]`) {
		t.Fatalf("expected empty skills array in JSON: %s", encoded)
	}

	// Rejects traversal/malformed apID or base URLs.
	for _, badAP := range []string{"", ".", "..", "a/b", "bad space", "a?b"} {
		if _, err := BuildAccessPointCard("https://aiplex.example.com", badAP, nil); err == nil {
			t.Errorf("accepted invalid apID %q", badAP)
		}
	}
	for _, badBase := range []string{"http://example.com", "https://user@aiplex.example.com", "https://aiplex.example.com?x=1", "https://aiplex.example.com#frag"} {
		if _, err := BuildAccessPointCard(badBase, "team-ap", nil); err == nil {
			t.Errorf("accepted invalid publicBaseURL %q", badBase)
		}
	}
}

func TestParseAgentCardRejectsSecretsDuplicatesEscapesAndUnknownFields(t *testing.T) {
	card, err := BuildAccessPointCard("https://aiplex.example.com", "ap-1", []AgentSkill{{ID: "s1", Name: "Skill 1"}})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(card)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseAgentCard(raw)
	if err != nil {
		t.Fatalf("valid card parse failed: %v", err)
	}
	if parsed.URL != card.URL {
		t.Fatalf("round-trip URL mismatch: %q vs %q", parsed.URL, card.URL)
	}

	badJSONs := map[string]string{
		"authentication field": `{"name":"a","url":"https://example.com/a2a","version":"1.0","capabilities":{"streaming":true},"skills":[],"authentication":{"schemes":["Bearer"]}}`,
		"credentials field":    `{"name":"a","url":"https://example.com/a2a","version":"1.0","capabilities":{"streaming":true},"skills":[],"credentials":"secret"}`,
		"api_key field":        `{"name":"a","url":"https://example.com/a2a","version":"1.0","capabilities":{"streaming":true},"skills":[],"api_key":"sk-123"}`,
		"case spoofed Name":    `{"Name":"a","url":"https://example.com/a2a","version":"1.0","capabilities":{"streaming":true},"skills":[]}`,
		"escaped key":          `{"\u006eame":"a","url":"https://example.com/a2a","version":"1.0","capabilities":{"streaming":true},"skills":[]}`,
		"duplicate key":        `{"name":"a","name":"b","url":"https://example.com/a2a","version":"1.0","capabilities":{"streaming":true},"skills":[]}`,
		"trailing token":       string(raw) + `{}`,
	}
	for name, body := range badJSONs {
		if _, err := ParseAgentCard([]byte(body)); err == nil {
			t.Errorf("%s: expected rejection, got nil", name)
		}
	}
}

func TestParseRequestValidAndRejections(t *testing.T) {
	validCases := []struct {
		name          string
		body          string
		wantMethod    string
		wantTaskID    string
		wantStreaming bool
	}{
		{
			name:          "tasks/send with escapes in value",
			body:          `{"jsonrpc":"2.0","id":"req-1","method":"tasks/send","params":{"id":"task_1.a-b","message":{"role":"user","parts":[{"type":"text","text":"hello\n\"world\"\u0021 \uD83D\uDE00"}]}}}`,
			wantMethod:    MethodTasksSend,
			wantTaskID:    "task_1.a-b",
			wantStreaming: false,
		},
		{
			name:          "tasks/sendSubscribe integer id 0",
			body:          `{"jsonrpc":"2.0","id":0,"method":"tasks/sendSubscribe","params":{"id":"` + strings.Repeat("a", 128) + `"}}`,
			wantMethod:    MethodTasksSendSubscribe,
			wantTaskID:    strings.Repeat("a", 128),
			wantStreaming: true,
		},
		{
			name:          "tasks/get",
			body:          `{"jsonrpc":"2.0","id":42,"method":"tasks/get","params":{"id":"t1","historyLength":5}}`,
			wantMethod:    MethodTasksGet,
			wantTaskID:    "t1",
			wantStreaming: false,
		},
		{
			name:          "tasks/cancel",
			body:          `{"jsonrpc":"2.0","id":"c-1","method":"tasks/cancel","params":{"id":"t1"}}`,
			wantMethod:    MethodTasksCancel,
			wantTaskID:    "t1",
			wantStreaming: false,
		},
	}
	for _, tc := range validCases {
		t.Run(tc.name, func(t *testing.T) {
			req, err := ParseRequest([]byte(tc.body))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if req.Method != tc.wantMethod || req.TaskID != tc.wantTaskID || req.Streaming != tc.wantStreaming {
				t.Fatalf("got (%q, %q, %v), want (%q, %q, %v)", req.Method, req.TaskID, req.Streaming, tc.wantMethod, tc.wantTaskID, tc.wantStreaming)
			}
			if req.PayloadDigest == "" || !bytes.Equal(req.Body, []byte(tc.body)) {
				t.Fatal("body or digest not preserved")
			}
		})
	}

	rejectCases := map[string]string{
		"empty":                   "",
		"whitespace":              "   ",
		"batch array":             `[{"jsonrpc":"2.0","id":1,"method":"tasks/send","params":{"id":"t1"}}]`,
		"scalar":                  `"hello"`,
		"trailing object":         `{"jsonrpc":"2.0","id":1,"method":"tasks/send","params":{"id":"t1"}}{"extra":1}`,
		"trailing token":          `{"jsonrpc":"2.0","id":1,"method":"tasks/send","params":{"id":"t1"}} 123`,
		"duplicate top key":       `{"jsonrpc":"2.0","id":1,"method":"tasks/get","method":"tasks/cancel","params":{"id":"t1"}}`,
		"duplicate nested key":    `{"jsonrpc":"2.0","id":1,"method":"tasks/send","params":{"id":"t1","meta":{"k":1,"k":2}}}`,
		"duplicate deep array":    `{"jsonrpc":"2.0","id":1,"method":"tasks/send","params":{"id":"t1","items":[{"a":1,"a":2}]}}`,
		"escaped top key":         `{"jsonrpc":"2.0","id":1,"\u006dethod":"tasks/send","params":{"id":"t1"}}`,
		"escaped nested key":      `{"jsonrpc":"2.0","id":1,"method":"tasks/send","params":{"\u0069d":"t1"}}`,
		"escaped deep key":        `{"jsonrpc":"2.0","id":1,"method":"tasks/send","params":{"id":"t1","message":{"\u0072ole":"user"}}}`,
		"backslash quote key":     `{"jsonrpc":"2.0","id":1,"method":"tasks/send","params":{"id":"t1","meta":{"a\"b":1}}}`,
		"unknown method":          `{"jsonrpc":"2.0","id":1,"method":"tasks/list","params":{"id":"t1"}}`,
		"missing jsonrpc":         `{"id":1,"method":"tasks/send","params":{"id":"t1"}}`,
		"wrong jsonrpc":           `{"jsonrpc":"1.0","id":1,"method":"tasks/send","params":{"id":"t1"}}`,
		"missing id":              `{"jsonrpc":"2.0","method":"tasks/send","params":{"id":"t1"}}`,
		"null id":                 `{"jsonrpc":"2.0","id":null,"method":"tasks/send","params":{"id":"t1"}}`,
		"empty string id":         `{"jsonrpc":"2.0","id":"","method":"tasks/send","params":{"id":"t1"}}`,
		"float id":                `{"jsonrpc":"2.0","id":1.5,"method":"tasks/send","params":{"id":"t1"}}`,
		"bool id":                 `{"jsonrpc":"2.0","id":true,"method":"tasks/send","params":{"id":"t1"}}`,
		"case mismatch Method":    `{"jsonrpc":"2.0","id":1,"Method":"tasks/send","params":{"id":"t1"}}`,
		"case mismatch params.ID": `{"jsonrpc":"2.0","id":1,"method":"tasks/send","params":{"ID":"t1"}}`,
		"extra top field":         `{"jsonrpc":"2.0","id":1,"method":"tasks/send","params":{"id":"t1"},"tenant_id":"evil"}`,
		"missing params":          `{"jsonrpc":"2.0","id":1,"method":"tasks/send"}`,
		"non-object params":       `{"jsonrpc":"2.0","id":1,"method":"tasks/send","params":["t1"]}`,
		"missing params.id":       `{"jsonrpc":"2.0","id":1,"method":"tasks/send","params":{}}`,
		"numeric params.id":       `{"jsonrpc":"2.0","id":1,"method":"tasks/send","params":{"id":123}}`,
		"empty params.id":         `{"jsonrpc":"2.0","id":1,"method":"tasks/send","params":{"id":""}}`,
		"dot params.id":           `{"jsonrpc":"2.0","id":1,"method":"tasks/send","params":{"id":"."}}`,
		"dotdot params.id":        `{"jsonrpc":"2.0","id":1,"method":"tasks/send","params":{"id":".."}}`,
		"slash params.id":         `{"jsonrpc":"2.0","id":1,"method":"tasks/send","params":{"id":"t1/t2"}}`,
		"too long params.id":      `{"jsonrpc":"2.0","id":1,"method":"tasks/send","params":{"id":"` + strings.Repeat("a", 129) + `"}}`,
		"unpaired surrogate":      `{"jsonrpc":"2.0","id":1,"method":"tasks/send","params":{"id":"t1","text":"\uD800"}}`,
		"trailing comma":          `{"jsonrpc":"2.0","id":1,"method":"tasks/send","params":{"id":"t1",}}`,
		"invalid utf8":            "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tasks/send\",\"params\":{\"id\":\"t1\",\"v\":\"\xff\"}}",
	}
	for name, body := range rejectCases {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseRequest([]byte(body)); err == nil {
				t.Fatalf("%s: expected error, got nil", name)
			}
		})
	}

	// Oversized payload > MaxRequestBytes (8 MiB).
	big := make([]byte, MaxRequestBytes+1)
	copy(big, `{"jsonrpc":"2.0","id":1,"method":"tasks/send","params":{"id":"t1","pad":"`)
	for i := len(`{"jsonrpc":"2.0","id":1,"method":"tasks/send","params":{"id":"t1","pad":"`); i < len(big)-3; i++ {
		big[i] = 'x'
	}
	copy(big[len(big)-3:], `"}}`)
	if _, err := ParseRequest(big); err == nil {
		t.Fatal("oversized request accepted")
	}

	// Excessive JSON nesting depth > MaxJSONDepth.
	deep := `{"jsonrpc":"2.0","id":1,"method":"tasks/send","params":{"id":"t1","d":` + strings.Repeat(`{"a":`, MaxJSONDepth+5) + `1` + strings.Repeat(`}`, MaxJSONDepth+5) + `}}`
	if _, err := ParseRequest([]byte(deep)); err == nil {
		t.Fatal("overly nested JSON accepted")
	}
}

// An agent reads the method and the task that ParseRequest has checked, whatever else a
// request holds. The JSON decoder of Go shows it: it takes the last member with a name that
// differs in letter case only.
func TestAgentReadsTheCheckedTask(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 0))
	spelled := func(name string) string {
		letters := []rune(name)
		for i := range letters {
			for rng.IntN(20) == 0 {
				letters[i] = unicode.SimpleFold(letters[i])
			}
		}
		return string(letters)
	}
	member := func(name string, value func() string) (members []string) {
		for range 1 + rng.IntN(5)/4 { // sometimes twice
			members = append(members, `"`+spelled(name)+`":`+value())
		}
		return members
	}
	object := func(members ...[]string) string {
		all := slices.Concat(members...)
		rng.Shuffle(len(all), func(i, j int) { all[i], all[j] = all[j], all[i] })
		return "{" + strings.Join(all, ",") + "}"
	}
	oneOf := func(values ...string) func() string {
		return func() string { return values[rng.IntN(len(values))] }
	}
	accepted := 0
	for range 10000 {
		body := []byte(object(
			member("jsonrpc", oneOf(`"2.0"`)), member("id", oneOf(`1`)), member("method", oneOf(`"tasks/send"`, `"tasks/get"`)),
			member("params", func() string {
				return object(member("id", oneOf(`"t1"`, `"t2"`, `"t\u0033"`)), member("message", oneOf(`{"id":"t4"}`)))
			}),
		))
		request, err := ParseRequest(body)
		if err != nil {
			continue
		}
		accepted++
		var agent struct {
			Method string
			Params struct{ ID string }
		}
		if err := json.Unmarshal(body, &agent); err != nil || agent.Method != request.Method || agent.Params.ID != request.TaskID {
			t.Fatalf("%s: the agent reads %s of %q (%v), checked was %s of %q", body, agent.Method, agent.Params.ID, err, request.Method, request.TaskID)
		}
	}
	if accepted < 500 {
		t.Errorf("only %d requests were accepted", accepted)
	}
}

type trickleReader struct {
	data []byte
	step int
	pos  int
}

func (r *trickleReader) Read(p []byte) (int, error) {
	if r.pos >= len(r.data) {
		return 0, io.EOF
	}
	end := r.pos + r.step
	if end > len(r.data) {
		end = len(r.data)
	}
	if end-r.pos > len(p) {
		end = r.pos + len(p)
	}
	n := copy(p, r.data[r.pos:end])
	r.pos += n
	if r.pos >= len(r.data) {
		return n, io.EOF
	}
	return n, nil
}

type blockingReader struct {
	unblock <-chan struct{}
}

func (b *blockingReader) Read([]byte) (int, error) {
	<-b.unblock
	return 0, io.EOF
}

func TestValidateTaskStreamBoundsAndTermination(t *testing.T) {
	validMulti := ": heartbeat\r\n\r\n" +
		"event: message\r\n" +
		"id: ev-1\r\n" +
		"data: {\"jsonrpc\":\"2.0\",\"id\":\"1\",\"result\":{\"id\":\"t1\",\"status\":{\"state\":\"working\"},\"final\":false}}\r\n\r\n" +
		"data: {\"jsonrpc\":\"2.0\",\"id\":\"1\",\"result\":{\"id\":\"t1\",\"artifact\":{\"parts\":[{\"type\":\"text\",\"text\":\"part1\"}]}}}\r\n\r\n" +
		"retry: 1000\r\n" +
		"data: {\"jsonrpc\":\"2.0\",\"id\":\"1\",\"result\":{\"id\":\"t1\",\"status\":{\"state\":\"completed\"},\"final\":true}}\r\n\r\n"

	// Byte-at-a-time trickle validates CRLF boundaries across chunks.
	if err := ValidateTaskStream(&trickleReader{data: []byte(validMulti), step: 1}, 8192, 10, time.Second); err != nil {
		t.Fatalf("valid trickle stream rejected: %v", err)
	}

	// Single terminal Task object without explicit final field.
	singleTask := "data: {\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"id\":\"t1\",\"status\":{\"state\":\"completed\"}}}\n\n"
	if err := ValidateTaskStream(strings.NewReader(singleTask), 4096, 5, time.Second); err != nil {
		t.Fatalf("valid single-event task stream rejected: %v", err)
	}

	// Terminal JSON-RPC error frame.
	errStream := "data: {\"jsonrpc\":\"2.0\",\"id\":7,\"error\":{\"code\":-32001,\"message\":\"task failed\"}}\n\n"
	if err := ValidateTaskStream(strings.NewReader(errStream), 4096, 5, time.Second); err != nil {
		t.Fatalf("valid terminal error stream rejected: %v", err)
	}

	invalidStreams := map[string]string{
		"empty":                  "",
		"heartbeat only":         ": ping\n\n",
		"non-terminal eof":       "data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"id\":\"t1\",\"status\":{\"state\":\"working\"}}}\n\n",
		"truncated frame":        "data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"id\":\"t1\",\"status\":{\"state\":\"completed\"},\"final\":true}}\n",
		"event after terminal":   "data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"id\":\"t1\",\"status\":{\"state\":\"completed\"},\"final\":true}}\n\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"id\":\"t1\",\"status\":{\"state\":\"completed\"}}}\n\n",
		"server request":         "data: {\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tasks/cancel\",\"params\":{\"id\":\"t1\"}}\n\n",
		"mismatched stream ids":  "data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"id\":\"t1\",\"status\":{\"state\":\"working\"}}}\n\ndata: {\"jsonrpc\":\"2.0\",\"id\":2,\"result\":{\"id\":\"t1\",\"status\":{\"state\":\"completed\"},\"final\":true}}\n\n",
		"escaped key in sse":     "data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"id\":\"t1\",\"status\":{\"state\":\"completed\"},\"\\u0066inal\":true}}\n\n",
		"duplicate key in sse":   "data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"id\":\"t1\",\"id\":\"t2\",\"status\":{\"state\":\"completed\"},\"final\":true}}\n\n",
		"unsupported event type": "event: custom\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"id\":\"t1\",\"status\":{\"state\":\"completed\"},\"final\":true}}\n\n",
	}
	for name, body := range invalidStreams {
		t.Run(name, func(t *testing.T) {
			if err := ValidateTaskStream(strings.NewReader(body), 1<<20, 100, time.Second); err == nil {
				t.Fatalf("%s: expected rejection, got nil", name)
			}
		})
	}

	// Byte limit enforcement.
	if err := ValidateTaskStream(strings.NewReader(singleTask), int64(len(singleTask)-1), 5, time.Second); !errors.Is(err, ErrStreamBytesExceeded) {
		t.Fatalf("expected ErrStreamBytesExceeded, got %v", err)
	}

	// Event limit enforcement.
	twoEvents := "data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"id\":\"t1\",\"status\":{\"state\":\"working\"}}}\n\n" +
		"data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"id\":\"t1\",\"status\":{\"state\":\"completed\"},\"final\":true}}\n\n"
	if err := ValidateTaskStream(strings.NewReader(twoEvents), 4096, 1, time.Second); !errors.Is(err, ErrStreamEventsExceeded) {
		t.Fatalf("expected ErrStreamEventsExceeded, got %v", err)
	}

	// Duration enforcement via injected clock (zero time.Sleep).
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 8, 5, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	pr, pw := io.Pipe()
	defer pr.Close()
	go func() {
		defer pw.Close()
		_, _ = pw.Write([]byte("data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"id\":\"t1\",\"status\":{\"state\":\"working\"}}}\n\n"))
		clockMu.Lock()
		now = now.Add(2 * time.Minute)
		clockMu.Unlock()
		_, _ = pw.Write([]byte("data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"id\":\"t1\",\"status\":{\"state\":\"completed\"},\"final\":true}}\n\n"))
	}()
	err := ValidateTaskStreamContext(context.Background(), pr, StreamOptions{
		MaxBytes:    8192,
		MaxEvents:   10,
		MaxDuration: time.Minute,
		Now:         clock,
	})
	if !errors.Is(err, ErrStreamDurationExceeded) {
		t.Fatalf("expected ErrStreamDurationExceeded from injected clock, got %v", err)
	}

	// Hanging reader must terminate without silent hang when maxDuration elapses.
	unblock := make(chan struct{})
	defer close(unblock)
	err = ValidateTaskStream(&blockingReader{unblock: unblock}, 4096, 10, 5*time.Millisecond)
	if !errors.Is(err, ErrStreamDurationExceeded) {
		t.Fatalf("expected ErrStreamDurationExceeded on hanging reader, got %v", err)
	}
}

// Each row is a call for "task-1": what its caller may do before, and whether they get the
// task. The rows build on each other.
func TestTaskOwnershipStoresContractAndConcurrency(t *testing.T) {
	ctx, store := context.Background(), NewResourceTaskStore(resources.NewMemoryStore())
	const agent, second, moved = "https://agent.example", "https://second.example", "https://moved.example"
	for _, call := range []struct {
		name                                           string
		tenant, principal, actor, connection, endpoint string
		verify, bind                                   error
	}{
		{"the first caller", "tenant-a", "alice", "actor-1", "conn-1", agent, ErrTaskNotFound, nil},
		{"the owner again", "tenant-a", "alice", "actor-1", "conn-1", agent, nil, nil},
		{"another principal", "tenant-a", "bob", "actor-1", "conn-1", agent, ErrTaskForbidden, ErrTaskForbidden},
		{"another actor", "tenant-a", "alice", "actor-2", "conn-1", agent, ErrTaskForbidden, ErrTaskForbidden},
		{"no actor", "tenant-a", "alice", "", "conn-1", agent, ErrTaskForbidden, ErrTaskForbidden},
		{"another principal at a second connection to the agent", "tenant-a", "bob", "", "conn-2", agent, ErrTaskForbidden, ErrTaskForbidden},
		{"the owner at a second connection to the agent", "tenant-a", "alice", "actor-1", "conn-2", agent, nil, nil},
		{"another principal at the address with a slash", "tenant-a", "bob", "", "conn-6", agent + "/", ErrTaskForbidden, ErrTaskForbidden},
		{"another principal at the address in capital letters", "tenant-a", "bob", "", "conn-7", strings.ToUpper(agent), ErrTaskForbidden, ErrTaskForbidden},
		{"another principal at another agent", "tenant-a", "bob", "", "conn-3", second, ErrTaskNotFound, nil},
		{"the owner at another agent", "tenant-a", "alice", "actor-1", "conn-3", second, ErrTaskForbidden, ErrTaskForbidden},
		{"another principal after the connection got a new endpoint", "tenant-a", "bob", "", "conn-1", moved, ErrTaskForbidden, ErrTaskForbidden},
		{"the owner after the connection got a new endpoint", "tenant-a", "alice", "actor-1", "conn-1", moved, nil, nil},
		{"another principal at a second connection to the new endpoint", "tenant-a", "bob", "", "conn-4", moved, ErrTaskForbidden, ErrTaskForbidden},
		{"another principal at an unknown endpoint", "tenant-a", "carol", "", "conn-5", "", ErrTaskForbidden, ErrTaskForbidden},
		{"another tenant", "tenant-b", "bob", "", "conn-1", agent, ErrTaskNotFound, nil},
	} {
		caller := TaskOwner{TaskID: "task-1", TenantID: call.tenant, PrincipalID: call.principal, ActorID: call.actor, ConnectionID: call.connection, Endpoint: call.endpoint}
		if err := store.VerifyOwner(ctx, caller); !errors.Is(err, call.verify) {
			t.Fatalf("%s: VerifyOwner = %v, want %v", call.name, err, call.verify)
		}
		if err := store.Bind(ctx, caller); !errors.Is(err, call.bind) {
			t.Fatalf("%s: Bind = %v, want %v", call.name, err, call.bind)
		}
	}

	for _, invalid := range []TaskOwner{
		{TaskID: "../bad", TenantID: "tenant-a", PrincipalID: "alice", ConnectionID: "conn-1"},
		{TaskID: "task-1", TenantID: "tenant-a", ConnectionID: "conn-1"},
		{TaskID: "task-1", TenantID: "tenant-a", PrincipalID: "alice"},
	} {
		if err := store.Bind(ctx, invalid); !errors.Is(err, ErrTaskInvalid) {
			t.Fatalf("Bind %+v = %v, want ErrTaskInvalid", invalid, err)
		}
		if err := store.VerifyOwner(ctx, invalid); !errors.Is(err, ErrTaskInvalid) {
			t.Fatalf("VerifyOwner %+v = %v, want ErrTaskInvalid", invalid, err)
		}
	}

	// Concurrent CAS Bind race: multiple callers race on the exact same task_id.
	const workers = 16
	start := make(chan struct{})
	var wg sync.WaitGroup
	type outcome struct {
		principal string
		err       error
	}
	results := make(chan outcome, workers)
	for i := 0; i < workers; i++ {
		principal := "alice"
		if i%2 == 1 {
			principal = "bob"
		}
		wg.Add(1)
		go func(p string) {
			defer wg.Done()
			<-start
			err := store.Bind(ctx, TaskOwner{
				TaskID:       "raced-task",
				TenantID:     "tenant-a",
				PrincipalID:  p,
				ConnectionID: "conn-1",
			})
			results <- outcome{principal: p, err: err}
		}(principal)
	}
	close(start)
	wg.Wait()
	close(results)

	winners := map[string]int{}
	for res := range results {
		if res.err == nil {
			winners[res.principal]++
		} else if !errors.Is(res.err, ErrTaskForbidden) {
			t.Fatalf("unexpected race error for %s: %v", res.principal, res.err)
		}
	}
	if len(winners) != 1 || winners["alice"]+winners["bob"] != workers/2 {
		t.Fatalf("CAS race allowed multiple owners or wrong counts: %+v", winners)
	}
}

// Streams are validated with the line endings a client uses: a lone CR ends
// a line, so a data line cannot hide behind a comment on the same LF line.
func TestValidateTaskStreamUsesClientLineEndings(t *testing.T) {
	final := "data: {\"jsonrpc\":\"2.0\",\"id\":\"1\",\"result\":{\"id\":\"t1\",\"status\":{\"state\":\"completed\"},\"final\":true}}"
	if err := ValidateTaskStream(&trickleReader{data: []byte(final + "\r\r"), step: 1}, 4096, 5, time.Second); err != nil {
		t.Fatalf("CR-framed stream refused: %v", err)
	}
	hidden := ": c\rdata: {\"jsonrpc\":\"2.0\",\"id\":\"2\",\"result\":{}}\n\n" + final + "\n\n"
	if err := ValidateTaskStream(strings.NewReader(hidden), 4096, 5, time.Second); !errors.Is(err, ErrStreamInvalid) {
		t.Fatalf("data after a lone CR was not validated: %v", err)
	}
}

func TestValidateTaskStreamAcceptsExtraBlankLine(t *testing.T) {
	stream := "data: {\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"id\":\"t1\",\"status\":{\"state\":\"completed\"}}}\n\n\n"
	if err := ValidateTaskStream(strings.NewReader(stream), 4096, 5, time.Second); err != nil {
		t.Fatalf("SSE stream with trailing blank newline rejected: %v", err)
	}

	incomplete := "data: {\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"id\":\"t1\",\"status\":{\"state\":\"completed\"}}}\n\ndata: {\"jsonrpc\":\"2.0\""
	if err := ValidateTaskStream(strings.NewReader(incomplete), 4096, 5, time.Second); !errors.Is(err, ErrStreamInvalid) {
		t.Fatalf("incomplete trailing SSE frame = %v, want ErrStreamInvalid", err)
	}
}
