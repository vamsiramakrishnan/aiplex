package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/a2aprotocol"
	"github.com/vamsiramakrishnan/aiplex/pkg/agentplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

const a2aAgentText = "text only the agent wrote"

// newA2AMessageFixture serves one A2A connection, "conn", as "helper" at the
// access point "ap". The agent answers every call with the result, under the
// request's own id.
func newA2AMessageFixture(t *testing.T, result *string) *a2aTestFixture {
	t.Helper()
	fx := newA2ATestFixture(t, func(w http.ResponseWriter, r *http.Request) {
		var call struct{ ID json.RawMessage }
		body, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(body, &call); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(call.ID)+`,"result":`+*result+`}`)
	})
	owner := fx.asUser("owner", "", nil, nil)
	fx.putAgentConn("conn", cloudagents.ProviderA2A, fx.upstream.URL, &AgentConnectionACL{
		Owner: sharing.Owner{PrincipalID: owner}, Visibility: sharing.VisibilityTenant,
	})
	fx.putAP(AccessPoint{ID: "ap", CallerKinds: []string{CallerUser}, Agents: []AccessPointAgent{{Name: "helper", ConnectionRef: "conn"}}})
	return fx
}

func a2aTaskResult(taskID, contextID string) string {
	return `{"kind":"task","id":"` + taskID + `","contextId":"` + contextID + `","status":{"state":"completed"},` +
		`"artifacts":[{"artifactId":"a1","parts":[{"kind":"text","text":"` + a2aAgentText + `"}]}]}`
}

// a2aMessage is a message/send request; extra is put into the message.
func a2aMessage(extra string) string {
	return `{"jsonrpc":"2.0","id":"req-1","method":"message/send","params":{"message":{"role":"user","messageId":"m1",` +
		extra + `"parts":[{"kind":"text","text":"hi"}]}}}`
}

func a2aTaskCall(method, taskID string) string {
	return `{"jsonrpc":"2.0","id":"req-1","method":"` + method + `","params":{"id":"` + taskID + `"}}`
}

func (fx *a2aTestFixture) sendAs(user, body string) *httptest.ResponseRecorder {
	fx.t.Helper()
	fx.asUser(user, "", nil, nil, "a2a:agent:conn:*")
	return fx.do(http.MethodPost, "/ap/ap/a2a/helper", body)
}

func TestA2AMessageSendBindsTheAgentsTask(t *testing.T) {
	result := a2aTaskResult("t-new", "c-new")
	fx := newA2AMessageFixture(t, &result)

	rec := fx.sendAs("alice", a2aMessage(""))
	want := `{"jsonrpc":"2.0","id":"req-1","result":` + result + `}`
	if rec.Code != http.StatusOK || rec.Body.String() != want {
		t.Fatalf("alice sends: %d %s", rec.Code, rec.Body)
	}
	calls := fx.calls.Load()
	for name, tc := range map[string]struct{ body, code string }{
		"tasks/get":          {a2aTaskCall("tasks/get", "t-new"), "TASK_FORBIDDEN"},
		"tasks/cancel":       {a2aTaskCall("tasks/cancel", "t-new"), "TASK_FORBIDDEN"},
		"message to task":    {a2aMessage(`"taskId":"t-new",`), "TASK_FORBIDDEN"},
		"message in context": {a2aMessage(`"contextId":"c-new",`), "CONTEXT_FORBIDDEN"},
	} {
		rec := fx.sendAs("bob", tc.body)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), tc.code) {
			t.Errorf("bob %s: %d %s", name, rec.Code, rec.Body)
		}
	}
	if got := fx.calls.Load(); got != calls {
		t.Errorf("the agent saw %d of bob's calls", got-calls)
	}
	if rec := fx.sendAs("alice", a2aTaskCall("tasks/get", "t-new")); rec.Code != http.StatusOK {
		t.Errorf("alice gets her task: %d %s", rec.Code, rec.Body)
	}
}

