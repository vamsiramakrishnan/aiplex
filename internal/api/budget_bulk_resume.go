package api

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

// A run that was cut off left a claim without a result. The same request later
// takes the claim over and applies the rows that are missing. If the first
// writer is still alive after all, a row is written once all the same: a top-up
// has its marker, an override the revision of its record.

// bulkRunLifetime is the age from which a run has no writer any more: its time
// limit, and a minute because the clocks of two replicas differ.
const bulkRunLifetime = bulkApplyTimeout + time.Minute

// bulkRunWait is how long the last writer of an unfinished run can still be
// alive.
func bulkRunWait(run budgets.BulkAdjustmentRun, now time.Time) time.Duration {
	claimed := run.CreatedAt
	if !run.ClaimedAt.IsZero() {
		claimed = run.ClaimedAt
	}
	return claimed.Add(bulkRunLifetime).Sub(now)
}

// errBulkRowApplied means that an earlier attempt at the same run applied the
// row. It is a result, not a failure.
var errBulkRowApplied = errors.New("already applied by this run")

// settleEarlierRows decides the rows that need no write because of what is
// stored for their scope. A row that is refused for itself keeps its reason,
// unless 2.2.0 applied it: a second row for a scope, stored under its default ID.
func settleEarlierRows(hdr validatedBulkHeader, rows []stagedBulkRow, existing map[string]resources.Record) {
	for i, row := range rows {
		verdict := earlierBulkWrite(hdr, row, existing[row.adjID])
		if row.err == nil || !row.ownEntryID && errors.Is(verdict, errBulkRowApplied) {
			rows[i].err = verdict
		}
	}
}

// earlierBulkWrite returns errBulkRowApplied if the row is in place, a reason if
// it must not be written over what is stored, and nil if it is still missing.
func earlierBulkWrite(hdr validatedBulkHeader, row stagedBulkRow, stored resources.Record) error {
	if stored.ID == "" { // nothing is stored
		return nil
	}
	adj, err := budgets.DecodeAdjustment(stored.ID, stored.Spec)
	if err != nil {
		return fmt.Errorf("existing adjustment invalid: %w", err)
	}
	for _, cur := range adj.Entries {
		sameID := cur.ID == row.entryID
		switch {
		case sameOverrideScope(cur, row.entry):
			if sameID && (!row.ownEntryID || cur.CreatedAt.Equal(hdr.began)) {
				return errBulkRowApplied
			}
			if cur.CreatedAt.IsZero() {
				return fmt.Errorf("override %q has no creation time. It can be newer than this run, so it was kept", cur.ID)
			}
			if !cur.CreatedAt.Before(hdr.began) {
				return fmt.Errorf("override %q is newer than this run and was kept", cur.ID)
			}
		case sameID && sameEntryTerms(cur, row.entry, !hdr.relativeExpiry):
			return errBulkRowApplied
		case sameID:
			return errEntryIDTaken(cur.ID)
		}
	}
	return nil
}

// afterBulkConflict decides about a row that lost against another writer. If the
// request resumes a run, that can be the first writer of the run.
func (c *budgetAdjustmentsController) afterBulkConflict(ctx context.Context, tenant string, hdr validatedBulkHeader, row stagedBulkRow, existing map[string]resources.Record) (verdict, err error) {
	if hdr.resumes {
		stored, err := c.h.Store.Get(ctx, tenant, budgets.KindAdjustment, row.adjID)
		if err != nil && !errors.Is(err, resources.ErrNotFound) {
			return nil, err
		}
		existing[row.adjID] = stored
		if verdict = earlierBulkWrite(hdr, row, stored); verdict != nil {
			return verdict, nil
		}
	}
	return c.checkGrantMarker(ctx, tenant, row, resources.ErrConflict)
}

// checkGrantMarker completes the verdict about a row that can be written, or that
// lost a conflict. A top-up with a marker was granted before and must not come
// back, even if it was removed. Only this request has the default ID, so a grant
// with that ID is its own.
func (c *budgetAdjustmentsController) checkGrantMarker(ctx context.Context, tenant string, row stagedBulkRow, refused error) (verdict, err error) {
	if row.entry.Mode != budgets.AdjustmentModeTopUp || refused != nil && !errors.Is(refused, resources.ErrConflict) {
		return refused, nil
	}
	granted, err := c.hasGrantMarker(ctx, tenant, grantMarkerID(row.adjID, row.entryID))
	switch {
	case err != nil || !granted:
		return refused, err
	case row.ownEntryID:
		return errors.New("entry_id already granted"), nil
	default:
		return errBulkRowApplied, nil
	}
}
