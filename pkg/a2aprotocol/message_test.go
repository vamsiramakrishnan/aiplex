package a2aprotocol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

// messageBody builds a message/send request whose message has the usual
// members followed by extra (raw JSON members, each with a leading comma).
func messageBody(method, extra string) string {
	return `{"jsonrpc":"2.0","id":1,"method":"` + method + `","params":{"message":{"role":"user","messageId":"m1","parts":[{"kind":"text","text":"hi"}]` + extra + `}}}`
}

// paramsBody builds a message/send request with the given params object.
func paramsBody(params string) string {
	return `{"jsonrpc":"2.0","id":1,"method":"message/send","params":` + params + `}`
}

const okMessage = `{"kind":"message","role":"user","messageId":"m1","parts":[{}]}`

var refusedMessageRequests = map[string]string{
	"push notification config": paramsBody(`{"message":` + okMessage + `,"configuration":{"pushNotificationConfig":{"url":"https://x"}}}`),
	"configuration not object": paramsBody(`{"message":` + okMessage + `,"configuration":null}`),
	"referenceTaskIds":         messageBody(MethodMessageSend, `,"referenceTaskIds":["a"]`),
	"taskid":                   messageBody(MethodMessageSend, `,"taskid":"a"`),
	"task_id":                  messageBody(MethodMessageSend, `,"task_id":"a"`),
	"TaskId":                   messageBody(MethodMessageSend, `,"TaskId":"a"`),
	"taskId and TASKID":        messageBody(MethodMessageSend, `,"taskId":"a","TASKID":"b"`),
	"message tenant":           messageBody(MethodMessageSend, `,"tenant":"other"`),
	"params tenant":            paramsBody(`{"message":` + okMessage + `,"tenant":"other"}`),
	"params id":                paramsBody(`{"message":` + okMessage + `,"id":"a"}`),
	"no params":                `{"jsonrpc":"2.0","id":1,"method":"message/send"}`,
	"params not object":        paramsBody(`[]`),
	"no message":               paramsBody(`{}`),
	"role agent":               paramsBody(`{"message":{"role":"agent","messageId":"m1","parts":[{}]}}`),
	"no role":                  paramsBody(`{"message":{"messageId":"m1","parts":[{}]}}`),
	"kind task":                paramsBody(`{"message":{"kind":"task","role":"user","messageId":"m1","parts":[{}]}}`),
	"kind null":                paramsBody(`{"message":{"kind":null,"role":"user","messageId":"m1","parts":[{}]}}`),
	"empty parts":              paramsBody(`{"message":{"role":"user","messageId":"m1","parts":[]}}`),
	"parts of numbers":         paramsBody(`{"message":{"role":"user","messageId":"m1","parts":[1]}}`),
	"context id with slash":    messageBody(MethodMessageSend, `,"contextId":"a/b"`),
	"task id dot segment":      messageBody(MethodMessageSend, `,"taskId":".."`),
	"task id null":             messageBody(MethodMessageSend, `,"taskId":null`),
	"empty message id":         paramsBody(`{"message":{"role":"user","messageId":"","parts":[{}]}}`),
	"long message id":          paramsBody(`{"message":{"role":"user","messageId":"` + strings.Repeat("m", 257) + `","parts":[{}]}}`),
	"duplicate taskId":         messageBody(MethodMessageSend, `,"taskId":"a","taskId":"b"`),
	"batch":                    `[` + messageBody(MethodMessageSend, "") + `]`,
	"extra top member":         `{"jsonrpc":"2.0","id":1,"method":"message/send","tenant":"x","params":{"message":` + okMessage + `}}`,
	"version 1.0":              `{"jsonrpc":"1.0","id":1,"method":"message/send","params":{"message":` + okMessage + `}}`,
	"no id":                    `{"jsonrpc":"2.0","method":"message/send","params":{"message":` + okMessage + `}}`,
	"null id":                  `{"jsonrpc":"2.0","id":null,"method":"message/send","params":{"message":` + okMessage + `}}`,
	"A2A 1.0 method":           messageBody("SendMessage", ""),
	"method not a string":      `{"jsonrpc":"2.0","id":1,"method":7,"params":{}}`,
	"empty body":               "",
}

