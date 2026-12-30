package toolexec

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

// isTaskHandle reports that the answer to a tools/call is a task handle
// (CreateTaskResult, MCP 2025-11-25) and not the result of the tool: the work
// continues at the server. A result that carries content or structuredContent is
// a tool result, whatever else it says. An answer that cannot be decoded is not
// called a handle; the normal path handles it.
func isTaskHandle(media string, body []byte, id json.RawMessage) bool {
	if media == "text/event-stream" {
		terminal, err := StreamResponse(body, id)
		if err != nil {
			return false
		}
		body = terminal
	}
	var envelope, result, task map[string]json.RawMessage
	if json.Unmarshal(body, &envelope) != nil || json.Unmarshal(envelope["result"], &result) != nil {
		return false
	}
	if _, ok := result["content"]; ok {
		return false
	}
	if _, ok := result["structuredContent"]; ok {
		return false
	}
	if json.Unmarshal(result["task"], &task) != nil {
		return false
	}
	var taskID, status string
	if json.Unmarshal(task["taskId"], &taskID) != nil || json.Unmarshal(task["status"], &status) != nil {
		return false
	}
	return taskID != "" && status != ""
}

// refuseTaskHandle answers a tools/call for which the upstream started a task.
// AIPlex cannot follow tasks, so the handle is not delivered and the attempt is
// recorded as unknown: no completion, no usage, and not ended by the upstream,
// so its hold and its place in the concurrency limits stay.
func (g *Gateway) refuseTaskHandle(w http.ResponseWriter, r *http.Request, run *execution.Run, statusCode int) {
	g.observeResult(r.Context(), execution.Result{StatusCode: statusCode, ResponseComplete: true, Err: errors.New("upstream started a task")})
	// A quota lease returns an error once it has recorded the attempt as
	// unknown. That is the intended outcome and does not change the answer,
	// so it is logged at debug level only.
	if err := run.Finish(execution.Result{StatusCode: statusCode, Err: errors.New("the upstream started a task; final usage is unknown")}); err != nil {
		slog.Debug("tool task handle attempt left unknown", "error", err)
	}
	writeToolDispatchOutcomeError(w, http.StatusBadGateway, "UPSTREAM_TASK_UNSUPPORTED", "the tool server started a task, which this gateway cannot follow", "responded")
}
