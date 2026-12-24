package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"cloud.google.com/go/firestore"
	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
	"google.golang.org/api/iterator"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Audit log Firestore layout. Each tenant owns an independent hash-chained head
// document and event subcollection keyed by quotaCoordinateDigest(tenant):
//
//	audit_tenants/{sha256(tenant)}
//	audit_tenants/{sha256(tenant)}/audit_events/{event_id}
//
// Queries use only the automatic single-field index on (timestamp_ns DESC, __name__ DESC),
// so no composite indexes are required. Timestamps are stored as int64 nanoseconds
// and full event payloads as JSON strings so nanosecond precision for RFC3339Nano
// hash verification is preserved losslessly.
const (
	auditTenantsCollection = "audit_tenants"
	auditEventsCollection  = "audit_events"
	auditScanBound         = 5000
	auditListBatch         = 500
	maxFirestoreDocIDBytes = 1500
)

var (
	minAuditNanoTime = time.Unix(0, math.MinInt64).UTC()
	maxAuditNanoTime = time.Unix(0, math.MaxInt64).UTC()
)

type auditTenantHeadDoc struct {
	TenantID   string `firestore:"tenant_id"`
	ChainSeq   int64  `firestore:"chain_seq"`
	HeadHash   string `firestore:"head_hash"`
	EventCount int64  `firestore:"event_count"`
}

type auditEventDoc struct {
	EventID      string `firestore:"event_id"`
	TenantID     string `firestore:"tenant_id"`
	TimestampNS  int64  `firestore:"timestamp_ns"`
	ChainSeq     int64  `firestore:"chain_seq"`
	PrincipalID  string `firestore:"principal_id"`
	Action       string `firestore:"action"`
	ResourceKind string `firestore:"resource_kind"`
	ResourceID   string `firestore:"resource_id"`
	Decision     string `firestore:"decision"`
	RequestID    string `firestore:"request_id"`
	PrevHash     string `firestore:"prev_hash"`
	Hash         string `firestore:"hash"`
	StatusCode   int64  `firestore:"status_code"`
	EventJSON    string `firestore:"event_json"`
}

// AuditStore returns the Firestore-backed durable hash-chained audit store.
func (f *FirestoreStore) AuditStore() audit.Store {
	if f == nil {
		return &firestoreAuditStore{}
	}
	return &firestoreAuditStore{client: f.client}
}

type firestoreAuditStore struct {
	client *firestore.Client
}

var (
	_ audit.Store          = (*firestoreAuditStore)(nil)
	_ audit.BatchStore     = (*firestoreAuditStore)(nil)
	_ audit.ChainHeadStore = (*firestoreAuditStore)(nil)
)

func (s *firestoreAuditStore) ensureReady(ctx context.Context) error {
	if s == nil || s.client == nil {
		return fmt.Errorf("%w: firestore client not configured", audit.ErrStoreUnavailable)
	}
	if ctx == nil {
		return errors.New("audit store requires non-nil context")
	}
	return ctx.Err()
}

func (s *firestoreAuditStore) headRef(tenant string) *firestore.DocumentRef {
	return s.client.Collection(auditTenantsCollection).Doc(quotaCoordinateDigest(tenant))
}

func (s *firestoreAuditStore) eventsRef(tenant string) *firestore.CollectionRef {
	return s.headRef(tenant).Collection(auditEventsCollection)
}

func validateFirestoreDocID(id string) error {
	if id == "" {
		return errors.New("audit event id is empty")
	}
	if len(id) > maxFirestoreDocIDBytes {
		return fmt.Errorf("audit event id exceeds %d bytes", maxFirestoreDocIDBytes)
	}
	if !utf8.ValidString(id) {
		return errors.New("audit event id must be valid UTF-8")
	}
	if id == "." || id == ".." || strings.Contains(id, "/") {
		return fmt.Errorf("audit event id %q is not a valid Firestore document ID", id)
	}
	if len(id) >= 4 && strings.HasPrefix(id, "__") && strings.HasSuffix(id, "__") {
		return fmt.Errorf("audit event id %q uses reserved Firestore pattern", id)
	}
	return nil
}

func auditDecision(statusCode int) string {
	switch {
	case statusCode <= 0:
		return ""
	case statusCode == 401 || statusCode == 403:
		return "deny"
	case statusCode < 400:
		return "allow"
	default:
		return "error"
	}
}

