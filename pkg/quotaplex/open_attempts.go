package quotaplex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Attempts are kept, so the few that still hold budget and permits cannot be
// found among them in useful time. This list names exactly those: an attempt is
// put on it by the transaction that admits it and taken off by the transaction
// that settles or aborts it. An entry is only a pointer; the state of an attempt
// and what it holds are always read from the attempt.
const (
	openAttemptKind = "attempt-open"
	// maxOpenPage keeps a page within one transaction: it reads the progress of
	// the audit and, for each entry, the entry, its attempt and two records of
	// accepted evidence.
	maxOpenPage = (MaxTransactionRecords - 1) / 4

	attemptAuditKind = "attempt-audit"
	attemptAuditID   = "progress"
	attemptAuditPage = 200
)

type openAttemptRecord struct {
	AttemptID string `json:"attempt_id"`
}

// openAttemptKey starts with the principal, which makes the open attempts of one
// principal a contiguous range. Hashes give both parts a fixed length.
func openAttemptKey(principal, attempt string) Key {
	return Key{Kind: openAttemptKind, ID: openAttemptRange(principal) + quotaHash(attempt)}
}

func openAttemptRange(principal string) string { return quotaHash(principal) }

// attemptEnded reports whether an attempt in this state holds nothing any more. A
// state that this version does not know counts as open, so that it stays visible.
func attemptEnded(state string) bool {
	return state == "settled" || state == "aborted" || state == "denied"
}

// listAttempt writes the entry of an open attempt. It replaces an existing one:
// the list follows the attempts, so a stale entry must not refuse an admission.
func listAttempt(tx Tx, principal, attempt string) error {
	return tx.Put(openAttemptKind, openAttemptKey(principal, attempt).ID, openAttemptRecord{AttemptID: attempt})
}

// closeAttempt writes the final state of an attempt and takes it off the list.
func closeAttempt(tx Tx, attempt string, record attemptRecord) error {
	if err := tx.Put(attemptKind, attempt, record); err != nil {
		return err
	}
	return unlistAttempt(tx, openAttemptKey(record.Demand.Principal.ID, attempt).ID)
}

func unlistAttempt(tx Tx, entry string) error {
	if err := tx.Delete(openAttemptKind, entry); !errors.Is(err, ErrNotFound) {
		return err
	}
	return nil // admitted by release 2.2 and not audited yet
}

// closing extends the footprint of a transition that ends an attempt: by the
// counters it holds capacity in, the attempts whose permits it uses and its entry
// on the list of open attempts. All of them are fixed at admission, so they can
// be read ahead of the transition.
func (e *Engine) closing(ctx context.Context, tenant, attempt string, footprint Footprint) (Footprint, error) {
	record, err := e.endingAttempt(ctx, tenant, attempt)
	if err != nil || record == nil {
		return footprint, err
	}
	for _, limit := range record.Plan.Budgets {
		footprint.Shared = append(footprint.Shared, Key{Kind: budgetKind, ID: limit.Key})
	}
	footprint.Shared = append(footprint.Shared, record.permitKeys()...)
	footprint.Own = append(slices.Clip(footprint.Own), openAttemptKey(record.Demand.Principal.ID, attempt))
	return footprint, nil
}

// endingCall extends the footprint of a transition that only gives back the permits of
// an attempt.
func (e *Engine) endingCall(ctx context.Context, tenant, attempt string, footprint Footprint) (Footprint, error) {
	record, err := e.endingAttempt(ctx, tenant, attempt)
	if err != nil || record == nil {
		return footprint, err
	}
	footprint.Shared = append(footprint.Shared, record.permitKeys()...)
	return footprint, nil
}

// endingAttempt reads an attempt for its footprint. It returns nil if the store needs
// none, or if the attempt does not exist, which the transition reports.
func (e *Engine) endingAttempt(ctx context.Context, tenant, attempt string) (*attemptRecord, error) {
	if _, keyed := e.store.(KeyedStore); !keyed {
		return nil, nil
	}
	record := new(attemptRecord)
	err := e.store.View(ctx, tenant, func(tx Tx) error { return tx.Get(attemptKind, attempt, record) })
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	return record, err
}

