package api

import (
	"context"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/mcpcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
)

var (
	errTaskBudgetExhausted = errors.New("QUOTA_BUDGET_EXHAUSTED: a budget cannot cover this task call")
	errTaskRead            = errors.New("managed task read did not return a complete, verified result")
)

// One per synchronous child. This context never comes from a header or program.
type mcpTaskDispatchKey struct{}
type mcpTaskDispatch struct {
	tenant, requestID, attemptID string
	connection, operation        string
	draws                        []quotaplex.BudgetDraw
	before                       func(context.Context, string, string) error
}

func mcpTaskDispatchFrom(ctx context.Context) *mcpTaskDispatch {
	task, _ := ctx.Value(mcpTaskDispatchKey{}).(*mcpTaskDispatch)
	return task
}

func (d *mcpTaskDispatch) record(ctx context.Context, demand quotaplex.Demand) error {
	if demand.Context.TenantID != d.tenant || demand.Context.RequestID != d.requestID ||
		demand.Target.Plane != "mcplex" || demand.Target.ResourceID != d.connection ||
		demand.Target.Operation != d.operation || demand.AttemptID == "" || d.attemptID != "" {
		return quotaStatus(http.StatusConflict, "TASK_CALL_CHANGED", "task call no longer matches its admission")
	}
	d.attemptID = demand.AttemptID
	if err := d.before(ctx, d.requestID, d.attemptID); err != nil {
		return quotaStatus(http.StatusServiceUnavailable, "TASK_RECORD_UNAVAILABLE", "task call could not be recorded")
	}
	return nil
}

// taskInvoke uses the same access point rules, fresh read annotations, quota
// binding and per-call usage capture as an individual code-mode invocation.
func (h *ConnectedHandler) taskInvoke(r *http.Request, tenant string, call *accessPointCall, ap AccessPoint, draws []quotaplex.BudgetDraw, before func(context.Context, string, string) error) mcpcode.Invoke {
	return func(ctx context.Context, name string, args map[string]any) (any, error) {
		connection, tool, ok := strings.Cut(name, toolNamespaceSeparator)
		if !ok || connection == memoryMCPNamespace || h.Quota == nil || len(draws) == 0 || before == nil ||
			call == nil || call.admission == nil || call.admission.tenant != tenant || call.ID != ap.ID ||
			call.codeMode == nil || call.codeMode.ambiguous || call.codeMode.revisions[connection] == "" {
			return nil, errTaskRead
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		pinned := *call
		pinned.codeMode = &mcpCodeMode{scope: call.codeMode.scope, expected: call.codeMode.revisions[connection]}
		params, err := json.Marshal(map[string]any{"name": name, "arguments": args})
		if err != nil {
			return nil, errTaskRead
		}
		childCtx, requestID := newChildRequestContext(ctx, GetRequestID(r.Context()))
		task := &mcpTaskDispatch{
			tenant: tenant, requestID: requestID, connection: connection, operation: "tools/call:" + tool,
			draws: draws, before: before,
		}
		child := r.Clone(context.WithValue(childCtx, mcpTaskDispatchKey{}, task))
		// The parent key identifies a run. Each step needs a fresh attempt
		// and the payer selected by the operator's binding.
		child.Header.Del("Idempotency-Key")
		child.Header.Del("X-Aiplex-Operation-Id")
		child.Header.Del("X-Aiplex-Funding-Account")
		id, _ := json.Marshal(requestID)
		out := &bufferedResponse{header: http.Header{}}
		h.mcpToolsCall(out, child, tenant, &pinned, ap, "", id, params)
		if out.header.Get(errorcode.Header) == "QUOTA_BUDGET_EXHAUSTED" {
			return nil, errTaskBudgetExhausted
		}
		if out.status != http.StatusOK || out.header.Get(errorcode.Header) != "" ||
			task.attemptID == "" || out.header.Get("X-Aiplex-Attempt-ID") != task.attemptID {
			return nil, errTaskRead
		}
		return taskReadResult(out.body.Bytes(), out.header.Get("Content-Type"), id)
	}
}

// Keep numeric identifiers intact for CEL. Neither an RPC error nor a tool
// failure, partial result or request for further input is usable evidence.
func taskReadResult(data []byte, contentType string, id json.RawMessage) (json.RawMessage, error) {
	if len(data) > 256<<10 {
		return nil, errTaskRead
	}
	media, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return nil, errTaskRead
	}
	switch media {
	case "text/event-stream":
		data, err = toolexec.StreamResponse(data, id)
	case "application/json":
		err = toolexec.ValidateResponse(data, id)
	default:
		return nil, errTaskRead
	}
	var envelope struct {
		Result json.RawMessage `json:"result"`
	}
	var fields map[string]json.RawMessage
	var result mcp.CallToolResult
	if err != nil || json.Unmarshal(data, &envelope) != nil || json.Unmarshal(envelope.Result, &fields) != nil ||
		!quotaOnlyFields(fields, "content", "structuredContent", "_meta", "isError", "resultType") ||
		len(fields["content"]) == 0 || fields["content"][0] != '[' ||
		(fields["resultType"] != nil && string(fields["resultType"]) != `"complete"`) ||
		(fields["isError"] != nil && string(fields["isError"]) != "false") ||
		json.Unmarshal(envelope.Result, &result) != nil {
		return nil, errTaskRead
	}
	if _, truncated := result.Meta[aggregateTruncationMeta]; truncated {
		return nil, errTaskRead
	}
	return envelope.Result, nil
}
