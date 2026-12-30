package a2aprotocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

// FuzzParseRequest compares the gateway's reading of a request with what an
// agent's plain JSON decoder reads from the same bytes. Two readings of one
// task ID would let a caller be checked for one task and reach another.
func FuzzParseRequest(f *testing.F) {
	seeds := []string{
		`{"jsonrpc":"2.0","id":1,"method":"tasks/send","params":{"id":"task-1","message":{"role":"user","parts":[{"type":"text","text":"hi"}]}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tasks/sendSubscribe","params":{"id":"task-1"}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tasks/get","params":{"id":"task-1"}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tasks/cancel","params":{"id":"task-1"}}`,
		`{"jsonrpc":"2.0","id":1,"method":"tasks/get","params":{"id":"a","ID":"b"}}`,
		`{"jsonrpc":"2.0","id":1,"method":"tasks/get","params":{"id":"a","id":"b"}}`,
		`{"jsonrpc":"2.0","id":1,"method":"tasks/get","params":{"\u0069d":"a"}}`,
		`[{"jsonrpc":"2.0","id":1,"method":"tasks/get","params":{"id":"a"}}]`,
		`{"jsonrpc":"2.0","id":1,"method":"tasks/get","params":{"id":"a"}} {}`,
		`{"jsonrpc":"2.0","id":1,"method":"tasks/get","params":{"id":"a","x":` +
			strings.Repeat("[", 70) + strings.Repeat("]", 70) + `}}`,
		`{"jsonrpc":"2.0","id":-7,"method":"tasks/get","params":{"id":"a"}}`,
		`{"jsonrpc":"2.0","id":"req-1","method":"tasks/get","params":{"id":"a"}}`,
	}
	for _, s := range seeds {
		f.Add([]byte(s))
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<16 {
			return
		}
		req, err := ParseRequest(data)
		if err != nil {
			if !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("rejection of %q is not ErrInvalidRequest: %v", data, err)
			}
			return
		}
		if !bytes.Equal(req.Body, data) || !json.Valid(data) {
			t.Fatalf("accepted body %q differs from input %q or is not JSON", req.Body, data)
		}
		switch req.Method {
		case MethodTasksSend, MethodTasksSendSubscribe, MethodTasksGet, MethodTasksCancel:
		default:
			t.Fatalf("accepted unknown method %q", req.Method)
		}
		if req.Streaming != (req.Method == MethodTasksSendSubscribe) {
			t.Fatalf("streaming=%v for method %q", req.Streaming, req.Method)
		}
		if !ValidTaskID(req.TaskID) {
			t.Fatalf("accepted invalid task id %q", req.TaskID)
		}
		checkAgentReading(t, data, req)
		checkReparse(t, req)
	})
}

// TestTaskIDSpelledTwiceHasOneReading is one seed of FuzzParseRequest as a plain
// test: tools/qualification/mutate.py cannot credit a test that has subtests.
func TestTaskIDSpelledTwiceHasOneReading(t *testing.T) {
	data := []byte(`{"jsonrpc":"2.0","id":1,"method":"tasks/get","params":{"id":"a","ID":"b"}}`)
	req, err := ParseRequest(data)
	if errors.Is(err, ErrInvalidRequest) {
		return
	}
	if err != nil {
		t.Fatalf("rejection is not ErrInvalidRequest: %v", err)
	}
	checkAgentReading(t, data, req)
}

// checkAgentReading decodes data the way an agent written in Go or a lenient
// library does: keys match without regard to case and the last duplicate wins.
func checkAgentReading(t *testing.T, data []byte, req Request) {
	t.Helper()
	var plain struct {
		Method string
		Params struct{ ID string }
	}
	if err := json.Unmarshal(data, &plain); err != nil {
		t.Fatalf("agent cannot decode accepted request %q: %v", data, err)
	}
	if plain.Method != req.Method || plain.Params.ID != req.TaskID {
		t.Fatalf("agent reads task %q, gateway checked %q (methods %q, %q) in %q",
			plain.Params.ID, req.TaskID, plain.Method, req.Method, data)
	}
}

// checkReparse requires the forwarded body to mean the same when parsed again.
func checkReparse(t *testing.T, req Request) {
	t.Helper()
	id, err := CanonicalRPCID(req.ID)
	if err != nil {
		t.Fatalf("accepted rpc id %q has no canonical form: %v", req.ID, err)
	}
	again, err := ParseRequest(req.Body)
	if err != nil {
		t.Fatalf("accepted body %q is rejected when parsed again: %v", req.Body, err)
	}
	againID, err := CanonicalRPCID(again.ID)
	if err != nil || againID != id || again.Method != req.Method || again.TaskID != req.TaskID ||
		again.PayloadDigest != req.PayloadDigest {
		t.Fatalf("second parse of %q differs: id %q/%q, method %q/%q, task %q/%q, err %v",
			req.Body, id, againID, req.Method, again.Method, req.TaskID, again.TaskID, err)
	}
}

// FuzzTaskStreamChunking checks that the stream verdict does not depend on how
// the network split the bytes, and that a valid stream does not stay valid when
// an event follows its end.
func FuzzTaskStreamChunking(f *testing.F) {
	const (
		done    = `data: {"jsonrpc":"2.0","id":1,"result":{"id":"t","status":{"state":"completed"}}}`
		working = `data: {"jsonrpc":"2.0","id":1,"result":{"id":"t","status":{"state":"working"}}}`
		final   = `data: {"jsonrpc":"2.0","id":1,"result":{"id":"t","final":true}}`
		failed  = `data: {"jsonrpc":"2.0","id":1,"error":{"code":-32000,"message":"no"}}`
	)
	for _, s := range []string{
		done + "\n\n",
		working + "\n\n" + final + "\n\n",
		failed + "\n\n",
		working + "\n\n",
		done + "\n\n" + working + "\n\n",
		working + "\r\n\r\n" + done + "\r\n\r\n",
		working + "\r\r" + done + "\r\r",
		": keep-alive\n\n" + done + "\n: comment\n\n",
		"unknown: x\n" + done + "\n\n",
	} {
		f.Add([]byte(s), uint8(0))
		f.Add([]byte(s), uint8(6))
	}

	const after = "\n\n" + `data: {"jsonrpc":"2.0","id":1,"result":{"id":"t","status":{"state":"working"}}}` + "\n\n"

	f.Fuzz(func(t *testing.T, data []byte, step uint8) {
		if len(data) > 4096 {
			return
		}
		validate := func(r io.Reader) error { return ValidateTaskStream(r, 1<<20, 256, 5*time.Second) }
		whole := validate(bytes.NewReader(data))
		chunked := validate(&trickleReader{data: data, step: int(step) + 1})
		if (whole == nil) != (chunked == nil) {
			t.Fatalf("step %d changed the verdict on %q: %v vs %v", int(step)+1, data, whole, chunked)
		}
		for _, class := range []error{ErrStreamInvalid, ErrStreamBytesExceeded, ErrStreamEventsExceeded} {
			if errors.Is(whole, class) != errors.Is(chunked, class) {
				t.Fatalf("step %d changed the error class on %q: %v vs %v", int(step)+1, data, whole, chunked)
			}
		}
		if whole != nil {
			return
		}
		if !bytes.Contains(data, []byte("data:")) {
			t.Fatalf("accepted a stream with no data field: %q", data)
		}
		extended := append(append([]byte(nil), data...), after...)
		if validate(bytes.NewReader(extended)) == nil {
			t.Fatalf("stream stays valid with an event after its end: %q", extended)
		}
	})
}
