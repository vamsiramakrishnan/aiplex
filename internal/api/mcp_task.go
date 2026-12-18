package api

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/mcpcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
)

const (
	taskPlanMethod = "aiplex/tasks/plan"
	taskRunMethod  = "aiplex/tasks/run"
	taskGetMethod  = "aiplex/tasks/get"
	taskDeadline   = 90 * time.Second
)

var (
	errTaskParams  = errors.New("invalid task parameters")
	errTaskCatalog = errors.New("incomplete read catalog")
	errTaskQuota   = errors.New("task requires quota enforcement")
)

func parseTaskRequest(msg rpcEnvelope) (mcpcode.TaskRequest, error) {
	var req mcpcode.TaskRequest
	var fields map[string]json.RawMessage
	if json.Unmarshal(msg.Params, &fields) != nil || !quotaOnlyFields(fields, "key", "task") {
		return req, errTaskParams
	}
	if msg.Method != taskPlanMethod {
		if json.Unmarshal(fields["key"], &req.Key) != nil || !mcpcode.ValidTaskKey(req.Key) {
			return req, errTaskParams
		}
	} else if fields["key"] != nil {
		return req, errTaskParams
	}
	if msg.Method == taskGetMethod {
		if fields["task"] != nil {
			return req, errTaskParams
		}
		return req, nil
	}
	spec, err := mcpcode.ParseTaskSpec(fields["task"])
	if err != nil {
		return req, errTaskParams
	}
	req.Task = &spec
	return req, nil
}

func (h *ConnectedHandler) mcpTask(w http.ResponseWriter, r *http.Request, tenant string, call *accessPointCall, ap AccessPoint, msg rpcEnvelope) {
	req, err := parseTaskRequest(msg)
	var receipt mcpcode.TaskReceipt
	if err == nil {
		ctx, cancel := context.WithTimeout(r.Context(), taskDeadline)
		defer cancel()
		receipt, err = h.processTask(r.WithContext(ctx), tenant, call, ap, req)
	}
	switch {
	case err == nil:
		writeRPCResult(w, http.StatusOK, msg.ID, receipt)
	case errors.Is(err, errTaskParams):
		writeRPCError(w, 400, msg.ID, rpcInvalidParams, "INVALID_PARAMS", "check task fields, both expressions, read tools and budget limits", nil)
	case errors.Is(err, mcpcode.ErrTaskContract):
		writeRPCError(w, 409, msg.ID, rpcInvalidParams, "TASK_CONTRACT_CHANGED", "review the changed program or tool contract", nil)
	case errors.Is(err, errTaskKeyConflict):
		writeRPCError(w, 409, msg.ID, rpcInvalidParams, "TASK_KEY_CONFLICT", errTaskKeyConflict.Error(), nil)
	case errors.Is(err, quotaplex.ErrNotFound):
		writeRPCError(w, 404, msg.ID, rpcInvalidParams, "TASK_NOT_FOUND", "no receipt for this caller and key", nil)
	case errors.Is(err, errTaskCatalog):
		writeRPCError(w, 503, msg.ID, rpcInternalError, "TOOL_LISTING_UNAVAILABLE", "complete read catalog required", nil)
	case errors.Is(err, errTaskQuota):
		writeRPCError(w, 503, msg.ID, rpcInternalError, "QUOTA_UNAVAILABLE", "tasks require QuotaPlex and matching meters", nil)
	default:
		writeRPCError(w, 503, msg.ID, rpcInternalError, "TASK_UNAVAILABLE", "check the receipt using the original key", nil)
	}
}

