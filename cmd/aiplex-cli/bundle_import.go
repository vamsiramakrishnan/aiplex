package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// seatsPerRequest keeps a request short on Firestore, which saves the seats of
// a request one by one.
const seatsPerRequest = 200

// importRun saves the entries of a bundle in a tenant.
type importRun struct {
	ctx     context.Context
	client  *aiplex.Client
	tenant  map[aiplex.ResourceKind]func() (map[string]bundleItem, error)
	bundle  map[aiplex.ResourceKind]map[string]*importEntry
	entries []*importEntry // in the order of the report
}

// importEntry is one entry of the bundle and what becomes of it.
type importEntry struct {
	kind     aiplex.ResourceKind
	item     bundleItem
	revision uint64 // in the tenant, 0 if the tenant does not hold it
	waiting  bool   // to be saved
	result   importItemResult
}

func (e *importEntry) fail(err error) {
	e.waiting = false
	e.result.Action, e.result.Detail = "failed", err.Error()
}

// executeImportBundle first compares the bundle with what the tenant holds. Then
// it writes only what is missing or differs, so that a run after an interrupted
// one spends its requests on the rest.
func executeImportBundle(ctx context.Context, c *aiplex.Client, b tenantConfigBundle, dryRun bool, onConflict string) importReport {
	r := importRun{ctx: ctx, client: c, tenant: tenantSections(ctx, c), bundle: map[aiplex.ResourceKind]map[string]*importEntry{}}
	for _, s := range b.sections() {
		r.bundle[s.kind] = map[string]*importEntry{}
		for _, item := range s.items() {
			r.plan(s.kind, item, onConflict)
		}
	}
	if dryRun {
		r.describe()
	} else {
		r.save()
	}
	report := importReport{Schema: b.Schema, DryRun: dryRun, OnConflict: onConflict, Items: []importItemResult{}}
	for _, e := range r.entries {
		report.add(e.result)
	}
	return report
}

// tenantSections lists each section of the tenant once, when it is asked for.
func tenantSections(ctx context.Context, c *aiplex.Client) map[aiplex.ResourceKind]func() (map[string]bundleItem, error) {
	sections := map[aiplex.ResourceKind]func() (map[string]bundleItem, error){}
	for _, s := range new(tenantConfigBundle).sections() {
		sections[s.kind] = sync.OnceValues(func() (map[string]bundleItem, error) {
			if err := s.collect(ctx, c); err != nil {
				return nil, err
			}
			held := map[string]bundleItem{}
			for _, item := range s.items() {
				held[item.id] = item
			}
			return held, nil
		})
	}
	return sections
}

// plan compares an entry with the tenant and decides what to do.
func (r *importRun) plan(kind aiplex.ResourceKind, item bundleItem, onConflict string) {
	e := &importEntry{kind: kind, item: item, result: importItemResult{Kind: string(kind), ID: item.id}}
	r.entries = append(r.entries, e)
	if item.err != nil {
		e.fail(item.err)
		return
	}
	if r.bundle[kind][item.id] != nil {
		e.fail(errors.New("the bundle holds it twice"))
		return
	}
	r.bundle[kind][item.id] = e
	held, err := r.tenant[kind]()
	old, exists := held[item.id]
	if err = cmp.Or(err, old.err); err != nil {
		e.fail(fmt.Errorf("read existing: %w", err))
		return
	}
	same, err := canonicalJSONEqual(old.spec, item.spec)
	if err != nil {
		e.fail(err)
		return
	}
	e.revision = old.revision
	switch {
	case exists && same:
		e.result.Action = "unchanged"
	case !exists || admitsNobody(old.spec):
		e.waiting, e.result.Action = true, "created"
	case onConflict == "update":
		e.waiting, e.result.Action = true, "updated"
	case onConflict == "skip":
		e.result.Action, e.result.Detail = "skipped", "exists and differs"
	default:
		e.result.Action = "conflict"
		e.result.Detail = fmt.Sprintf("already exists at revision %d with different spec (use --on-conflict skip or update)", old.revision)
	}
}

// describe says what a run would do, and what it could not do because a
// reference does not resolve. The API's other checks need a write.
func (r *importRun) describe() {
	for _, e := range r.entries {
		if !e.waiting {
			continue
		}
		e.result.Detail = "would create"
		if e.revision > 0 {
			e.result.Detail = fmt.Sprintf("would update revision %d", e.revision)
		}
		var unresolved []string
		for _, ref := range e.item.refs {
			if err := r.resolve(ref); err != nil && !slices.Contains(unresolved, err.Error()) {
				unresolved = append(unresolved, err.Error())
			}
		}
		if len(unresolved) > 0 {
			e.fail(errors.New(strings.Join(unresolved, "; ")))
		}
	}
}