func normalizeAuditEvent(e audit.Event) (audit.Event, []byte, error) {
	e, payload, err := audit.Prepare(e)
	if err != nil {
		return audit.Event{}, nil, err
	}
	if err := validateFirestoreDocID(e.ID); err != nil {
		return audit.Event{}, nil, err
	}
	if e.Timestamp.Before(minAuditNanoTime) || e.Timestamp.After(maxAuditNanoTime) {
		return audit.Event{}, nil, errors.New("audit event timestamp out of int64 nanosecond range")
	}
	return e, payload, nil
}

func decodeAuditHeadSnap(snap *firestore.DocumentSnapshot, tenant string) (auditTenantHeadDoc, error) {
	var h auditTenantHeadDoc
	if err := snap.DataTo(&h); err != nil {
		return auditTenantHeadDoc{}, err
	}
	if h.TenantID != "" && h.TenantID != tenant {
		return auditTenantHeadDoc{}, errors.New("audit chain head tenant mismatch")
	}
	if h.ChainSeq < 0 || h.EventCount < 0 {
		return auditTenantHeadDoc{}, errors.New("corrupt audit chain head sequence")
	}
	if h.ChainSeq > 0 && h.HeadHash == "" {
		return auditTenantHeadDoc{}, errors.New("corrupt audit chain head: missing head_hash")
	}
	h.TenantID = tenant
	return h, nil
}

func readAuditHeadTx(tx *firestore.Transaction, ref *firestore.DocumentRef, tenant string) (auditTenantHeadDoc, error) {
	snap, err := tx.Get(ref)
	if status.Code(err) == codes.NotFound {
		return auditTenantHeadDoc{TenantID: tenant}, nil
	}
	if err != nil {
		return auditTenantHeadDoc{}, err
	}
	return decodeAuditHeadSnap(snap, tenant)
}

func buildChainedAuditWrite(e audit.Event, payload []byte, head auditTenantHeadDoc) (auditEventDoc, auditTenantHeadDoc, error) {
	if head.ChainSeq == math.MaxInt64 || head.EventCount == math.MaxInt64 {
		return auditEventDoc{}, auditTenantHeadDoc{}, errors.New("audit chain sequence overflow")
	}
	e, _ = audit.ChainHead{ChainSeq: uint64(head.ChainSeq), HeadHash: head.HeadHash}.Next(e, payload)
	raw, err := json.Marshal(e)
	if err != nil {
		return auditEventDoc{}, auditTenantHeadDoc{}, err
	}
	doc := auditEventDoc{
		EventID:      e.ID,
		TenantID:     e.TenantID,
		TimestampNS:  e.Timestamp.UTC().UnixNano(),
		ChainSeq:     int64(e.ChainSeq),
		PrincipalID:  e.PrincipalID,
		Action:       e.Action,
		ResourceKind: e.ResourceKind,
		ResourceID:   e.ResourceID,
		Decision:     auditDecision(e.StatusCode),
		RequestID:    e.RequestID,
		PrevHash:     e.PrevHash,
		Hash:         e.EntryHash,
		StatusCode:   int64(e.StatusCode),
		EventJSON:    string(raw),
	}
	nextHead := auditTenantHeadDoc{
		TenantID:   e.TenantID,
		ChainSeq:   int64(e.ChainSeq),
		HeadHash:   e.EntryHash,
		EventCount: head.EventCount + 1,
	}
	return doc, nextHead, nil
}

// Append atomically chains and persists e in the tenant's Firestore audit log.
func (s *firestoreAuditStore) Append(ctx context.Context, e audit.Event) error {
	return s.append(ctx, []audit.Event{e})
}

// AppendAll implements audit.BatchStore.
func (s *firestoreAuditStore) AppendAll(ctx context.Context, events []audit.Event) error {
	err := s.append(ctx, events)
	if errors.Is(err, ErrAlreadyExists) {
		return nil // an earlier call stored them all, and its answer was lost
	}
	return err
}