// permitKeys are the counters and the owners of the permits that an attempt uses.
func (r attemptRecord) permitKeys() []Key {
	keys := make([]Key, 0, len(r.Plan.Concurrency))
	for _, limit := range r.Plan.Concurrency {
		keys = append(keys, Key{Kind: concurrencyKind, ID: limit.Key})
		if limit.OwnerAttemptID != "" {
			keys = append(keys, Key{Kind: attemptKind, ID: limit.OwnerAttemptID})
		}
	}
	return keys
}

// openEntry returns the ID of the entry that an attempt must have as it is
// stored, or "" if it must have none. An attempt that cannot be read may still
// hold capacity: it is listed without a principal, and reported.
func openEntry(attempt string, stored json.RawMessage) string {
	var record struct {
		Demand struct {
			Principal struct {
				ID string `json:"id"`
			} `json:"principal"`
		} `json:"demand"`
		Decision struct {
			State string `json:"state"`
		} `json:"decision"`
	}
	switch err := json.Unmarshal(stored, &record); {
	case len(stored) == 0:
		return ""
	case err != nil:
		return openAttemptKey("", attempt).ID
	case attemptEnded(record.Decision.State):
		return ""
	}
	return openAttemptKey(record.Demand.Principal.ID, attempt).ID
}

// openAttempt is an entry together with the attempt it points to.
type openAttempt struct {
	entry string // where the attempt is listed
	right string // where it belongs, see openEntry
	id    string
	raw   json.RawMessage // empty if the attempt does not exist
	attemptRecord
	err error // why the attempt cannot be used
	// evidence is the accepted event that will settle the attempt, if any.
	evidence *terminalPendingRecord
}

// stale reports whether the entry has to be corrected.
func (a *openAttempt) stale() bool { return a.entry != a.right }

type openPage struct {
	attempts []openAttempt
	next     string
	done     bool
	// audited is false while the list may lack attempts of an earlier release.
	audited bool
}

// openAttempts reads one page of the list in one snapshot.
func (e *Engine) openAttempts(ctx context.Context, tenant, after string, limit int) (openPage, error) {
	limit = min(limit, maxOpenPage)
	for {
		page, err := e.readOpenAttempts(ctx, tenant, after, limit)
		if !errors.Is(err, ErrTransactionLimit) || limit == 1 {
			return page, err
		}
		limit = (limit + 1) / 2 // unusually large records
	}
}

func (e *Engine) readOpenAttempts(ctx context.Context, tenant, after string, limit int) (openPage, error) {
	var page openPage
	err := e.store.View(ctx, tenant, func(tx Tx) error {
		page = openPage{next: after}
		audit, err := attemptAuditProgress(tx)
		if err != nil {
			return err
		}
		page.audited = !audit.CompletedAt.IsZero()
		entries, err := tx.Scan(openAttemptKind, after, limit)
		if err != nil {
			return err
		}
		page.done = len(entries) < limit
		page.attempts = make([]openAttempt, len(entries))
		keys := make([]Key, 0, 2*len(entries))
		for i, entry := range entries {
			page.next = entry.ID
			page.attempts[i].entry = entry.ID
			var pointer openAttemptRecord
			if DecodeStoreValue(entry.Value, &pointer) != nil || pointer.AttemptID == "" {
				continue // points nowhere: treated like an entry without an attempt
			}
			page.attempts[i].id = pointer.AttemptID
			keys = append(keys, Key{Kind: attemptKind, ID: pointer.AttemptID}, Key{Kind: terminalAttemptKind, ID: pointer.AttemptID})
		}
		if err := tx.Prefetch(keys); err != nil {
			return err
		}
		return page.load(tx)
	})
	if err != nil {
		return openPage{}, err
	}
	for i := range page.attempts {
		a := &page.attempts[i]
		if a.right = openEntry(a.id, a.raw); len(a.raw) == 0 {
			continue
		}
		if a.err = DecodeStoreValue(a.raw, &a.attemptRecord); a.err == nil && (a.Demand.AttemptID != a.id || a.Decision.TenantID != tenant) {
			a.err = ErrConflict
		}
	}
	return page, nil
}

