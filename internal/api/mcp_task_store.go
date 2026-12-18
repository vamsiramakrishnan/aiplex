package api

import (
	"context"
	"errors"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/mcpcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

const taskRecordKind = "mcp-task-v1"

// The key is a digest of verified owner scope and a caller-selected retry
// key. Keep the claim as long as its attempts. Expiry fences dispatch but
// never frees a retry key or erases an uncertain outcome.
type taskRecord struct {
	ID          string                 `json:"id"`
	Fingerprint string                 `json:"fingerprint"`
	Contract    string                 `json:"contract"`
	PolicyID    string                 `json:"policy_id"`
	Budgets     []quotaplex.TaskBudget `json:"budgets"`
	Attempts    []mcpcode.TaskAttempt  `json:"attempts"`
	State       string                 `json:"state"`
	Reason      string                 `json:"reason,omitempty"`
	ExpiresAt   time.Time              `json:"expires_at"`
}

type taskJournal struct {
	host        *QuotaHost
	tenant, key string
}

func (j taskJournal) create(ctx context.Context, record taskRecord) error {
	return j.host.store.Update(ctx, j.tenant, func(tx quotaplex.Tx) error {
		return tx.Create(taskRecordKind, j.key, record)
	})
}

// Link each attempt before admission. If the process dies in that gap,
// the receipt shows a pending attempt. Replaying the task never sends it.
func (j taskJournal) update(ctx context.Context, id string, change func(*taskRecord) error) error {
	return j.host.store.Update(ctx, j.tenant, func(tx quotaplex.Tx) error {
		var record taskRecord
		if err := tx.Get(taskRecordKind, j.key, &record); err != nil {
			return err
		}
		if record.ID != id || record.State != "running" || !j.host.now().Before(record.ExpiresAt) {
			return quotaplex.ErrConflict
		}
		if err := change(&record); err != nil {
			return err
		}
		return tx.Put(taskRecordKind, j.key, record)
	})
}

func (j taskJournal) link(id, phase string) func(context.Context, string, string) error {
	return func(ctx context.Context, request, attempt string) error {
		return j.update(ctx, id, func(r *taskRecord) error {
			if request == "" || attempt == "" || len(r.Attempts) >= mcpcode.MaxCalls {
				return quotaplex.ErrConflict
			}
			r.Attempts = append(r.Attempts, mcpcode.TaskAttempt{Phase: phase, RequestID: request, AttemptID: attempt})
			return nil
		})
	}
}

// Read verdict and live accounting in a single snapshot. Late evidence may
// settle a hold without changing the earlier verification result.
func (j taskJournal) receipt(ctx context.Context, fingerprint string) (mcpcode.TaskReceipt, error) {
	var out mcpcode.TaskReceipt
	err := j.host.store.View(ctx, j.tenant, func(tx quotaplex.Tx) error {
		var rec taskRecord
		if err := tx.Get(taskRecordKind, j.key, &rec); err != nil {
			return err
		}
		if fingerprint != "" && rec.Fingerprint != fingerprint {
			return errTaskKeyConflict
		}
		if rec.ID == "" || rec.Contract == "" || len(rec.Budgets) < 1 || len(rec.Budgets) > 2 || len(rec.Attempts) > mcpcode.MaxCalls {
			return quotaplex.ErrConflict
		}
		ids := make([]string, len(rec.Attempts))
		for i, a := range rec.Attempts {
			ids[i] = a.AttemptID
		}
		balances, decisions, err := quotaplex.ReadTaskSnapshot(tx, rec.PolicyID, rec.Budgets, ids)
		if err != nil {
			return err
		}
		out = rec.receipt()
		if rec.State == "running" && !j.host.now().Before(rec.ExpiresAt) {
			out.State, out.Reason = "incomplete", "deadline_elapsed"
		}
		for i, d := range decisions {
			a := &out.Attempts[i]
			a.State, a.Payer, a.Overrun = d.State, d.PayerID, d.Overrun
		}
		for i, b := range balances {
			dest := &out.Budgets[i]
			dest.Settled, dest.Held, dest.Available = b.Consumed, b.Held, b.Available
		}
		return nil
	})
	if err != nil {
		return mcpcode.TaskReceipt{}, err
	}
	return out, nil
}

var errTaskKeyConflict = errors.New("task retry key already bound to a different request")

func (r taskRecord) receipt() mcpcode.TaskReceipt {
	out := mcpcode.TaskReceipt{ID: r.ID, State: r.State, Contract: r.Contract, Reason: r.Reason, ExpiresAt: r.ExpiresAt, Attempts: r.Attempts}
	if out.Attempts == nil {
		out.Attempts = []mcpcode.TaskAttempt{}
	}
	for _, b := range r.Budgets {
		x := mcpcode.TaskBalance{Unit: b.Unit, Scale: b.Scale, Limit: b.Limit, VerifyReserve: b.VerifyReserve, Available: b.Limit}
		if b.Unit == quotaplex.DrawCost {
			x.Currency = "USD"
		}
		out.Budgets = append(out.Budgets, x)
	}
	return out
}