var oldMethodRequests = []string{
	`{"jsonrpc":"2.0","id":1,"method":"tasks/send","params":{"id":"t1","message":{"role":"user"}}}`,
	`{"jsonrpc":"2.0","id":"a","method":"tasks/sendSubscribe","params":{"id":"t1"}}`,
	`{"jsonrpc":"2.0","id":2,"method":"tasks/get","params":{"id":"t1"}}`,
	`{"jsonrpc":"2.0","id":3,"method":"tasks/cancel","params":{"id":"t1"}}`,
}

func TestParseGatewayRequestMessage(t *testing.T) {
	for _, tc := range []struct {
		method, extra, task, context string
		streaming                    bool
	}{
		{method: MethodMessageSend},
		{method: MethodMessageSend, extra: `,"kind":"message","taskId":"t-1","contextId":"c-1"`, task: "t-1", context: "c-1"},
		{method: MethodMessageStream, streaming: true},
		{method: MethodMessageStream, extra: `,"contextId":"c-1"`, context: "c-1", streaming: true},
	} {
		body := []byte(messageBody(tc.method, tc.extra))
		req, err := ParseGatewayRequest(body)
		if err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		if !req.IsMessage() || req.Method != tc.method || req.TaskID != tc.task || req.ContextID != tc.context || req.Streaming != tc.streaming {
			t.Errorf("%s: got %+v", body, req)
		}
		if req.JSONRPC != "2.0" || string(req.ID) != "1" || !bytes.Equal(req.Body, body) || len(req.PayloadDigest) != 64 || !isJSONObject(req.Params) {
			t.Errorf("%s: envelope fields not filled: %+v", body, req)
		}
	}
}

func TestParseGatewayRequestRefuses(t *testing.T) {
	for name, body := range refusedMessageRequests {
		t.Run(name, func(t *testing.T) {
			if req, err := ParseGatewayRequest([]byte(body)); !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("got %+v, %v; want ErrInvalidRequest", req, err)
			}
		})
	}
	_, err := ParseGatewayRequest([]byte(messageBody("SendMessage", "")))
	if err == nil || !strings.Contains(err.Error(), "0.3") {
		t.Fatalf("a 1.0 method should be told to use 0.3, got %v", err)
	}
}

func TestParseGatewayRequestKeepsOldMethods(t *testing.T) {
	for _, body := range oldMethodRequests {
		want, err := ParseRequest([]byte(body))
		if err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		got, err := ParseGatewayRequest([]byte(body))
		if err != nil || !reflect.DeepEqual(got, want) || got.IsMessage() {
			t.Errorf("%s: got %+v, %v; want %+v", body, got, err, want)
		}
	}
	if _, err := ParseRequest([]byte(messageBody(MethodMessageSend, ""))); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("ParseRequest must still refuse message/send, got %v", err)
	}
}

func FuzzParseGatewayRequest(f *testing.F) {
	for _, body := range refusedMessageRequests {
		f.Add([]byte(body))
	}
	for _, body := range oldMethodRequests {
		f.Add([]byte(body))
	}
	f.Add([]byte(messageBody(MethodMessageSend, "")))
	f.Add([]byte(messageBody(MethodMessageStream, `,"taskId":"t-1","contextId":"c-1"`)))
	f.Fuzz(func(t *testing.T, body []byte) {
		if len(body) > 1<<16 {
			t.Skip()
		}
		old, oldErr := ParseRequest(body)
		got, err := ParseGatewayRequest(body)
		if oldErr == nil && (err != nil || !reflect.DeepEqual(got, old)) {
			t.Fatalf("differs from ParseRequest: %+v, %v", got, err)
		}
		if err != nil {
			return
		}
		if !got.IsMessage() {
			if oldErr != nil {
				t.Fatalf("accepted what ParseRequest refuses: %v", oldErr)
			}
			return
		}
		checkAgentReadsTheSameIDs(t, body, got)
	})
}