// load reads the attempts and their accepted evidence. Records are taken as they
// are stored, because one that cannot be decoded must not fail the whole page.
func (p *openPage) load(tx Tx) error {
	var work []Key
	for i := range p.attempts {
		a := &p.attempts[i]
		if a.id == "" {
			continue
		}
		if err := tx.Get(attemptKind, a.id, &a.raw); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		var raw json.RawMessage
		if err := tx.Get(terminalAttemptKind, a.id, &raw); errors.Is(err, ErrNotFound) {
			continue
		} else if err != nil {
			return err
		}
		var accepted terminalAttemptRecord
		if err := DecodeStoreValue(raw, &accepted); err != nil || accepted.EventID == "" {
			a.evidence = &terminalPendingRecord{AttemptID: a.id}
			continue
		}
		a.evidence = &terminalPendingRecord{EventID: accepted.EventID, Digest: accepted.Digest, AttemptID: a.id}
		work = append(work, Key{Kind: terminalWorkKind, ID: accepted.EventID})
	}
	if len(work) == 0 {
		return nil
	}
	if err := tx.Prefetch(work); err != nil {
		return err
	}
	for i := range p.attempts {
		evidence := p.attempts[i].evidence
		if evidence == nil || evidence.EventID == "" {
			continue
		}
		var raw json.RawMessage
		if err := tx.Get(terminalWorkKind, evidence.EventID, &raw); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		var record terminalWorkRecord
		if len(raw) > 0 && DecodeStoreValue(raw, &record) == nil {
			evidence.AcceptedAt, evidence.NextAttemptAt = record.Ack.AcceptedAt, record.Ack.NextAttemptAt
		}
	}
	return nil
}

// relist corrects entries that do not match their attempt. Replicas of release
// 2.2 end attempts without taking them off the list, and an audit that runs next
// to a settlement can list an attempt that has just ended.
func (e *Engine) relist(ctx context.Context, tenant string, entries []openAttempt) error {
	if len(entries) == 0 {
		return nil
	}
	var footprint Footprint
	for _, a := range entries {
		footprint.Own = append(footprint.Own, Key{Kind: openAttemptKind, ID: a.entry})
		if a.id != "" {
			footprint.Own = append(footprint.Own, Key{Kind: attemptKind, ID: a.id})
		}
		if a.right != "" {
			footprint.Own = append(footprint.Own, Key{Kind: openAttemptKind, ID: a.right})
		}
	}
	return updateKeys(ctx, e.store, tenant, footprint, func(tx Tx) error {
		for _, a := range entries {
			var stored json.RawMessage
			if a.id != "" {
				if err := tx.Get(attemptKind, a.id, &stored); err != nil && !errors.Is(err, ErrNotFound) {
					return err
				}
			}
			right := openEntry(a.id, stored)
			if right == a.entry {
				continue
			}
			if right != "" {
				if err := tx.Put(openAttemptKind, right, openAttemptRecord{AttemptID: a.id}); err != nil {
					return err
				}
			}
			if err := unlistAttempt(tx, a.entry); err != nil {
				return err
			}
		}
		return nil
	})
}

// attemptAuditRecord is the progress of the audit that compares the list with all
// attempts. Replicas share it: each page is one transaction that also moves the
// position, so that two replicas never spend their time on the same page twice.
type attemptAuditRecord struct {
	AfterID string `json:"after_id,omitempty"`
	// Listed counts the attempts that this round had to add.
	Listed int `json:"listed,omitempty"`
	// CompletedAt is the end of the last complete round. Without one, attempts
	// that an earlier release admitted may be missing from the list.
	CompletedAt time.Time `json:"completed_at,omitzero"`
	// NextAt is when the next round starts. It is not set during a round.
	NextAt time.Time `json:"next_at,omitzero"`
}

const (
	attemptAuditInterval = 24 * time.Hour
	// attemptAuditRepeat follows a round that found something: during a rolling
	// upgrade the previous release still admits attempts behind the audit's back.
	attemptAuditRepeat = time.Hour
)