func TestA2AMessageAnswerOfAnotherCallersTaskIsWithheld(t *testing.T) {
	result := a2aTaskResult("t-bob", "c-bob")
	fx := newA2AMessageFixture(t, &result)
	if rec := fx.sendAs("bob", a2aMessage("")); rec.Code != http.StatusOK {
		t.Fatalf("bob sends: %d %s", rec.Code, rec.Body)
	}
	for name, tc := range map[string]struct{ result, code string }{
		"task":    {a2aTaskResult("t-bob", "c-alice"), "TASK_FORBIDDEN"},
		"context": {a2aTaskResult("t-alice", "c-bob"), "CONTEXT_FORBIDDEN"},
		"message": {`{"kind":"message","role":"agent","messageId":"m2","taskId":"t-bob","parts":[{"kind":"text","text":"` + a2aAgentText + `"}]}`, "TASK_FORBIDDEN"},
	} {
		result = tc.result
		rec := fx.sendAs("alice", a2aMessage(""))
		body := rec.Body.String()
		if rec.Code != http.StatusForbidden || !strings.Contains(body, tc.code) {
			t.Errorf("%s: %d %s", name, rec.Code, body)
		}
		if strings.Contains(body, a2aAgentText) || strings.Contains(body, "-bob") {
			t.Errorf("%s: the answer leaked: %s", name, body)
		}
		if got := rec.Header().Get("X-Should-Retry"); got != "false" {
			t.Errorf("%s: X-Should-Retry = %q", name, got)
		}
	}
}

