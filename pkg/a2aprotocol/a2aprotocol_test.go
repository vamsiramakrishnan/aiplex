package a2aprotocol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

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

func TestTaskOwnershipStoresContractAndConcurrency(t *testing.T) {
	runContract := func(t *testing.T, newStore func(clock func() time.Time) TaskOwnershipStore) {
		t.Helper()
		var clockMu sync.Mutex
		now := time.Date(2026, 12, 8, 5, 0, 0, 0, time.UTC)
		clock := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}
		advance := func(d time.Duration) {
			clockMu.Lock()
			now = now.Add(d)
			clockMu.Unlock()
		}

		store := newStore(clock)
		ctx := context.Background()

		owner := TaskOwner{
			TaskID:        "task-1",
			TenantID:      "tenant-a",
			PrincipalID:   "alice",
			ActorID:       "actor-1",
			AccessPointID: "ap-1",
			ConnectionID:  "conn-1",
		}
		if err := store.Bind(ctx, owner); err != nil {
			t.Fatalf("initial Bind failed: %v", err)
		}

		// Idempotent for identical (TenantID, PrincipalID, ActorID, ConnectionID).
		if err := store.Bind(ctx, owner); err != nil {
			t.Fatalf("idempotent Bind failed: %v", err)
		}

		// VerifyOwner succeeds for exact owner.
		got, err := store.VerifyOwner(ctx, "tenant-a", "alice", "actor-1", "conn-1", "task-1")
		if err != nil || got.TaskID != "task-1" || got.PrincipalID != "alice" {
			t.Fatalf("VerifyOwner failed: %+v, %v", got, err)
		}

		// Stealing task_id with different principal, actor, or connection fails with ErrTaskForbidden.
		for _, thief := range []TaskOwner{
			{TaskID: "task-1", TenantID: "tenant-a", PrincipalID: "bob", ActorID: "actor-1", ConnectionID: "conn-1"},
			{TaskID: "task-1", TenantID: "tenant-a", PrincipalID: "alice", ActorID: "actor-2", ConnectionID: "conn-1"},
			{TaskID: "task-1", TenantID: "tenant-a", PrincipalID: "alice", ActorID: "", ConnectionID: "conn-1"},
			{TaskID: "task-1", TenantID: "tenant-a", PrincipalID: "alice", ActorID: "actor-1", ConnectionID: "conn-2"},
		} {
			if err := store.Bind(ctx, thief); !errors.Is(err, ErrTaskForbidden) {
				t.Fatalf("thief Bind %+v = %v, want ErrTaskForbidden", thief, err)
			}
		}

		// VerifyOwner fails closed on wrong principal, actor, connection, unknown task, or cross-tenant.
		if _, err := store.VerifyOwner(ctx, "tenant-a", "bob", "actor-1", "conn-1", "task-1"); !errors.Is(err, ErrTaskForbidden) {
			t.Fatalf("wrong principal VerifyOwner = %v, want ErrTaskForbidden", err)
		}
		if _, err := store.VerifyOwner(ctx, "tenant-a", "alice", "actor-2", "conn-1", "task-1"); !errors.Is(err, ErrTaskForbidden) {
			t.Fatalf("wrong actor VerifyOwner = %v, want ErrTaskForbidden", err)
		}
		if _, err := store.VerifyOwner(ctx, "tenant-a", "alice", "actor-1", "conn-2", "task-1"); !errors.Is(err, ErrTaskForbidden) {
			t.Fatalf("wrong connection VerifyOwner = %v, want ErrTaskForbidden", err)
		}
		if _, err := store.VerifyOwner(ctx, "tenant-a", "alice", "actor-1", "conn-1", "missing-task"); !errors.Is(err, ErrTaskNotFound) {
			t.Fatalf("missing task VerifyOwner = %v, want ErrTaskNotFound", err)
		}
		if _, err := store.VerifyOwner(ctx, "tenant-b", "alice", "actor-1", "conn-1", "task-1"); !errors.Is(err, ErrTaskNotFound) {
			t.Fatalf("cross-tenant VerifyOwner = %v, want ErrTaskNotFound", err)
		}

		// Invalid task IDs / coordinates fail closed with ErrTaskInvalid.
		if err := store.Bind(ctx, TaskOwner{TaskID: "../bad", TenantID: "tenant-a", PrincipalID: "alice", ConnectionID: "conn-1"}); !errors.Is(err, ErrTaskInvalid) {
			t.Fatalf("invalid task_id Bind = %v, want ErrTaskInvalid", err)
		}
		if _, err := store.VerifyOwner(ctx, "tenant-a", "alice", "actor-1", "conn-1", "../bad"); !errors.Is(err, ErrTaskInvalid) {
			t.Fatalf("invalid task_id VerifyOwner = %v, want ErrTaskInvalid", err)
		}

		// TTL expiration via injected clock.
		advance(10 * time.Minute)
		if _, err := store.VerifyOwner(ctx, "tenant-a", "alice", "actor-1", "conn-1", "task-1"); !errors.Is(err, ErrTaskExpired) {
			t.Fatalf("expired VerifyOwner = %v, want ErrTaskExpired", err)
		}
		if err := store.Bind(ctx, owner); !errors.Is(err, ErrTaskExpired) {
			t.Fatalf("expired idempotent Bind = %v, want ErrTaskExpired", err)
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

	t.Run("MemoryTaskStore", func(t *testing.T) {
		runContract(t, func(clock func() time.Time) TaskOwnershipStore {
			return NewMemoryTaskStore(WithTaskClock(clock), WithTaskTTL(5*time.Minute))
		})
	})

	t.Run("ResourceTaskStore", func(t *testing.T) {
		runContract(t, func(clock func() time.Time) TaskOwnershipStore {
			return NewResourceTaskStore(resources.NewMemoryStore(), WithTaskClock(clock), WithTaskTTL(5*time.Minute))
		})
	})
}

func TestMemoryTaskStoreBoundsPurgeAndCrossTenantIsolation(t *testing.T) {
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 8, 5, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	store := NewMemoryTaskStore(WithTaskClock(clock), WithTaskTTL(5*time.Minute), WithMaxTasks(2))
	ctx := context.Background()

	if err := store.Bind(ctx, TaskOwner{TaskID: "t1", TenantID: "tenant-a", PrincipalID: "alice", ConnectionID: "c1"}); err != nil {
		t.Fatal(err)
	}
	// Cross-tenant attempt to bind the same task_id succeeds in its own tenant namespace.
	if err := store.Bind(ctx, TaskOwner{TaskID: "t1", TenantID: "tenant-b", PrincipalID: "alice", ConnectionID: "c1"}); err != nil {
		t.Fatalf("cross-tenant Bind = %v, want nil", err)
	}
	// Store is full at capacity 2.
	if err := store.Bind(ctx, TaskOwner{TaskID: "t3", TenantID: "tenant-a", PrincipalID: "alice", ConnectionID: "c1"}); !errors.Is(err, ErrTaskStoreFull) {
		t.Fatalf("full store Bind = %v, want ErrTaskStoreFull", err)
	}

	// Advancing past TTL purges expired entries on next Bind.
	clockMu.Lock()
	now = now.Add(6 * time.Minute)
	clockMu.Unlock()
	if err := store.Bind(ctx, TaskOwner{TaskID: "t3", TenantID: "tenant-a", PrincipalID: "alice", ConnectionID: "c1"}); err != nil {
		t.Fatalf("Bind after TTL expiry failed: %v", err)
	}
	if store.Len() != 1 {
		t.Fatalf("expected 1 entry after expired purge, got %d", store.Len())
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