func (s *firestoreAuditStore) append(ctx context.Context, events []audit.Event) error {
	if err := s.ensureReady(ctx); err != nil {
		return err
	}
	events = slices.Clone(events)
	payloads := make([][]byte, len(events))
	for i, e := range events {
		var err error
		if events[i], payloads[i], err = normalizeAuditEvent(e); err != nil {
			return fmt.Errorf("%w: %w", audit.ErrRejected, err)
		}
	}
	err := s.client.RunTransaction(ctx, func(_ context.Context, tx *firestore.Transaction) error {
		// A transaction reads before it writes.
		heads := map[string]auditTenantHeadDoc{}
		for _, e := range events {
			if _, read := heads[e.TenantID]; read {
				continue
			}
			head, err := readAuditHeadTx(tx, s.headRef(e.TenantID), e.TenantID)
			if err != nil {
				return err
			}
			heads[e.TenantID] = head
		}
		for i, e := range events {
			doc, head, err := buildChainedAuditWrite(e, payloads[i], heads[e.TenantID])
			if err != nil {
				return err
			}
			if err := tx.Create(s.eventsRef(e.TenantID).Doc(e.ID), doc); err != nil {
				return err
			}
			heads[e.TenantID] = head
		}
		for tenant, head := range heads {
			if err := tx.Set(s.headRef(tenant), head); err != nil {
				return err
			}
		}
		return nil
	})
	switch status.Code(err) {
	case codes.AlreadyExists:
		return fmt.Errorf("%w: audit event: %w", ErrAlreadyExists, err)
	case codes.InvalidArgument:
		return fmt.Errorf("%w: %w", audit.ErrRejected, err)
	}
	return err
}

// ChainHead returns the latest hash-chain head state for tenant.
func (s *firestoreAuditStore) ChainHead(ctx context.Context, tenant string) (audit.ChainHead, error) {
	if err := s.ensureReady(ctx); err != nil {
		return audit.ChainHead{}, err
	}
	snap, err := s.headRef(tenant).Get(ctx)
	if status.Code(err) == codes.NotFound {
		return audit.ChainHead{TenantID: tenant}, nil
	}
	if err != nil {
		return audit.ChainHead{}, err
	}
	h, err := decodeAuditHeadSnap(snap, tenant)
	if err != nil {
		return audit.ChainHead{}, err
	}
	return audit.ChainHead{
		TenantID:   tenant,
		ChainSeq:   uint64(h.ChainSeq),
		HeadHash:   h.HeadHash,
		EventCount: uint64(h.EventCount),
	}, nil
}

func validateAuditFilter(f audit.Filter) (int, *audit.Position, error) {
	limit, err := audit.NormalizeLimit(f.Limit)
	if err != nil {
		return 0, nil, err
	}
	if len(f.Query) > audit.MaxQueryLength {
		return 0, nil, fmt.Errorf("%w: query too long", audit.ErrInvalidFilter)
	}
	if f.Cursor == "" {
		return limit, nil, nil
	}
	pos, err := audit.DecodeCursor(f.Cursor)
	if err != nil {
		return 0, nil, err
	}
	if err := validateFirestoreDocID(pos.ID); err != nil {
		return 0, nil, fmt.Errorf("%w: invalid cursor id", audit.ErrInvalidFilter)
	}
	return limit, &pos, nil
}

func buildAuditQuery(col *firestore.CollectionRef, f audit.Filter, limit int) (firestore.Query, int) {
	q := col.Query
	if !f.Since.IsZero() {
		q = q.Where("timestamp_ns", ">=", f.Since.UTC().UnixNano())
	}
	if !f.Until.IsZero() {
		q = q.Where("timestamp_ns", "<", f.Until.UTC().UnixNano())
	}
	q = q.OrderBy("timestamp_ns", firestore.Desc).OrderBy(firestore.DocumentID, firestore.Desc)
	hasPostFilter := f.ResourceKind != "" || f.ResourceID != "" || f.Action != "" ||
		f.PrincipalID != "" || f.StatusCode > 0 || strings.TrimSpace(f.Query) != ""
	if hasPostFilter {
		return q, auditListBatch
	}
	return q, limit + 1
}

func applyAuditQueryCursor(q firestore.Query, last *audit.Event, cursor *audit.Position) firestore.Query {
	if last != nil {
		return q.StartAfter(last.Timestamp.UTC().UnixNano(), last.ID)
	}
	if cursor != nil {
		return q.StartAfter(cursor.Timestamp.UTC().UnixNano(), cursor.ID)
	}
	return q
}