// resolve looks for a reference in the bundle and then in the tenant.
func (r *importRun) resolve(ref reference) error {
	if len(r.inBundle(ref)) > 0 {
		return nil
	}
	err := fmt.Errorf("%s is neither in the bundle nor in the tenant", ref)
	for _, kind := range ref.kinds {
		held, unread := r.tenant[kind]()
		if _, ok := held[ref.id]; ok {
			return nil
		}
		if unread != nil {
			err = fmt.Errorf("look for %s: %w", ref, unread)
		}
	}
	return err
}

// inBundle returns the entries of the bundle that a reference can mean.
func (r *importRun) inBundle(ref reference) []*importEntry {
	var found []*importEntry
	for _, kind := range ref.kinds {
		if e := r.bundle[kind][ref.id]; e != nil {
			found = append(found, e)
		}
	}
	return found
}

func (r *importRun) save() {
	for next := r.next(); len(next) > 0; next = r.next() {
		r.write(next)
	}
}

// next returns the entries to write now. The API refuses a reference that does
// not resolve, so an entry comes after those that it refers to.
func (r *importRun) next() []*importEntry {
	if next := r.unblocked(func(ref *importEntry) bool { return ref.waiting }); len(next) > 0 {
		return next
	}
	// What is left refers to each other. An older version in the tenant is enough
	// for a reference to resolve.
	if next := r.unblocked(func(ref *importEntry) bool { return ref.waiting && ref.revision == 0 }); len(next) > 0 {
		return next
	}
	if r.saveClosed() {
		return r.next()
	}
	return r.unblocked(func(*importEntry) bool { return false }) // the API says what is wrong with them
}

// unblocked returns the waiting entries that refer to no entry that blocks.
func (r *importRun) unblocked(blocks func(*importEntry) bool) []*importEntry {
	var free []*importEntry
	for _, e := range r.entries {
		if e.waiting && !slices.ContainsFunc(e.item.refs, func(ref reference) bool {
			return slices.ContainsFunc(r.inBundle(ref), blocks)
		}) {
			free = append(free, e)
		}
	}
	return free
}

func (r *importRun) write(entries []*importEntry) {
	var seats []*importEntry
	for _, e := range entries {
		if e.kind == licensedSeats && e.revision == 0 {
			seats = append(seats, e)
		} else {
			r.writeOne(e)
		}
	}
	for part := range slices.Chunk(seats, seatsPerRequest) {
		r.writeSeats(part)
	}
}

func (r *importRun) writeOne(e *importEntry) {
	e.waiting = false
	err := e.item.put(r.ctx, r.client, e.revision)
	if err != nil && e.result.Action == "created" && e.revision > 0 {
		err = fmt.Errorf("%w. The access point was first saved so that it admits nobody. If it still does, import again to complete it", err)
	}
	if err != nil {
		e.fail(err)
	}
}

// writeSeats creates seats with one request. The API refuses all of them if one
// is wrong, and then each is sent alone.
func (r *importRun) writeSeats(part []*importEntry) {
	var req aiplex.BulkLicensedSeatsRequest
	for _, e := range part {
		req.Seats = append(req.Seats, e.item.spec.(aiplex.LicensedSeat))
	}
	saved, err := r.client.BulkPutLicensedSeats(r.ctx, req)
	if err != nil {
		for _, e := range part {
			r.writeOne(e)
		}
		return
	}
	refused := map[int]string{}
	for _, seat := range saved.Errors {
		refused[seat.Index] = seat.Error
	}
	for i, e := range part {
		e.waiting = false
		if reason, ok := refused[i]; ok {
			e.fail(errors.New(reason))
		}
	}
}

// unfinishedImport is the only principal of an access point that is not
// complete. No caller has this ID: AIPlex makes the IDs of callers from a hash.
const unfinishedImport = "nobody: aiplex import has not completed this access point"

// saveClosed saves the new access points that client registrations wait for, in
// a form that admits nobody. An access point can admit a registration whose
// destination it is, and then neither can be saved before the other. If the run
// ends before the access point is complete, the next one completes it.
func (r *importRun) saveClosed() bool {
	saved := false
	for _, e := range r.entries {
		if !e.waiting || e.kind != clientRegistrations {
			continue
		}
		for _, ref := range e.item.refs {
			for _, destination := range r.inBundle(ref) {
				if destination.kind != aiplex.AccessPoints || !destination.waiting || destination.revision > 0 {
					continue
				}
				saved = true
				full := destination.item.spec.(aiplex.AccessPoint)
				closed, err := r.client.PutAccessPoint(r.ctx, aiplex.AccessPoint{
					ID:          full.ID,
					DisplayName: full.DisplayName,
					CallerKinds: full.CallerKinds,
					Subjects:    aiplex.AccessPointSubjects{Principals: []string{unfinishedImport}},
					Models:      full.Models, // what the API checks a registration against
				}, 0)
				if err != nil {
					destination.fail(err)
					continue
				}
				destination.revision = closed.Revision
			}
		}
	}
	return saved
}

func admitsNobody(spec any) bool {
	ap, ok := spec.(aiplex.AccessPoint)
	return ok && slices.Equal(ap.Subjects.Principals, []string{unfinishedImport})
}