// checkAgentReadsTheSameIDs decodes the forwarded body as an agent may (Go
// matches keys without regard to case) and requires the IDs that were checked.
func checkAgentReadsTheSameIDs(t *testing.T, body []byte, got Request) {
	t.Helper()
	if !bytes.Equal(got.Body, body) {
		t.Fatal("Body differs from the input")
	}
	var agent struct {
		Params struct {
			Message struct {
				TaskID    string `json:"taskId"`
				ContextID string `json:"contextId"`
			} `json:"message"`
		} `json:"params"`
	}
	if err := json.Unmarshal(got.Body, &agent); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if m := agent.Params.Message; m.TaskID != got.TaskID || m.ContextID != got.ContextID {
		t.Fatalf("agent reads %q/%q, gateway checked %q/%q", m.TaskID, m.ContextID, got.TaskID, got.ContextID)
	}
	for _, id := range []string{got.TaskID, got.ContextID} {
		if id != "" && !ValidTaskID(id) {
			t.Fatalf("invalid ID %q accepted", id)
		}
	}
}

func TestResultRefs(t *testing.T) {
	for name, tc := range map[string]struct {
		result          string
		tasks, contexts []string
	}{
		"task":                      {result: `{"kind":"task","id":"t1","contextId":"c1","status":{}}`, tasks: []string{"t1"}, contexts: []string{"c1"}},
		"task without context":      {result: `{"kind":"task","id":"t1"}`, tasks: []string{"t1"}},
		"task repeating its id":     {result: `{"kind":"task","id":"t1","taskId":"t1"}`, tasks: []string{"t1"}},
		"task naming a second task": {result: `{"kind":"task","id":"t1","taskId":"t2"}`, tasks: []string{"t1", "t2"}},
		"message":                   {result: `{"kind":"message","taskId":"t1","contextId":"c1"}`, tasks: []string{"t1"}, contexts: []string{"c1"}},
		"bare message":              {result: `{"kind":"message"}`},
		"status update":             {result: `{"kind":"status-update","taskId":"t1","contextId":"c1"}`, tasks: []string{"t1"}, contexts: []string{"c1"}},
		"bare status update":        {result: `{"kind":"status-update"}`},
		"artifact update":           {result: `{"kind":"artifact-update","taskId":"t1","contextId":"c1"}`, tasks: []string{"t1"}, contexts: []string{"c1"}},
		"bare artifact update":      {result: `{"kind":"artifact-update"}`},
	} {
		got, err := ResultRefs(json.RawMessage(tc.result))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if want := (Refs{TaskIDs: tc.tasks, ContextIDs: tc.contexts}); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: refs = %+v, want %+v", name, got, want)
		}
	}
	for name, result := range map[string]string{
		"no kind":           `{"id":"t1"}`,
		"unknown kind":      `{"kind":"x"}`,
		"kind not a string": `{"kind":7}`,
		"kind null":         `{"kind":null}`,
		"Kind":              `{"Kind":"message"}`,
		"task without id":   `{"kind":"task","contextId":"c1"}`,
		"id a number":       `{"kind":"task","id":7}`,
		"empty id":          `{"kind":"task","id":""}`,
		"contextId null":    `{"kind":"message","contextId":null}`,
		"taskId with slash": `{"kind":"message","taskId":"a/b"}`,
		"message bad id":    `{"kind":"message","id":7}`,
		"key ID":            `{"kind":"task","id":"t1","ID":"t2"}`,
		"key taskid":        `{"kind":"message","taskid":"t1"}`,
		"key ContextId":     `{"kind":"message","ContextId":"c1"}`,
		"duplicate key":     `{"kind":"message","taskId":"a","taskId":"b"}`,
		"array":             `[]`,
		"null":              `null`,
		"empty":             ``,
		"trailing data":     `{"kind":"message"}{}`,
	} {
		if got, err := ResultRefs(json.RawMessage(result)); !errors.Is(err, ErrInvalidResponse) {
			t.Errorf("%s: refs = %+v, err = %v, want ErrInvalidResponse", name, got, err)
		}
	}
}