func TestA2AMessageSendUsesTheSendPath(t *testing.T) {
	result := a2aTaskResult("t-1", "c-1")
	fx := newA2AMessageFixture(t, &result)
	bodies := []string{a2aTaskCall("tasks/send", "t-1"), a2aMessage("")}
	for _, body := range bodies {
		if rec := fx.sendAs("alice", body); rec.Code != http.StatusOK {
			t.Fatalf("send: %d %s", rec.Code, rec.Body)
		}
	}
	fx.connected.Ledger.Flush()
	page, err := fx.ledger.List(context.Background(), "tenant-a", usageledger.Query{Filter: usageledger.Filter{Plane: usageledger.PlaneA2A}})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Records) != 2 {
		t.Fatalf("a2aplex records = %d, want 2", len(page.Records))
	}
	fields := func(r usageledger.Record) [9]string {
		return [9]string{r.TenantID, r.PrincipalID, r.ActorID, r.CallerKind, r.AccessPointID, r.ResourceID, r.Provider, r.Operation, r.Source}
	}
	if a, b := fields(page.Records[0]), fields(page.Records[1]); a != b || a[7] != "send" {
		t.Errorf("ledger records differ: %q and %q", a, b)
	}

	calls := fx.calls.Load()
	refused := func(name, scope, code string) {
		t.Helper()
		for _, body := range bodies {
			fx.asUser("alice", "", nil, nil, scope)
			rec := fx.do(http.MethodPost, "/ap/ap/a2a/helper", body)
			if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"`+code+`"`) {
				t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
			}
		}
	}
	refused("no send scope", "a2a:agent:conn:get", "FORBIDDEN")
	rec, err := fx.store.Get(context.Background(), "tenant-a", "agent-connection", "conn")
	if err != nil {
		t.Fatal(err)
	}
	admin := sharing.Caller{TenantID: "tenant-a", PrincipalID: "admin-1", CallerKind: CallerUser, IsAdmin: true}
	if _, err := fx.connected.trustService().Quarantine(context.Background(), admin, usageledger.PlaneA2A, "conn", agentConnectionDigest(rec.Spec), "security review"); err != nil {
		t.Fatal(err)
	}
	// A quarantined connection is already refused by the share check.
	refused("quarantine", "a2a:agent:conn:*", "SHARE_ACCESS_DENIED")
	if got := fx.calls.Load(); got != calls {
		t.Errorf("the agent saw %d refused calls", got-calls)
	}
}

func TestA2AMessageWithoutReadableResultIsRefused(t *testing.T) {
	var result string
	fx := newA2AMessageFixture(t, &result)
	for name, answer := range map[string]string{
		"no kind":      `{"jsonrpc":"2.0","id":"req-1","result":{"id":"t-1","note":"` + a2aAgentText + `"}}`,
		"ID spelling":  `{"jsonrpc":"2.0","id":"req-1","result":{"kind":"message","ID":"t-1","note":"` + a2aAgentText + `"}}`,
		"other rpc id": `{"jsonrpc":"2.0","id":"req-2","result":{"kind":"message","note":"` + a2aAgentText + `"}}`,
	} {
		fx.upstreamFn = func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, answer)
		}
		rec := fx.sendAs("alice", a2aMessage(""))
		body := rec.Body.String()
		if rec.Code != http.StatusBadGateway || !strings.Contains(body, "A2A_INVALID_RESPONSE") || strings.Contains(body, a2aAgentText) {
			t.Errorf("%s: %d %s", name, rec.Code, body)
		}
		if got := rec.Header().Get("X-Should-Retry"); got != "false" {
			t.Errorf("%s: X-Should-Retry = %q", name, got)
		}
	}
	agentError := `{"jsonrpc":"2.0","id":"req-1","error":{"code":-32603,"message":"agent failed"}}`
	fx.upstreamFn = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, agentError)
	}
	if rec := fx.sendAs("alice", a2aMessage("")); rec.Code != http.StatusOK || rec.Body.String() != agentError {
		t.Errorf("an agent's error: %d %s", rec.Code, rec.Body)
	}
}

func TestA2AMessageVersionHeader(t *testing.T) {
	result := a2aTaskResult("t-1", "c-1")
	fx := newA2AMessageFixture(t, &result)
	send := func(body, header, query string) *httptest.ResponseRecorder {
		fx.asUser("alice", "", nil, nil, "a2a:agent:conn:*")
		req := httptest.NewRequest(http.MethodPost, "/ap/ap/a2a/helper"+query, strings.NewReader(body))
		if header != "" {
			req.Header.Set("A2A-Version", header)
		}
		rec := httptest.NewRecorder()
		fx.router.ServeHTTP(rec, req)
		return rec
	}
	for _, tc := range []struct{ header, query string }{{"1.0", ""}, {"", "?A2A-Version=1.0"}, {"0.3.x", ""}, {"0.30", ""}} {
		rec := send(a2aMessage(""), tc.header, tc.query)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "A2A_VERSION_NOT_SUPPORTED") {
			t.Errorf("version %q%q: %d %s", tc.header, tc.query, rec.Code, rec.Body)
		}
	}
	if got := fx.calls.Load(); got != 0 {
		t.Fatalf("the agent saw %d refused calls", got)
	}
	for _, header := range []string{"", "0.3", "0.3.0"} {
		if rec := send(a2aMessage(""), header, ""); rec.Code != http.StatusOK {
			t.Errorf("version %q: %d %s", header, rec.Code, rec.Body)
		}
	}
	if rec := send(a2aTaskCall("tasks/send", "t-1"), "1.0", ""); rec.Code != http.StatusOK {
		t.Errorf("tasks/send with 1.0: %d %s", rec.Code, rec.Body)
	}
}

func TestA2AMessageNotOnNativeInvoke(t *testing.T) {
	result := a2aTaskResult("t-1", "c-1")
	fx := newA2AMessageFixture(t, &result)
	fx.asUser("alice", "", nil, nil, "a2a:agent:conn:*")
	rec := fx.do(http.MethodPost, "/api/v1/a2a/connections/conn/invoke", nativeInvocation("send", a2aMessage("")))
	if rec.Code != http.StatusBadRequest || fx.calls.Load() != 0 {
		t.Errorf("native invoke: %d calls=%d %s", rec.Code, fx.calls.Load(), rec.Body)
	}
}

// a2aStream answers every call with an event stream of the results, under the
// request id of a2aStreamMessage.
func a2aStream(fx *a2aTestFixture, results ...string) string {
	var stream strings.Builder
	for _, result := range results {
		stream.WriteString(`data: {"jsonrpc":"2.0","id":"req-1","result":` + result + "}\n\n")
	}
	body := stream.String()
	fx.upstreamFn = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, body)
	}
	return body
}

func a2aStreamMessage() string {
	return strings.Replace(a2aMessage(""), "message/send", "message/stream", 1)
}

func a2aWorking(taskID, contextID string) string {
	return `{"kind":"task","id":"` + taskID + `","contextId":"` + contextID + `","status":{"state":"working"}}`
}

func a2aFinalStatus(taskID, contextID string) string {
	return `{"kind":"status-update","taskId":"` + taskID + `","contextId":"` + contextID + `","final":true,` +
		`"status":{"state":"completed","message":{"kind":"message","role":"agent","messageId":"m2",` +
		`"parts":[{"kind":"text","text":"` + a2aAgentText + `"}]}}}`
}

func TestA2AMessageStreamBindsBeforeAnswer(t *testing.T) {
	var unused string
	fx := newA2AMessageFixture(t, &unused)
	want := a2aStream(fx, a2aWorking("t-s", "c-s"), a2aFinalStatus("t-s", "c-s"))

	rec := fx.sendAs("alice", a2aStreamMessage())
	if rec.Code != http.StatusOK || rec.Body.String() != want {
		t.Fatalf("alice streams: %d %s", rec.Code, rec.Body)
	}
	calls := fx.calls.Load()
	for name, tc := range map[string]struct{ body, code string }{
		"tasks/get":          {a2aTaskCall("tasks/get", "t-s"), "TASK_FORBIDDEN"},
		"message in context": {a2aMessage(`"contextId":"c-s",`), "CONTEXT_FORBIDDEN"},
	} {
		rec := fx.sendAs("bob", tc.body)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), tc.code) {
			t.Errorf("bob %s: %d %s", name, rec.Code, rec.Body)
		}
	}
	if got := fx.calls.Load(); got != calls {
		t.Errorf("the agent saw %d of bob's calls", got-calls)
	}
}

func TestA2AMessageStreamOfAnotherCallersTaskIsWithheld(t *testing.T) {
	var unused string
	fx := newA2AMessageFixture(t, &unused)
	a2aStream(fx, a2aFinalStatus("t-bob", "c-bob"))
	if rec := fx.sendAs("bob", a2aStreamMessage()); rec.Code != http.StatusOK {
		t.Fatalf("bob streams: %d %s", rec.Code, rec.Body)
	}
	for name, tc := range map[string]struct{ last, code string }{
		"task":    {a2aFinalStatus("t-bob", "c-alice"), "TASK_FORBIDDEN"},
		"context": {a2aFinalStatus("t-alice", "c-bob"), "CONTEXT_FORBIDDEN"},
	} {
		a2aStream(fx, a2aWorking("t-alice", "c-alice"), tc.last)
		rec := fx.sendAs("alice", a2aStreamMessage())
		body := rec.Body.String()
		if rec.Code != http.StatusForbidden || !strings.Contains(body, tc.code) {
			t.Errorf("%s: %d %s", name, rec.Code, body)
		}
		if strings.Contains(body, a2aAgentText) || strings.Contains(body, "-bob") {
			t.Errorf("%s: the stream leaked: %s", name, body)
		}
		if got := rec.Header().Get("X-Should-Retry"); got != "false" {
			t.Errorf("%s: X-Should-Retry = %q", name, got)
		}
	}
}

func TestA2AMessageStreamWithoutKindIsRefused(t *testing.T) {
	var unused string
	fx := newA2AMessageFixture(t, &unused)
	for name, result := range map[string]string{
		"no kind":      `{"id":"t-1","final":true,"status":{"state":"completed"},"note":"` + a2aAgentText + `"}`,
		"unknown kind": `{"kind":"` + a2aAgentText + `","final":true}`,
	} {
		a2aStream(fx, result)
		rec := fx.sendAs("alice", a2aStreamMessage())
		body := rec.Body.String()
		if rec.Code != http.StatusBadGateway || !strings.Contains(body, "A2A_STREAM_INVALID") || strings.Contains(body, a2aAgentText) {
			t.Errorf("%s: %d %s", name, rec.Code, body)
		}
		if got := rec.Header().Get("X-Should-Retry"); got != "false" {
			t.Errorf("%s: X-Should-Retry = %q", name, got)
		}
	}
}

// newA2ASharedMessageEnv has the model-backed shared agent "go-reviewer",
// visible to the tenant, at the access point "agent-ap".
func newA2ASharedMessageEnv(t *testing.T) *sharingTrustEnv {
	t.Helper()
	env := newSharingTrustEnv(t)
	env.putAccessPoint(AccessPoint{
		ID:          "agent-ap",
		CallerKinds: []string{CallerUser},
		Models:      []AccessPointModel{{Name: "mock-gpt", SurfaceRef: "openai-surf", NativeModel: "mock-gpt"}},
	})
	env.asSharedCaller("alice")
	w := env.do(http.MethodPost, "/ap/agent-ap/agents/shared", `{"id":"go-reviewer","version":"v1","visibility":"tenant",`+
		`"spec":{"name":"Go Reviewer","instructions":"Review patches concisely.","model":"mock-gpt"}}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create shared agent: %d %s", w.Code, w.Body)
	}
	return env
}

func (e *sharingTrustEnv) asSharedCaller(subject string) {
	e.asUser(subject, nil, []string{"eng"}, "llm:surface:openai-surf:*", "llm:model:mock-gpt")
}

// a2aSharedMessage is a request with the method; extra is put into the message.
func a2aSharedMessage(method, extra, parts string) string {
	return `{"jsonrpc":"2.0","id":"req-1","method":"` + method + `","params":{"message":{"role":"user","messageId":"m1",` +
		extra + `"parts":` + parts + `}}}`
}

const a2aReviewParts = `[{"kind":"text","text":"Review"},{"kind":"text","text":"handler.go"}]`

type a2aSharedAnswer struct {
	ID     string `json:"id"`
	Result struct {
		Kind      string  `json:"kind"`
		Role      string  `json:"role"`
		MessageID string  `json:"messageId"`
		ContextID *string `json:"contextId"`
		ID        *string `json:"id"`
		TaskID    *string `json:"taskId"`
		Parts     []struct {
			Kind string `json:"kind"`
			Text string `json:"text"`
		} `json:"parts"`
	} `json:"result"`
}

func TestA2AMessageSendToSharedAgent(t *testing.T) {
	env := newA2ASharedMessageEnv(t)
	native := env.do(http.MethodPost, "/ap/agent-ap/agents/go-reviewer/invoke", `{"input":"Review\nhandler.go"}`)
	var invoked SharedAgentInvokeResponse
	if err := json.Unmarshal(native.Body.Bytes(), &invoked); err != nil || invoked.Output == "" {
		t.Fatalf("native invoke: %d %s", native.Code, native.Body)
	}

	w := env.do(http.MethodPost, "/ap/agent-ap/a2a/go-reviewer", a2aSharedMessage("message/send", "", a2aReviewParts))
	var got a2aSharedAnswer
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
		t.Fatalf("message/send: %d %s", w.Code, w.Body)
	}
	res := got.Result
	if got.ID != "req-1" || res.Kind != "message" || res.Role != "agent" || len(res.MessageID) != len("msg-")+32 {
		t.Errorf("answer: %s", w.Body)
	}
	if res.ID != nil || res.TaskID != nil || res.ContextID != nil {
		t.Errorf("an ID was made up: %s", w.Body)
	}
	if len(res.Parts) != 1 || res.Parts[0].Kind != "text" || res.Parts[0].Text != invoked.Output {
		t.Errorf("text = %+v, want %q", res.Parts, invoked.Output)
	}

	env.h.flushLedger()
	page, err := env.ledger.List(context.Background(), "tenant-a", usageledger.Query{})
	if err != nil {
		t.Fatal(err)
	}
	parents := map[string]bool{}
	for _, record := range page.Records {
		if record.Plane == usageledger.PlaneA2A {
			parents[record.RequestID] = true
		}
	}
	children := 0
	for _, record := range page.Records {
		if record.Plane == usageledger.PlaneLLM && parents[record.ParentRequestID] {
			children++
		}
	}
	if len(parents) != 2 || children != 2 { // the native invoke and the message
		t.Errorf("a2aplex records = %d, llmplex children = %d", len(parents), children)
	}
}

