package toolexec

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

const taskHandleResult = `{"jsonrpc":"2.0","id":7,"result":{"task":{"taskId":"secret-task-id","status":"working"}}}`

func serveTaskAnswer(t *testing.T, contentType, body string, mode string, change func(*Options)) (*httptest.ResponseRecorder, *recordingLease) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)
	lease := &recordingLease{}
	options := toolOptions(server, lease)
	if change != nil {
		change(&options)
	}
	connection := toolConnection(server)
	connection.Mode = mode
	gateway, err := NewGateway(connection, options)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	gateway.ServeHTTP(w, toolRequest(toolBody))
	return w, lease
}

func TestTaskHandleIsNotSettled(t *testing.T) {
	for _, test := range []struct {
		name, contentType, body string
		mode                    string
	}{
		{"JSON", "application/json", taskHandleResult, StatelessJSON},
		{"SSE", "text/event-stream", "data: " + taskHandleResult + "\n\n", StatelessStreamableHTTP},
	} {
		t.Run(test.name, func(t *testing.T) {
			// A quota lease answers the Finish with an error once it has recorded
			// the attempt as unknown; the answer must not change.
			w, lease := serveTaskAnswer(t, test.contentType, test.body, test.mode, func(o *Options) {
				prepare := o.Prepare
				o.Prepare = func(ctx context.Context, in Invocation) (execution.Lease, error) {
					l, err := prepare(ctx, in)
					l.(*recordingLease).finishErr = execution.ErrRunClosed
					return l, err
				}
			})
			if w.Code != http.StatusBadGateway || w.Header().Get("X-Aiplex-Error-Code") != "UPSTREAM_TASK_UNSUPPORTED" {
				t.Fatalf("status=%d headers=%v body=%s", w.Code, w.Header(), w.Body.String())
			}
			if strings.Contains(w.Body.String(), "secret-task-id") {
				t.Fatal("task handle delivered", w.Body.String())
			}
			if len(lease.observations) != 0 || len(lease.results) != 1 || lease.aborts != 0 {
				t.Fatalf("lifecycle mismatch %+v", lease)
			}
			result := lease.results[0]
			if result.Terminal || result.ResponseComplete || result.EndedByUpstream() {
				t.Fatalf("task settled as ended: %+v", result)
			}
		})
	}
}

func TestTaskHandleWithoutLease(t *testing.T) {
	w, _ := serveTaskAnswer(t, "application/json", taskHandleResult, StatelessJSON, func(o *Options) { o.Prepare = nil })
	if w.Code != http.StatusBadGateway || strings.Contains(w.Body.String(), "secret-task-id") {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestResultMentioningTaskIsNormal(t *testing.T) {
	for name, body := range map[string]string{
		"with content":            `{"jsonrpc":"2.0","id":7,"result":{"content":[],"task":{"taskId":"t","status":"working"}}}`,
		"with structured content": `{"jsonrpc":"2.0","id":7,"result":{"structuredContent":{},"task":{"taskId":"t","status":"working"}}}`,
		"no task id":              `{"jsonrpc":"2.0","id":7,"result":{"task":{"status":"working"}}}`,
		"task is text":            `{"jsonrpc":"2.0","id":7,"result":{"task":"t"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			w, lease := serveTaskAnswer(t, "application/json", body, StatelessJSON, nil)
			if w.Code != http.StatusOK || w.Body.String() != body {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
			if len(lease.results) != 1 || !lease.results[0].Terminal || !lease.results[0].ResponseComplete {
				t.Fatalf("not settled %+v", lease.results)
			}
		})
	}
}
