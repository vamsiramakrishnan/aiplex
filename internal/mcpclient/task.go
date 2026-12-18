package mcpclient

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/mcpcode"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// Task sends a single task RPC. The gateway performs discovery for new work.
// Receipt lookup and replay must still work when a connector is unavailable.
func Task(ctx context.Context, base, ap, token string, req mcpcode.TaskRequest) (mcpcode.TaskReceipt, error) {
	var receipt mcpcode.TaskReceipt
	method := "aiplex/tasks/run"
	switch {
	case req.Key == "" && req.Task != nil:
		method = "aiplex/tasks/plan"
	case !mcpcode.ValidTaskKey(req.Key):
		return receipt, errors.New("invalid task key")
	case req.Task == nil:
		method = "aiplex/tasks/get"
	}
	v := newView(base, ap, token)
	raw, err := v.rpc(ctx, method, req, "", 512<<10)
	if err != nil {
		return receipt, err
	}
	// JSON struct decoding is case insensitive. Do not let a second spelling
	// of a decision field change the exit status of a reviewed CI check.
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || json.Unmarshal(raw, &receipt) != nil || !digest.MatchString(receipt.Contract) {
		return mcpcode.TaskReceipt{}, errReply
	}
	for k := range fields {
		for _, control := range []string{"state", "id", "contract"} {
			if k != control && strings.EqualFold(k, control) {
				return mcpcode.TaskReceipt{}, errReply
			}
		}
	}
	if req.Task != nil && req.Task.Contract != "" && receipt.Contract != req.Task.Contract {
		return mcpcode.TaskReceipt{}, errReply
	}
	if req.Key == "" {
		if receipt.State != "planned" {
			return mcpcode.TaskReceipt{}, errReply
		}
	} else if receipt.ID == "" || !validTaskState(receipt.State) {
		return mcpcode.TaskReceipt{}, errReply
	}
	return receipt, nil
}

func validTaskState(state string) bool {
	switch state {
	case "passed", "running", "failed", "incomplete":
		return true
	}
	return false
}

// Preserve CLI exit codes without printing response bodies or tool data.
func taskRefusal(status int, code string) error {
	message := "MCPlex refused the task (" + code + ")"
	switch code {
	case "TASK_CONTRACT_CHANGED":
		message = "task contract changed. Review the expressions, tool schemas and limits before updating the pin"
	case "TASK_KEY_CONFLICT":
		message = "this key already identifies a different task. Use --get to inspect that receipt"
	case "TASK_NOT_FOUND":
		message = "no task receipt for this key, caller and access point"
	case "QUOTA_UNAVAILABLE":
		message = "tasks require QuotaPlex and matching meters. For local tests, start aiplex dev --quota-tariff"
	case "INVALID_PARAMS", "METHOD_NOT_FOUND":
		message = "check the task expressions, read tools and limits, and confirm the gateway supports MCP tasks"
	}
	return &aiplex.Error{StatusCode: status, Code: code, Message: message}
}