func TestA2AMessageStreamToSharedAgent(t *testing.T) {
	env := newA2ASharedMessageEnv(t)
	w := env.do(http.MethodPost, "/ap/agent-ap/a2a/go-reviewer", a2aSharedMessage("message/stream", `"contextId":"c1",`, a2aReviewParts))
	if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("message/stream: %d %s", w.Code, w.Body)
	}
	opts := a2aprotocol.StreamOptions{MaxBytes: 1 << 20, MaxEvents: 10, MaxDuration: time.Minute, Messages: true}
	if err := a2aprotocol.ValidateTaskStreamContext(context.Background(), strings.NewReader(w.Body.String()), opts); err != nil {
		t.Fatalf("stream: %v: %s", err, w.Body)
	}
	if !strings.Contains(w.Body.String(), `"kind":"message"`) || !strings.Contains(w.Body.String(), `"contextId":"c1"`) {
		t.Errorf("stream event: %s", w.Body)
	}
}

func TestA2AMessageSharedAgentRefusesFilePartsAndTaskID(t *testing.T) {
	env := newA2ASharedMessageEnv(t)
	before := len(env.mockLLM.Requests())
	for name, body := range map[string]string{
		"file part":          a2aSharedMessage("message/send", "", `[{"kind":"text","text":"hi"},{"kind":"file","file":{"uri":"https://example.com/a"}}]`),
		"data part":          a2aSharedMessage("message/stream", "", `[{"kind":"data","data":{}}]`),
		"file beside text":   a2aSharedMessage("message/send", "", `[{"kind":"text","text":"hi","file":{}}]`),
		"text not a string":  a2aSharedMessage("message/send", "", `[{"kind":"text","text":null}]`),
		"part without kind":  a2aSharedMessage("message/send", "", `[{"text":"hi"}]`),
		"with a task to use": a2aSharedMessage("message/send", `"taskId":"t1",`, a2aReviewParts),
	} {
		w := env.do(http.MethodPost, "/ap/agent-ap/a2a/go-reviewer", body)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"INVALID_A2A_REQUEST"`) {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if got := len(env.mockLLM.Requests()); got != before {
		t.Errorf("the model saw %d refused messages", got-before)
	}
}

func TestA2AMessageSharedAgentContextIsOwned(t *testing.T) {
	env := newA2ASharedMessageEnv(t)
	body := a2aSharedMessage("message/send", `"contextId":"c1",`, a2aReviewParts)
	w := env.do(http.MethodPost, "/ap/agent-ap/a2a/go-reviewer", body)
	var got a2aSharedAnswer
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK || got.Result.ContextID == nil || *got.Result.ContextID != "c1" {
		t.Fatalf("alice: %d %s", w.Code, w.Body)
	}

	env.asSharedCaller("bob")
	before := len(env.mockLLM.Requests())
	w = env.do(http.MethodPost, "/ap/agent-ap/a2a/go-reviewer", body)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"CONTEXT_FORBIDDEN"`) {
		t.Errorf("bob: %d %s", w.Code, w.Body)
	}
	if got := len(env.mockLLM.Requests()); got != before {
		t.Errorf("the model was called for bob")
	}
}