// A caller can choose a key for replay, never the task ID, payer, phase,
// counter coordinate or lifetime. Only the creator may execute the program.
func (h *ConnectedHandler) processTask(r *http.Request, tenant string, call *accessPointCall, ap AccessPoint, req mcpcode.TaskRequest) (mcpcode.TaskReceipt, error) {
	var empty mcpcode.TaskReceipt
	if h.Quota == nil {
		return empty, errTaskQuota
	}
	q, ok := h.Quota.tenants[tenant]
	if !ok || q.engine == nil || q.controls == nil {
		return empty, errTaskQuota
	}
	ctx := r.Context()
	key, err := quotaDigest([]string{taskRecordKind, call.codeMode.scope, req.Key})
	if err != nil {
		return empty, err
	}
	journal := taskJournal{host: h.Quota, tenant: tenant, key: key}
	if req.Task == nil {
		return journal.receipt(ctx, "")
	}
	fingerprint, err := quotaDigest(req.Task)
	if err != nil {
		return empty, errTaskParams
	}
	if req.Key != "" {
		prior, err := journal.receipt(ctx, fingerprint)
		if !errors.Is(err, quotaplex.ErrNotFound) {
			return prior, err
		}
	}
	if err := h.Quota.assertActive(ctx, tenant); err != nil {
		return empty, errTaskQuota
	}
	tools, err := h.taskTools(r, call, ap)
	if err != nil {
		return empty, err
	}
	contract, err := mcpcode.PlanTask(*req.Task, tools)
	if errors.Is(err, mcpcode.ErrTaskContract) {
		return empty, err
	}
	if err != nil {
		return empty, errTaskParams
	}
	rec := taskRecord{ID: "task-" + rand.Text(), Fingerprint: fingerprint, State: "running", Contract: contract, PolicyID: q.engine.PolicyID()}
	now := h.Quota.now()
	rec.ExpiresAt = now.Add(taskDeadline)
	rec.Budgets, err = taskLimits(*req.Task, rec.ID, q, quotaplex.Period{Kind: "fixed", Start: now, End: rec.ExpiresAt})
	if err != nil {
		return empty, err
	}
	work, check, err := taskDraws(rec.Budgets)
	if err != nil {
		return empty, errTaskParams
	}
	if req.Key == "" {
		rec.ID, rec.State, rec.ExpiresAt = "", "planned", time.Time{}
		return rec.receipt(), nil
	}
	if err = journal.create(ctx, rec); errors.Is(err, quotaplex.ErrConflict) {
		return journal.receipt(ctx, fingerprint)
	} else if err != nil {
		return empty, err
	}
	_, passed, runErr := mcpcode.ExecuteTask(ctx, *req.Task, tools,
		h.taskInvoke(r, tenant, call, ap, work, journal.link(rec.ID, "work")),
		h.taskInvoke(r, tenant, call, ap, check, journal.link(rec.ID, "verify")))
	// Persist failure even when the response cannot reach the caller.
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	err = journal.update(finish, rec.ID, func(current *taskRecord) error {
		current.State, current.Reason = taskVerdict(passed, runErr)
		return nil
	})
	if err != nil && !errors.Is(err, quotaplex.ErrConflict) {
		return empty, err
	}
	return journal.receipt(finish, fingerprint)
}

func taskVerdict(passed bool, err error) (string, string) {
	switch {
	case errors.Is(err, errTaskBudgetExhausted):
		return "incomplete", "budget_exhausted"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "incomplete", "interrupted"
	case err != nil:
		return "incomplete", "missing_evidence"
	case !passed:
		return "failed", "verification_failed"
	default:
		return "passed", ""
	}
}

func (h *ConnectedHandler) taskTools(r *http.Request, call *accessPointCall, ap AccessPoint) ([]mcpcode.Tool, error) {
	raw, truncated, _, err := h.aggregateTools(r, call, ap, nil)
	if err != nil || len(truncated) > 0 || len(raw) > aggregateMaxTools {
		return nil, errTaskCatalog
	}
	tools := make([]mcpcode.Tool, len(raw))
	size := 0
	for i, entry := range raw {
		size += len(entry)
		if size > 8<<20 || toolexec.ValidateStrictJSON(entry) != nil || json.Unmarshal(entry, &tools[i]) != nil {
			return nil, errTaskCatalog
		}
	}
	return tools, nil
}

func taskLimits(s mcpcode.TaskSpec, id string, q quotaTenant, period quotaplex.Period) ([]quotaplex.TaskBudget, error) {
	limits := []quotaplex.TaskBudget{{ID: id + "/calls", Period: period, Unit: quotaplex.DrawRequests, Limit: int64(s.MaxCalls), VerifyReserve: int64(s.VerifyCalls)}}
	if s.MaxUSD != "" {
		scale, found, err := moneyScale(q.controls.Meters, "USD")
		if err != nil || !found {
			return nil, errTaskQuota
		}
		total, err := budgets.ParseAmount(s.MaxUSD, scale)
		if err != nil {
			return nil, errTaskParams
		}
		reserve, err := budgets.ParseAmount(s.VerifyUSD, scale)
		if err != nil {
			return nil, errTaskParams
		}
		limits = append(limits, quotaplex.TaskBudget{ID: id + "/usd", Period: period, Unit: quotaplex.DrawCost, Scale: scale, Limit: total, VerifyReserve: reserve})
	}
	return limits, nil
}

func taskDraws(limits []quotaplex.TaskBudget) (work, check []quotaplex.BudgetDraw, err error) {
	for _, budget := range limits {
		draws, err := budget.WorkDraws()
		if err != nil {
			return nil, nil, err
		}
		work = append(work, draws...)
		check = append(check, draws[0])
	}
	return work, check, nil
}