func TestMessageResponseRefs(t *testing.T) {
	const result = `"result":{"kind":"task","id":"t1","contextId":"c1"}`
	const rpcErr = `"error":{"code":-32001,"message":"no"}`
	answer := func(members string) []byte { return []byte(`{"jsonrpc":"2.0","id":1,` + members + `}`) }
	id := json.RawMessage(`1`)

	refs, isErr, err := MessageResponseRefs(answer(result), id)
	want := Refs{TaskIDs: []string{"t1"}, ContextIDs: []string{"c1"}}
	if err != nil || isErr || !reflect.DeepEqual(refs, want) {
		t.Errorf("result: refs = %+v, rpcError = %v, err = %v", refs, isErr, err)
	}
	refs, isErr, err = MessageResponseRefs(answer(rpcErr), id)
	if err != nil || !isErr || !reflect.DeepEqual(refs, Refs{}) {
		t.Errorf("error member: refs = %+v, rpcError = %v, err = %v", refs, isErr, err)
	}
	for name, body := range map[string][]byte{
		"both":                    answer(result + "," + rpcErr),
		"neither":                 []byte(`{"jsonrpc":"2.0","id":1}`),
		"other id":                []byte(`{"jsonrpc":"2.0","id":2,` + result + `}`),
		"id of another type":      []byte(`{"jsonrpc":"2.0","id":"1",` + result + `}`),
		"no jsonrpc":              []byte(`{"id":1,` + result + `}`),
		"unknown member":          answer(result + `,"extra":1`),
		"duplicate key in result": answer(`"result":{"kind":"task","id":"t1","id":"t2"}`),
		"trailing data":           append(answer(result), []byte(`{}`)...),
		"error without code":      answer(`"error":{"message":"no"}`),
		"unreadable result":       answer(`"result":{"id":"t1"}`),
		"not an object":           []byte(`[]`),
	} {
		refs, isErr, err := MessageResponseRefs(body, id)
		if !errors.Is(err, ErrInvalidResponse) || isErr || !reflect.DeepEqual(refs, Refs{}) {
			t.Errorf("%s: refs = %+v, rpcError = %v, err = %v, want ErrInvalidResponse", name, refs, isErr, err)
		}
	}
	if _, _, err := MessageResponseRefs(answer(result), nil); !errors.Is(err, ErrInvalidResponse) {
		t.Errorf("no request id: err = %v, want ErrInvalidResponse", err)
	}
}

// sseEvents frames each JSON-RPC member set as one event of request 1.
func sseEvents(members ...string) string {
	var b strings.Builder
	for _, m := range members {
		b.WriteString(`data: {"jsonrpc":"2.0","id":1,` + m + "}\n\n")
	}
	return b.String()
}

// validateStream validates stream as the answer to a message/stream.
func validateStream(stream string, onResult func(json.RawMessage) error) error {
	return ValidateTaskStreamContext(context.Background(), strings.NewReader(stream), StreamOptions{
		MaxBytes: 4096, MaxEvents: 10, MaxDuration: time.Second, OnResult: onResult, Messages: true,
	})
}

const (
	messageResult = `"result":{"kind":"message","role":"agent","messageId":"m1","parts":[]}`
	workingResult = `"result":{"kind":"task","id":"t1","status":{"state":"working"}}`
	finalResult   = `"result":{"kind":"status-update","taskId":"t1","status":{"state":"completed"},"final":true}`
)