// newA2ACardFixture serves the access point "ap" with two agents alice sees
// ("alpha", "beta"), one an agent rule hides, one quarantined, one private to
// bob, and a shared agent without a description.
func newA2ACardFixture(t *testing.T) *a2aTestFixture {
	t.Helper()
	fx := newA2ATestFixture(t, nil)
	ctx := context.Background()
	bob := fx.asUser("bob", "", nil, nil)
	put := func(id string, visibility sharing.Visibility) string {
		return fx.putAgentConn(id, cloudagents.ProviderA2A, fx.upstream.URL, &AgentConnectionACL{
			Owner: sharing.Owner{PrincipalID: bob}, Visibility: visibility,
		})
	}
	put("conn-alpha", sharing.VisibilityTenant)
	put("conn-beta", sharing.VisibilityTenant)
	put("conn-ruled", sharing.VisibilityTenant)
	put("conn-private", sharing.VisibilityPrivate)
	digest := put("conn-quarantined", sharing.VisibilityTenant)
	admin := sharing.Caller{TenantID: "tenant-a", PrincipalID: "admin-1", CallerKind: CallerUser, IsAdmin: true}
	if _, err := fx.connected.trustService().Quarantine(ctx, admin, usageledger.PlaneA2A, "conn-quarantined", digest, "security review"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := fx.connected.agentPlexService().Create(ctx, sharing.Caller{TenantID: "tenant-a", PrincipalID: bob, CallerKind: CallerUser}, agentplex.CreateInput{
		ID:         "shared-helper",
		Visibility: sharing.VisibilityTenant,
		Version:    "v1",
		Spec:       agentplex.AgentSpec{Name: "Shared Helper", Instructions: "Help carefully", Model: "mock-gpt"},
	}); err != nil {
		t.Fatal(err)
	}
	fx.putAP(AccessPoint{
		ID:          "ap",
		CallerKinds: []string{CallerUser},
		Agents: []AccessPointAgent{
			{Name: "alpha", ConnectionRef: "conn-alpha"},
			{Name: "beta", ConnectionRef: "conn-beta"},
			{Name: "ruled", ConnectionRef: "conn-ruled"},
			{Name: "private", ConnectionRef: "conn-private"},
			{Name: "quarantined", ConnectionRef: "conn-quarantined"},
		},
		AgentRules: []toolpolicy.Rule{{ID: "hide-ruled", When: `tool.name == "ruled"`, Effect: toolpolicy.Deny}},
	})
	fx.asUser("alice", "", nil, nil)
	return fx
}

func a2aCardPath(agent string) string {
	return "/ap/ap/a2a/" + agent + "/.well-known/agent-card.json"
}

func TestA2AAgentCardV03(t *testing.T) {
	fx := newA2ACardFixture(t)

	type skill struct {
		ID          string   `json:"id"`
		Name        string   `json:"name"`
		Description string   `json:"description"`
		Tags        []string `json:"tags"`
	}
	type card struct {
		ProtocolVersion    string          `json:"protocolVersion"`
		Name               string          `json:"name"`
		Description        string          `json:"description"`
		URL                string          `json:"url"`
		PreferredTransport string          `json:"preferredTransport"`
		Version            string          `json:"version"`
		Capabilities       map[string]bool `json:"capabilities"`
		DefaultInputModes  []string        `json:"defaultInputModes"`
		DefaultOutputModes []string        `json:"defaultOutputModes"`
		Skills             []skill         `json:"skills"`
	}
	get := func(agent string) card {
		t.Helper()
		rec := fx.do(http.MethodGet, a2aCardPath(agent), "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET card of %s = %d (%s)", agent, rec.Code, rec.Body.String())
		}
		for _, forbidden := range []string{fx.upstream.URL, "a2a-cred", "identity_ref", "super-secret", "conn-"} {
			if strings.Contains(rec.Body.String(), forbidden) {
				t.Fatalf("card of %s holds %q: %s", agent, forbidden, rec.Body.String())
			}
		}
		var got card
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		return got
	}

	want := card{
		ProtocolVersion:    "0.3.0",
		Name:               "beta",
		Description:        "Managed a2a agent endpoint",
		URL:                "https://gateway.example/ap/ap/a2a/beta",
		PreferredTransport: "JSONRPC",
		Version:            "1.0.0",
		Capabilities:       map[string]bool{"streaming": true, "pushNotifications": false},
		DefaultInputModes:  []string{"text/plain"},
		DefaultOutputModes: []string{"text/plain"},
		Skills: []skill{{
			ID: "beta", Name: "beta", Description: "Managed a2a agent endpoint",
			Tags: []string{"kind:connection", "provider:a2a"},
		}},
	}
	if got := get("beta"); !reflect.DeepEqual(got, want) {
		t.Fatalf("card = %+v, want %+v", got, want)
	}

	shared := get("shared-helper")
	if shared.Name != "Shared Helper" || shared.Description != "AIPlex agent shared-helper" ||
		shared.URL != "https://gateway.example/ap/ap/a2a/shared-helper" ||
		len(shared.Skills) != 1 || shared.Skills[0].Description != shared.Description {
		t.Fatalf("shared card = %+v", shared)
	}

	// A hidden agent and a missing one get the same answer.
	refusal := func(agent string) map[string]any {
		t.Helper()
		rec := fx.do(http.MethodGet, a2aCardPath(agent), "")
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET card of %s = %d, want 404 (%s)", agent, rec.Code, rec.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if inner, ok := body["error"].(map[string]any); ok {
			delete(inner, "request_id")
		}
		delete(body, "request_id")
		return body
	}
	unknown := refusal("nobody")
	for _, agent := range []string{"ruled", "private", "quarantined"} {
		if got := refusal(agent); !reflect.DeepEqual(got, unknown) {
			t.Fatalf("refusal for %s = %v, for an unknown agent %v", agent, got, unknown)
		}
	}

	fx.unauthenticated()
	if rec := fx.do(http.MethodGet, a2aCardPath("beta"), ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET card = %d, want 401", rec.Code)
	}
}

func TestA2AAgentCardOldPathUnchanged(t *testing.T) {
	fx := newA2ACardFixture(t)
	connection := []string{"kind:connection", "provider:a2a"}
	listing, err := a2aprotocol.BuildAccessPointCardWith("https://gateway.example", "ap", []a2aprotocol.AgentSkill{
		{ID: "alpha", Name: "alpha", Description: "Managed a2a agent endpoint", Tags: connection},
		{ID: "beta", Name: "beta", Description: "Managed a2a agent endpoint", Tags: connection},
		{ID: "shared-helper", Name: "Shared Helper", Tags: []string{"kind:shared"}},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	var want bytes.Buffer
	if err := json.NewEncoder(&want).Encode(listing); err != nil {
		t.Fatal(err)
	}
	rec := fx.do(http.MethodGet, "/ap/ap/.well-known/agent.json", "")
	if rec.Code != http.StatusOK || rec.Body.String() != want.String() {
		t.Fatalf("GET agent.json = %d %s, want %s", rec.Code, rec.Body.String(), want.String())
	}
}