func attemptAuditProgress(tx Tx) (attemptAuditRecord, error) {
	var progress attemptAuditRecord
	if err := tx.Get(attemptAuditKind, attemptAuditID, &progress); err != nil && !errors.Is(err, ErrNotFound) {
		return attemptAuditRecord{}, err
	}
	return progress, nil
}

// AttemptAudit is the state of the audit after one page.
type AttemptAudit struct {
	// Complete tells that a whole round has been finished at least once, so that
	// reports over the open attempts miss nothing.
	Complete bool
	// Due tells that the current round has more pages.
	Due bool
	// Listed counts the attempts that this page added to the list.
	Listed int
}

// AuditAttempts reads one page of all attempts and puts open ones that are missing
// on the list of open attempts. Its rounds repeat once a day, which also repairs
// what an earlier release left behind after a rollback. It does nothing between
// two rounds.
func (r *Recovery) AuditAttempts(ctx context.Context, tenant string) (AttemptAudit, error) {
	e := r.engine
	if err := e.checkTenant(tenant); err != nil {
		return AttemptAudit{}, err
	}
	now := e.clock().UTC()
	if !validAccountingTime(now) {
		return AttemptAudit{}, fmt.Errorf("valid quota clock required")
	}
	var progress attemptAuditRecord
	err := e.store.View(ctx, tenant, func(tx Tx) (err error) {
		progress, err = attemptAuditProgress(tx)
		return err
	})
	if err != nil {
		return AttemptAudit{}, err
	}
	if now.Before(progress.NextAt) {
		return AttemptAudit{Complete: true}, nil
	}
	for limit := attemptAuditPage; ; limit = (limit + 1) / 2 {
		audit, err := e.auditAttempts(ctx, tenant, now, limit)
		if !errors.Is(err, ErrTransactionLimit) || limit == 1 {
			return audit, err
		}
	}
}

func (e *Engine) auditAttempts(ctx context.Context, tenant string, now time.Time, limit int) (AttemptAudit, error) {
	var audit AttemptAudit
	err := e.store.Update(ctx, tenant, func(tx Tx) error {
		audit = AttemptAudit{}
		progress, err := attemptAuditProgress(tx)
		if err != nil {
			return err
		}
		if now.Before(progress.NextAt) { // another replica finished the round
			audit.Complete = true
			return nil
		}
		records, err := tx.Scan(attemptKind, progress.AfterID, limit)
		if err != nil {
			return err
		}
		if audit.Listed, err = listMissing(tx, records); err != nil {
			return err
		}
		progress.NextAt = time.Time{}
		progress.Listed += audit.Listed
		if audit.Due = len(records) == limit; audit.Due {
			progress.AfterID = records[len(records)-1].ID
		} else {
			wait := attemptAuditInterval
			if progress.Listed > 0 {
				wait = attemptAuditRepeat
			}
			progress = attemptAuditRecord{CompletedAt: now, NextAt: now.Add(wait)}
		}
		audit.Complete = !progress.CompletedAt.IsZero()
		return tx.Put(attemptAuditKind, attemptAuditID, progress)
	})
	if err != nil {
		return AttemptAudit{}, err
	}
	return audit, nil
}

// listMissing adds the open attempts among records that are not on the list.
func listMissing(tx Tx, records []Record) (int, error) {
	var keys []Key
	attempts := map[string]string{}
	for _, record := range records {
		if entry := openEntry(record.ID, record.Value); entry != "" {
			keys, attempts[entry] = append(keys, Key{Kind: openAttemptKind, ID: entry}), record.ID
		}
	}
	if err := tx.Prefetch(keys); err != nil {
		return 0, err
	}
	added := 0
	for _, key := range keys {
		var listed json.RawMessage
		if err := tx.Get(key.Kind, key.ID, &listed); err == nil {
			continue
		} else if !errors.Is(err, ErrNotFound) {
			return 0, err
		}
		if err := tx.Put(key.Kind, key.ID, openAttemptRecord{AttemptID: attempts[key.ID]}); err != nil {
			return 0, err
		}
		added++
	}
	return added, nil
}

// ofPrincipal reports whether an entry belongs to the principal's range.
func ofPrincipal(entry, principal string) bool {
	return strings.HasPrefix(entry, openAttemptRange(principal))
}