func decodeAuditEventDoc(snap *firestore.DocumentSnapshot, tenant string) (audit.Event, error) {
	var d auditEventDoc
	if err := snap.DataTo(&d); err != nil {
		return audit.Event{}, err
	}
	if d.EventJSON == "" {
		return fallbackAuditEvent(d, snap.Ref.ID, tenant)
	}
	var ev audit.Event
	if err := json.Unmarshal([]byte(d.EventJSON), &ev); err != nil {
		return audit.Event{}, fmt.Errorf("corrupt audit event json: %w", err)
	}
	if ev.ID == "" || ev.Timestamp.IsZero() {
		return audit.Event{}, errors.New("corrupt audit event payload: missing id or timestamp")
	}
	if d.EventID != "" && ev.ID != d.EventID {
		return audit.Event{}, errors.New("audit event id mismatch")
	}
	if ev.TenantID != tenant || (d.TenantID != "" && d.TenantID != tenant) {
		return audit.Event{}, errors.New("audit event tenant mismatch")
	}
	if ev.Timestamp.UTC().UnixNano() != d.TimestampNS {
		return audit.Event{}, errors.New("audit event timestamp mismatch")
	}
	if d.ChainSeq < 0 || (d.ChainSeq > 0 && ev.ChainSeq != uint64(d.ChainSeq)) {
		return audit.Event{}, errors.New("audit event chain_seq mismatch")
	}
	if d.Hash != "" && ev.EntryHash != d.Hash {
		return audit.Event{}, errors.New("audit event hash mismatch")
	}
	ev.Timestamp = ev.Timestamp.UTC()
	return ev, nil
}

func fallbackAuditEvent(d auditEventDoc, docID, tenant string) (audit.Event, error) {
	if d.TenantID != tenant {
		return audit.Event{}, errors.New("audit event tenant mismatch")
	}
	if d.ChainSeq < 0 {
		return audit.Event{}, errors.New("corrupt audit event chain_seq")
	}
	if d.TimestampNS == 0 {
		return audit.Event{}, errors.New("corrupt audit event: missing payload and timestamp")
	}
	id := d.EventID
	if id == "" {
		id = docID
	}
	if id == "" {
		return audit.Event{}, errors.New("corrupt audit event: missing id")
	}
	return audit.Event{
		ID:           id,
		Timestamp:    time.Unix(0, d.TimestampNS).UTC(),
		TenantID:     d.TenantID,
		PrincipalID:  d.PrincipalID,
		Action:       d.Action,
		ResourceKind: d.ResourceKind,
		ResourceID:   d.ResourceID,
		StatusCode:   int(d.StatusCode),
		RequestID:    d.RequestID,
		ChainSeq:     uint64(d.ChainSeq),
		PrevHash:     d.PrevHash,
		EntryHash:    d.Hash,
	}, nil
}

type auditBatchOutcome struct {
	fetched    int
	nextCursor string
	last       *audit.Event
	done       bool
}

func consumeAuditBatch(
	ctx context.Context,
	q firestore.Query,
	tenant string,
	f audit.Filter,
	cursor *audit.Position,
	limit int,
	out *[]audit.Event,
	scanned *int,
) (auditBatchOutcome, error) {
	docs := q.Documents(ctx)
	defer docs.Stop()
	var res auditBatchOutcome
	for {
		snap, err := docs.Next()
		if err == iterator.Done {
			return res, nil
		}
		if err != nil {
			return auditBatchOutcome{}, err
		}
		ev, err := decodeAuditEventDoc(snap, tenant)
		if err != nil {
			return auditBatchOutcome{}, err
		}
		res.fetched++
		*scanned++
		cur := ev
		res.last = &cur
		if f.Matches(ev) && (cursor == nil || cursor.After(ev)) {
			if len(*out) == limit {
				res.nextCursor = audit.EncodeCursor((*out)[limit-1])
				res.done = true
				return res, nil
			}
			*out = append(*out, ev)
		}
		if *scanned >= auditScanBound {
			res.nextCursor = audit.EncodeCursor(ev)
			res.done = true
			return res, nil
		}
	}
}

// List returns cursor-paginated audit events for tenant, newest first.
func (s *firestoreAuditStore) List(ctx context.Context, tenant string, f audit.Filter) (audit.Page, error) {
	if err := s.ensureReady(ctx); err != nil {
		return audit.Page{}, err
	}
	limit, cursor, err := validateAuditFilter(f)
	if err != nil {
		return audit.Page{}, err
	}
	if !f.Since.IsZero() && !f.Until.IsZero() && !f.Since.Before(f.Until) {
		return audit.Page{Events: []audit.Event{}}, nil
	}
	base, batchSize := buildAuditQuery(s.eventsRef(tenant), f, limit)
	out := make([]audit.Event, 0, limit)
	scanned := 0
	var last *audit.Event
	for {
		q := applyAuditQueryCursor(base.Limit(batchSize), last, cursor)
		res, err := consumeAuditBatch(ctx, q, tenant, f, cursor, limit, &out, &scanned)
		if err != nil {
			return audit.Page{}, err
		}
		if res.done {
			return audit.Page{Events: out, NextCursor: res.nextCursor}, nil
		}
		last = res.last
		if res.fetched < batchSize {
			return audit.Page{Events: out}, nil
		}
	}
}