func TestStreamMessageResultIsTerminal(t *testing.T) {
	if err := validateStream(sseEvents(messageResult), nil); err != nil {
		t.Fatalf("one message event: %v", err)
	}
	withStatus := `"result":{"kind":"message","final":false,"status":{"state":"working"}}`
	if err := validateStream(sseEvents(withStatus), nil); err != nil {
		t.Fatalf("message event with status: %v", err)
	}
	err := validateStream(sseEvents(messageResult, finalResult), nil)
	if !errors.Is(err, ErrStreamInvalid) {
		t.Fatalf("event after a message: err = %v, want ErrStreamInvalid", err)
	}
}

func TestStreamTaskInputRequiredEndsTheStream(t *testing.T) {
	inputRequired := `"result":{"kind":"task","id":"t1","status":{"state":"input-required"}}`
	if err := validateStream(sseEvents(workingResult, inputRequired), nil); err != nil {
		t.Fatalf("input-required task: %v", err)
	}
	if err := validateStream(sseEvents(inputRequired, finalResult), nil); !errors.Is(err, ErrStreamInvalid) {
		t.Fatalf("event after input-required: err = %v, want ErrStreamInvalid", err)
	}
	for name, result := range map[string]string{
		"final false":   `"result":{"kind":"task","id":"t1","final":false,"status":{"state":"input-required"}}`,
		"status update": `"result":{"kind":"status-update","taskId":"t1","status":{"state":"input-required"}}`,
	} {
		if err := validateStream(sseEvents(result), nil); !errors.Is(err, ErrStreamInvalid) {
			t.Errorf("%s: err = %v, want ErrStreamInvalid", name, err)
		}
	}
}

func TestStreamOldMethodsKeepTheirEndRule(t *testing.T) {
	inputRequired := `"result":{"kind":"task","id":"t1","status":{"state":"input-required"}}`
	for name, stream := range map[string]string{
		"input-required then final": sseEvents(inputRequired, finalResult),
		"message then final":        sseEvents(messageResult, finalResult),
	} {
		err := ValidateTaskStreamContext(context.Background(), strings.NewReader(stream), StreamOptions{
			MaxBytes: 4096, MaxEvents: 10, MaxDuration: time.Second,
		})
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestStreamOnResultSeesEveryResultAndCanRefuse(t *testing.T) {
	var seen []string
	record := func(r json.RawMessage) error {
		seen = append(seen, `"result":`+string(r))
		return nil
	}
	if err := validateStream(sseEvents(workingResult, finalResult), record); err != nil {
		t.Fatalf("stream: %v", err)
	}
	if want := []string{workingResult, finalResult}; !reflect.DeepEqual(seen, want) {
		t.Errorf("results = %q, want %q", seen, want)
	}

	seen = nil
	if err := validateStream(sseEvents(`"error":{"code":-32001,"message":"no"}`), record); err != nil || len(seen) != 0 {
		t.Errorf("error event: err = %v, results = %q", err, seen)
	}

	refusal := errors.New("refused")
	calls := 0
	err := validateStream(sseEvents(workingResult, finalResult), func(json.RawMessage) error {
		calls++
		return refusal
	})
	if err != refusal || calls != 1 {
		t.Errorf("refusal: err = %v, calls = %d", err, calls)
	}
}

func TestStreamWithoutKindIsUnchanged(t *testing.T) {
	for name, result := range map[string]string{
		"no kind":           `"result":{"id":"t1","status":{"state":"input-required"}}`,
		"kind not a string": `"result":{"kind":7,"id":"t1","status":{"state":"input-required"}}`,
		"message, no kind":  `"result":{"role":"agent","messageId":"m1","parts":[]}`,
	} {
		if err := validateStream(sseEvents(result), nil); !errors.Is(err, ErrStreamInvalid) {
			t.Errorf("%s: err = %v, want ErrStreamInvalid", name, err)
		}
	}
}
