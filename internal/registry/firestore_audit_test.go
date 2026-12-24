package registry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"cloud.google.com/go/firestore"
	pb "cloud.google.com/go/firestore/apiv1/firestorepb"
	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
	"github.com/vamsiramakrishnan/aiplex/pkg/capability"
	"github.com/vamsiramakrishnan/aiplex/pkg/receipts"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type auditWireTx struct {
	reads     map[string]bool
	documents map[string]*pb.Document
	readOnly  bool
}

type auditWireServer struct {
	pb.UnimplementedFirestoreServer
	mu             sync.Mutex
	documents      map[string]*pb.Document
	transactions   map[string]auditWireTx
	nextTx         int
	queries        int
	abortCommits   int
	forceReadErr   error
	forceCommitErr error
	forceQueryErr  error
}

func (s *auditWireServer) BeginTransaction(_ context.Context, r *pb.BeginTransactionRequest) (*pb.BeginTransactionResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextTx++
	id := fmt.Sprintf("audit-tx-%d", s.nextTx)
	snap := make(map[string]*pb.Document, len(s.documents))
	for k, v := range s.documents {
		snap[k] = proto.Clone(v).(*pb.Document)
	}
	s.transactions[id] = auditWireTx{
		reads:     map[string]bool{},
		documents: snap,
		readOnly:  r.GetOptions().GetReadOnly() != nil,
	}
	return &pb.BeginTransactionResponse{Transaction: []byte(id)}, nil
}

func (s *auditWireServer) Rollback(_ context.Context, r *pb.RollbackRequest) (*emptypb.Empty, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.transactions, string(r.GetTransaction()))
	return &emptypb.Empty{}, nil
}

func (s *auditWireServer) BatchGetDocuments(r *pb.BatchGetDocumentsRequest, stream pb.Firestore_BatchGetDocumentsServer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.forceReadErr != nil {
		return s.forceReadErr
	}
	source := s.documents
	var tx *auditWireTx
	if rawTx := string(r.GetTransaction()); rawTx != "" {
		found, ok := s.transactions[rawTx]
		if !ok {
			return status.Error(codes.InvalidArgument, "read escaped transaction")
		}
		tx = &found
		source = found.documents
	}
	for _, name := range r.Documents {
		if tx != nil {
			tx.reads[name] = true
		}
		out := &pb.BatchGetDocumentsResponse{ReadTime: timestamppb.Now()}
		if doc := source[name]; doc != nil {
			out.Result = &pb.BatchGetDocumentsResponse_Found{Found: proto.Clone(doc).(*pb.Document)}
		} else {
			out.Result = &pb.BatchGetDocumentsResponse_Missing{Missing: name}
		}
		if err := stream.Send(out); err != nil {
			return err
		}
	}
	return nil
}

func (s *auditWireServer) Commit(_ context.Context, r *pb.CommitRequest) (*pb.CommitResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.forceCommitErr != nil {
		return nil, s.forceCommitErr
	}
	txID := string(r.GetTransaction())
	var tx auditWireTx
	if txID != "" {
		var ok bool
		tx, ok = s.transactions[txID]
		if !ok {
			return nil, status.Error(codes.InvalidArgument, "commit escaped transaction")
		}
		if tx.readOnly && len(r.Writes) > 0 {
			return nil, status.Error(codes.InvalidArgument, "writes in read-only transaction")
		}
		if len(r.Writes) > 0 && s.abortCommits > 0 {
			s.abortCommits--
			return nil, status.Error(codes.Aborted, "simulated contention")
		}
		for name := range tx.reads {
			if !tx.readOnly && !proto.Equal(tx.documents[name], s.documents[name]) {
				return nil, status.Error(codes.Aborted, "read document modified concurrently")
			}
		}
	}
	for _, w := range r.Writes {
		doc := w.GetUpdate()
		if doc == nil {
			continue
		}
		if strings.Contains(doc.Name, "/audit_events/") {
			for k, v := range doc.Fields {
				if v.GetTimestampValue() != nil {
					return nil, status.Errorf(codes.InvalidArgument, "audit event field %q must not use Firestore native Timestamp", k)
				}
			}
		}
		if cond := w.GetCurrentDocument(); cond != nil {
			if exists, ok := cond.ConditionType.(*pb.Precondition_Exists); ok {
				present := s.documents[doc.Name] != nil
				if exists.Exists && !present {
					return nil, status.Error(codes.NotFound, "document missing")
				}
				if !exists.Exists && present {
					return nil, status.Error(codes.AlreadyExists, "document exists")
				}
			}
		}
	}
	now := timestamppb.Now()
	out := &pb.CommitResponse{CommitTime: now}
	for _, w := range r.Writes {
		if doc := w.GetUpdate(); doc != nil {
			stored := proto.Clone(doc).(*pb.Document)
			stored.CreateTime, stored.UpdateTime = now, now
			s.documents[doc.Name] = stored
		} else if name := w.GetDelete(); name != "" {
			delete(s.documents, name)
		}
		out.WriteResults = append(out.WriteResults, &pb.WriteResult{UpdateTime: now})
	}
	if txID != "" {
		delete(s.transactions, txID)
	}
	return out, nil
}

func auditWireMatch(doc *pb.Document, filter *pb.StructuredQuery_Filter) (bool, error) {
	if filter == nil {
		return true, nil
	}
	if comp := filter.GetCompositeFilter(); comp != nil {
		if comp.Op != pb.StructuredQuery_CompositeFilter_AND {
			return false, status.Error(codes.InvalidArgument, "only AND composite filters allowed without extra indexes")
		}
		for _, child := range comp.Filters {
			ok, err := auditWireMatch(doc, child)
			if err != nil || !ok {
				return false, err
			}
		}
		return true, nil
	}
	field := filter.GetFieldFilter()
	if field == nil {
		return false, status.Error(codes.InvalidArgument, "unsupported filter type")
	}
	if field.Field.FieldPath != "timestamp_ns" {
		return false, status.Errorf(codes.InvalidArgument, "filter on %q would require a composite index", field.Field.FieldPath)
	}
	val := wireField(doc, field.Field.FieldPath)
	if val == nil {
		return false, status.Errorf(codes.InvalidArgument, "field %q missing", field.Field.FieldPath)
	}
	c := wireCompare(val, field.Value)
	switch field.Op {
	case pb.StructuredQuery_FieldFilter_GREATER_THAN_OR_EQUAL:
		return c >= 0, nil
	case pb.StructuredQuery_FieldFilter_LESS_THAN:
		return c < 0, nil
	default:
		return false, status.Errorf(codes.InvalidArgument, "unsupported timestamp_ns op %v", field.Op)
	}
}

func (s *auditWireServer) RunQuery(r *pb.RunQueryRequest, stream pb.Firestore_RunQueryServer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.queries++
	if s.forceQueryErr != nil {
		return s.forceQueryErr
	}
	q := r.GetStructuredQuery()
	if q == nil || len(q.From) != 1 || q.From[0].AllDescendants {
		return status.Error(codes.InvalidArgument, "single collection query required")
	}
	if len(q.OrderBy) != 2 ||
		q.OrderBy[0].Field.FieldPath != "timestamp_ns" || q.OrderBy[0].Direction != pb.StructuredQuery_DESCENDING ||
		q.OrderBy[1].Field.FieldPath != "__name__" || q.OrderBy[1].Direction != pb.StructuredQuery_DESCENDING {
		return status.Errorf(codes.InvalidArgument, "unexpected OrderBy %+v (composite index risk)", q.OrderBy)
	}
	compare := func(doc *pb.Document, values []*pb.Value) int {
		if len(values) > 0 {
			ts := doc.Fields["timestamp_ns"].GetIntegerValue()
			curTS := values[0].GetIntegerValue()
			if ts != curTS {
				if ts > curTS {
					return -1 // DESC: larger timestamp sorts earlier
				}
				return 1
			}
		}
		if len(values) > 1 {
			curName := values[1].GetReferenceValue()
			if doc.Name != curName {
				if doc.Name > curName {
					return -1 // DESC: larger name sorts earlier
				}
				return 1
			}
		}
		return 0
	}
	prefix := r.Parent + "/" + q.From[0].CollectionId + "/"
	cursor := q.StartAt
	var docs []*pb.Document
	for name, doc := range s.documents {
		if !strings.HasPrefix(name, prefix) || strings.Contains(strings.TrimPrefix(name, prefix), "/") {
			continue
		}
		if cursor != nil {
			c := compare(doc, cursor.Values)
			if !(c > 0 || (c == 0 && cursor.Before)) {
				continue
			}
		}
		ok, err := auditWireMatch(doc, q.Where)
		if err != nil {
			return err
		}
		if ok {
			docs = append(docs, doc)
		}
	}
	sort.Slice(docs, func(i, j int) bool {
		ti := docs[i].Fields["timestamp_ns"].GetIntegerValue()
		tj := docs[j].Fields["timestamp_ns"].GetIntegerValue()
		if ti != tj {
			return ti > tj
		}
		return docs[i].Name > docs[j].Name
	})
	if q.Limit != nil && int(q.Limit.Value) < len(docs) {
		docs = docs[:q.Limit.Value]
	}
	for _, doc := range docs {
		if err := stream.Send(&pb.RunQueryResponse{Document: proto.Clone(doc).(*pb.Document), ReadTime: timestamppb.Now()}); err != nil {
			return err
		}
	}
	return nil
}

func auditWireFixture(t *testing.T) (*FirestoreStore, *auditWireServer) {
	t.Helper()
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	backend := &auditWireServer{
		documents:    map[string]*pb.Document{},
		transactions: map[string]auditWireTx{},
	}
	pb.RegisterFirestoreServer(server, backend)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient(
		"passthrough:///audit-wire",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	client, err := firestore.NewClient(context.Background(), "audit-test", option.WithGRPCConn(conn), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return &FirestoreStore{client: client, projectID: "audit-test"}, backend
}

func exerciseFirestoreAuditStore(t *testing.T, store audit.Store, base time.Time) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	chs, ok := store.(audit.ChainHeadStore)
	if !ok {
		t.Fatal("Firestore AuditStore does not implement audit.ChainHeadStore")
	}

	emptyHead, err := chs.ChainHead(ctx, "acme")
	if err != nil {
		t.Fatalf("ChainHead(empty): %v", err)
	}
	if emptyHead.TenantID != "acme" || emptyHead.ChainSeq != 0 || emptyHead.HeadHash != "" || emptyHead.EventCount != 0 {
		t.Fatalf("unexpected empty head: %+v", emptyHead)
	}

	// Include nanosecond precision and non-UTC location to ensure canonical RFC3339Nano fidelity.
	est := time.FixedZone("EST", -5*3600)
	events := []audit.Event{
		{
			ID:           "ev-1",
			Timestamp:    base.In(est).Add(123456789 * time.Nanosecond),
			TenantID:     "acme",
			PrincipalID:  "alice",
			ActorID:      "agent:planner",
			Method:       http.MethodPost,
			Path:         "/api/v1/budgets",
			Action:       "create",
			ResourceKind: "budget",
			ResourceID:   "monthly",
			StatusCode:   201,
			DurationMS:   12,
			RequestID:    "req-1",
			TraceID:      "trace-1",
			Summary:      "Budget <monthly> & alert",
			CanonicalURI: capability.ForBudget("acme", "monthly").String(),
			ChainSeq:     999,
			PrevHash:     "spoofed",
			EntryHash:    "spoofed",
		},
		{
			ID:           "ev-2",
			Timestamp:    base.Add(time.Minute + 987654321*time.Nanosecond),
			TenantID:     "acme",
			PrincipalID:  "bob",
			Method:       http.MethodPut,
			Path:         "/api/v1/policies/strict",
			Action:       "upsert",
			ResourceKind: "access_policy",
			ResourceID:   "strict",
			StatusCode:   200,
			DurationMS:   7,
			RequestID:    "req-2",
			Summary:      "policy update",
			CanonicalURI: capability.ForPolicy("acme", "strict").String(),
		},
		{
			// Exact same timestamp as ev-2 to exercise (timestamp_ns DESC, id DESC) tie-breaking.
			ID:           "ev-3",
			Timestamp:    base.Add(time.Minute + 987654321*time.Nanosecond),
			TenantID:     "acme",
			PrincipalID:  "alice",
			Method:       http.MethodDelete,
			Path:         "/api/v1/budgets/monthly",
			Action:       "delete",
			ResourceKind: "budget",
			ResourceID:   "monthly",
			StatusCode:   204,
			DurationMS:   5,
			RequestID:    "req-3",
			Summary:      "budget deleted",
			CanonicalURI: capability.ForBudget("acme", "monthly").String(),
		},
		{
			// Empty ID should auto-generate.
			ID:           "",
			Timestamp:    base.Add(2*time.Minute + 42*time.Nanosecond),
			TenantID:     "acme",
			PrincipalID:  "carol",
			Method:       http.MethodPost,
			Path:         "/api/v1/access-points",
			Action:       "create",
			ResourceKind: "access_point",
			ResourceID:   "team-ap",
			StatusCode:   403,
			DurationMS:   3,
			RequestID:    "req-4",
			Summary:      "denied access point mutation",
			CanonicalURI: capability.ForAccessPoint("acme", "team-ap").String(),
		},
	}
	for i, ev := range events {
		if err := store.Append(ctx, ev); err != nil {
			t.Fatalf("append acme[%d]: %v", i, err)
		}
	}

	// Independent tenant chain starts at seq=1, prev_hash=GenesisHash.
	if err := store.Append(ctx, audit.Event{
		ID:           "ev-1", // same ID in another tenant must succeed
		Timestamp:    base,
		TenantID:     "beta",
		PrincipalID:  "dave",
		Method:       http.MethodPost,
		Path:         "/api/v1/policies",
		Action:       "create",
		ResourceKind: "access_policy",
		ResourceID:   "beta-p1",
		StatusCode:   201,
		CanonicalURI: capability.ForPolicy("beta", "beta-p1").String(),
	}); err != nil {
		t.Fatalf("append beta: %v", err)
	}

	// Empty TenantID canonicalizes to audit.PlatformAuditTenant.
	if err := store.Append(ctx, audit.Event{
		ID:           "plat-1",
		Timestamp:    base,
		TenantID:     "",
		PrincipalID:  "root",
		Method:       http.MethodPut,
		Path:         "/api/v1/tenants/acme",
		Action:       "upsert",
		ResourceKind: "tenant",
		ResourceID:   "acme",
		StatusCode:   200,
	}); err != nil {
		t.Fatalf("append platform empty tenant: %v", err)
	}
	platPage, err := store.List(ctx, audit.PlatformAuditTenant, audit.Filter{})
	if err != nil || len(platPage.Events) != 1 || platPage.Events[0].ID != "plat-1" || platPage.Events[0].TenantID != audit.PlatformAuditTenant {
		t.Fatalf("platform tenant list = (%+v, %v)", platPage, err)
	}
	if emptyPage, err := store.List(ctx, "", audit.Filter{}); err != nil || len(emptyPage.Events) != 0 {
		t.Fatalf("empty tenant string should not match platform events: (%+v, %v)", emptyPage, err)
	}

	// Duplicate ID on same tenant must fail.
	if err := store.Append(ctx, events[0]); !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("duplicate event ID error = %v, want ErrAlreadyExists", err)
	}

	// Invalid Firestore document IDs must fail closed.
	for _, badID := range []string{".", "..", "a/b", "__reserved__", "____", strings.Repeat("x", 1501), "bad\xffutf8"} {
		ev := events[0]
		ev.ID = badID
		if err := store.Append(ctx, ev); err == nil {
			t.Fatalf("expected invalid Firestore doc ID %q to be rejected", badID)
		}
	}

	headAcme, err := chs.ChainHead(ctx, "acme")
	if err != nil {
		t.Fatalf("ChainHead(acme): %v", err)
	}
	if headAcme.TenantID != "acme" || headAcme.ChainSeq != 4 || headAcme.EventCount != 4 || headAcme.HeadHash == "" {
		t.Fatalf("unexpected headAcme: %+v", headAcme)
	}
	headBeta, err := chs.ChainHead(ctx, "beta")
	if err != nil {
		t.Fatalf("ChainHead(beta): %v", err)
	}
	if headBeta.ChainSeq != 1 || headBeta.EventCount != 1 {
		t.Fatalf("unexpected headBeta: %+v", headBeta)
	}

	// Cursor pagination across tie-broken timestamps.
	var paged []audit.Event
	cursor := ""
	for {
		page, err := store.List(ctx, "acme", audit.Filter{Limit: 2, Cursor: cursor})
		if err != nil {
			t.Fatalf("paginated List(cursor=%q): %v", cursor, err)
		}
		paged = append(paged, page.Events...)
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	if len(paged) != 4 {
		t.Fatalf("paginated count = %d, want 4", len(paged))
	}
	// Newest-first: auto-ID (seq 4), ev-3 (seq 3), ev-2 (seq 2), ev-1 (seq 1).
	if paged[0].ChainSeq != 4 || !strings.HasPrefix(paged[0].ID, "aud_") ||
		paged[1].ID != "ev-3" || paged[2].ID != "ev-2" || paged[3].ID != "ev-1" {
		t.Fatalf("unexpected newest-first order: %+v", paged)
	}
	if paged[3].Timestamp.Nanosecond() != 123456789 || paged[2].Timestamp.Nanosecond() != 987654321 {
		t.Fatalf("nanosecond precision lost on roundtrip: ev1=%v ev2=%v", paged[3].Timestamp, paged[2].Timestamp)
	}
	if paged[3].PrevHash != audit.GenesisHash {
		t.Fatalf("seq 1 PrevHash = %q, want %q", paged[3].PrevHash, audit.GenesisHash)
	}

	// Verify canonical hash chain + signed NDJSON export end to end.
	signer, err := receipts.NewEphemeralEd25519Signer("fs-audit-k1")
	if err != nil {
		t.Fatal(err)
	}
	firstPage, err := store.List(ctx, "acme", audit.Filter{Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	var exportBuf bytes.Buffer
	written, err := audit.WriteSignedExportNDJSON(ctx, store, "acme", audit.Filter{}, firstPage, &exportBuf, signer)
	if err != nil || written != 4 {
		t.Fatalf("WriteSignedExportNDJSON = (%d, %v), want (4, nil)", written, err)
	}
	rep, err := receipts.VerifyNDJSONAuditStream(bytes.NewReader(exportBuf.Bytes()), signer.PublicKey())
	if err != nil || !rep.Valid || !rep.SignatureValid || !rep.KeyPinned || rep.ChainedCount != 4 || rep.ChainHeadHash != headAcme.HeadHash {
		t.Fatalf("VerifyNDJSONAuditStream failed: report=%+v err=%v", rep, err)
	}

	// Filters: Since/Until, Action, ResourceKind, Query, PrincipalID, StatusCode.
	sinceRes, err := store.List(ctx, "acme", audit.Filter{
		Since: base.Add(time.Minute + 987654321*time.Nanosecond),
		Until: base.Add(2*time.Minute + 42*time.Nanosecond),
	})
	if err != nil || len(sinceRes.Events) != 2 || sinceRes.Events[0].ID != "ev-3" || sinceRes.Events[1].ID != "ev-2" {
		t.Fatalf("Since/Until filter = (%+v, %v)", sinceRes, err)
	}
	actionRes, err := store.List(ctx, "acme", audit.Filter{Action: "delete"})
	if err != nil || len(actionRes.Events) != 1 || actionRes.Events[0].ID != "ev-3" {
		t.Fatalf("Action filter = (%+v, %v)", actionRes, err)
	}
	kindRes, err := store.List(ctx, "acme", audit.Filter{ResourceKind: "budget"})
	if err != nil || len(kindRes.Events) != 2 {
		t.Fatalf("ResourceKind filter = (%+v, %v)", kindRes, err)
	}
	queryRes, err := store.List(ctx, "acme", audit.Filter{Query: "aiplex://acme/policy/strict"})
	if err != nil || len(queryRes.Events) != 1 || queryRes.Events[0].ID != "ev-2" {
		t.Fatalf("Query filter = (%+v, %v)", queryRes, err)
	}
	actorRes, err := store.List(ctx, "acme", audit.Filter{PrincipalID: "agent:planner"})
	if err != nil || len(actorRes.Events) != 1 || actorRes.Events[0].ID != "ev-1" {
		t.Fatalf("PrincipalID/ActorID filter = (%+v, %v)", actorRes, err)
	}
	statusRes, err := store.List(ctx, "acme", audit.Filter{StatusCode: 403})
	if err != nil || len(statusRes.Events) != 1 || statusRes.Events[0].ChainSeq != 4 {
		t.Fatalf("StatusCode filter = (%+v, %v)", statusRes, err)
	}

	// Invalid filters / malformed cursor must fail with audit.ErrInvalidFilter.
	for name, f := range map[string]audit.Filter{
		"bad base64 cursor": {Cursor: "%%%not-base64%%%"},
		"oversized cursor":  {Cursor: strings.Repeat("a", 1025)},
		"bad cursor doc id": {Cursor: audit.EncodeCursor(audit.Event{ID: "bad/id", Timestamp: base})},
		"negative limit":    {Limit: -1},
		"oversized limit":   {Limit: audit.MaxLimit + 1},
		"oversized query":   {Query: strings.Repeat("q", audit.MaxQueryLength+1)},
	} {
		if _, err := store.List(ctx, "acme", f); !errors.Is(err, audit.ErrInvalidFilter) {
			t.Fatalf("%s error = %v, want audit.ErrInvalidFilter", name, err)
		}
	}
}

func TestFirestoreAuditStoreWire(t *testing.T) {
	store, backend := auditWireFixture(t)
	aud := store.AuditStore()
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	exerciseFirestoreAuditStore(t, aud, base)

	backend.mu.Lock()
	defer backend.mu.Unlock()
	headDocs := 0
	eventDocs := 0
	for name, doc := range backend.documents {
		if !strings.Contains(name, "/audit_tenants/") {
			t.Fatalf("unexpected document outside audit_tenants: %s", name)
		}
		if strings.Contains(name, "acme") || strings.Contains(name, "beta") || strings.Contains(name, audit.PlatformAuditTenant) {
			t.Fatalf("raw tenant ID leaked into document path: %s", name)
		}
		if strings.Contains(name, "/audit_events/") {
			eventDocs++
			for _, reqField := range []string{"timestamp_ns", "event_json", "event_id", "tenant_id", "chain_seq", "principal_id", "action", "resource_kind", "resource_id", "decision", "request_id", "prev_hash", "hash"} {
				if doc.Fields[reqField] == nil {
					t.Fatalf("event doc %s missing required scalar/payload field %q", name, reqField)
				}
			}
			if _, ok := doc.Fields["timestamp_ns"].GetValueType().(*pb.Value_IntegerValue); !ok {
				t.Fatalf("timestamp_ns must be int64 IntegerValue, got %T", doc.Fields["timestamp_ns"].GetValueType())
			}
		} else {
			headDocs++
			for _, reqField := range []string{"tenant_id", "chain_seq", "head_hash", "event_count"} {
				if doc.Fields[reqField] == nil {
					t.Fatalf("head doc %s missing field %q", name, reqField)
				}
			}
		}
	}
	if headDocs != 3 || eventDocs != 6 {
		t.Fatalf("unexpected stored doc counts: heads=%d events=%d", headDocs, eventDocs)
	}
}

func TestFirestoreAuditStoreConcurrencyAndRetryWire(t *testing.T) {
	store, backend := auditWireFixture(t)
	backend.mu.Lock()
	backend.abortCommits = 2
	backend.mu.Unlock()

	aud := store.AuditStore()
	chs := aud.(audit.ChainHeadStore)
	ctx := context.Background()
	base := time.Date(2026, 12, 10, 13, 0, 0, 0, time.UTC)

	const workers = 10
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs <- aud.Append(ctx, audit.Event{
				ID:           fmt.Sprintf("conc-%02d", i),
				Timestamp:    base,
				TenantID:     "acme",
				PrincipalID:  "alice",
				Method:       http.MethodPost,
				Path:         "/api/v1/budgets",
				Action:       "create",
				ResourceKind: "budget",
				StatusCode:   201,
			})
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent append failed: %v", err)
		}
	}

	head, err := chs.ChainHead(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	if head.ChainSeq != workers || head.EventCount != workers {
		t.Fatalf("unexpected concurrent head: %+v", head)
	}

	signer, err := receipts.NewEphemeralEd25519Signer("conc-fs-k1")
	if err != nil {
		t.Fatal(err)
	}
	first, err := aud.List(ctx, "acme", audit.Filter{Limit: workers})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	written, err := audit.WriteSignedExportNDJSON(ctx, aud, "acme", audit.Filter{}, first, &buf, signer)
	if err != nil || written != workers {
		t.Fatalf("export = (%d, %v), want (%d, nil)", written, err, workers)
	}
	rep, err := receipts.VerifyNDJSONAuditStream(bytes.NewReader(buf.Bytes()), signer.PublicKey())
	if err != nil || !rep.Valid {
		t.Fatalf("concurrent VerifyNDJSONAuditStream failed: report=%+v err=%v", rep, err)
	}
}

func TestFirestoreAuditStoreSparseScanCapAndTruncationWire(t *testing.T) {
	store, backend := auditWireFixture(t)
	aud := store.AuditStore()
	ctx := context.Background()
	base := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)

	// Seed 10002 valid event documents for tenant "acme" so we exercise both
	// the 5000-row sparse scan cap (twice) and the 10,000-event signed export truncation cap.
	const total = 10002
	tenant := "acme"
	digest := quotaCoordinateDigest(tenant)
	docPrefix := fmt.Sprintf("projects/audit-test/databases/(default)/documents/audit_tenants/%s/audit_events/", digest)

	backend.mu.Lock()
	prevHash := audit.GenesisHash
	for i := 0; i < total; i++ {
		ev := audit.Event{
			ID:           fmt.Sprintf("event-%05d", i),
			Timestamp:    base,
			TenantID:     tenant,
			PrincipalID:  "alice",
			Method:       http.MethodPut,
			Path:         "/api/v1/budgets/ordinary",
			Action:       "upsert",
			ResourceKind: "budget",
			ResourceID:   "ordinary",
			StatusCode:   200,
			ChainSeq:     uint64(i + 1),
			PrevHash:     prevHash,
		}
		if i < 2 {
			ev.ResourceID = "needle"
		}
		payload, err := audit.CanonicalPayload(ev)
		if err != nil {
			backend.mu.Unlock()
			t.Fatal(err)
		}
		ev.EntryHash = audit.ComputeEntryHash(prevHash, ev.ChainSeq, payload)
		prevHash = ev.EntryHash
		raw, err := json.Marshal(ev)
		if err != nil {
			backend.mu.Unlock()
			t.Fatal(err)
		}
		now := timestamppb.Now()
		backend.documents[docPrefix+ev.ID] = &pb.Document{
			Name:       docPrefix + ev.ID,
			CreateTime: now,
			UpdateTime: now,
			Fields: map[string]*pb.Value{
				"event_id":      {ValueType: &pb.Value_StringValue{StringValue: ev.ID}},
				"tenant_id":     {ValueType: &pb.Value_StringValue{StringValue: ev.TenantID}},
				"timestamp_ns":  {ValueType: &pb.Value_IntegerValue{IntegerValue: ev.Timestamp.UnixNano()}},
				"chain_seq":     {ValueType: &pb.Value_IntegerValue{IntegerValue: int64(ev.ChainSeq)}},
				"principal_id":  {ValueType: &pb.Value_StringValue{StringValue: ev.PrincipalID}},
				"action":        {ValueType: &pb.Value_StringValue{StringValue: ev.Action}},
				"resource_kind": {ValueType: &pb.Value_StringValue{StringValue: ev.ResourceKind}},
				"resource_id":   {ValueType: &pb.Value_StringValue{StringValue: ev.ResourceID}},
				"decision":      {ValueType: &pb.Value_StringValue{StringValue: "allow"}},
				"request_id":    {ValueType: &pb.Value_StringValue{StringValue: ""}},
				"prev_hash":     {ValueType: &pb.Value_StringValue{StringValue: ev.PrevHash}},
				"hash":          {ValueType: &pb.Value_StringValue{StringValue: ev.EntryHash}},
				"status_code":   {ValueType: &pb.Value_IntegerValue{IntegerValue: 200}},
				"event_json":    {ValueType: &pb.Value_StringValue{StringValue: string(raw)}},
			},
		}
	}
	backend.mu.Unlock()

	f := audit.Filter{Query: "needle", Limit: 1}
	first, err := aud.List(ctx, tenant, f)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Events) != 0 || first.NextCursor == "" {
		t.Fatalf("5000-row scan cap must return empty resumable page, got %+v", first)
	}

	f.Cursor = first.NextCursor
	var ids []string
	for pages := 0; ; pages++ {
		if pages > 6 {
			t.Fatal("audit pagination did not terminate")
		}
		page, err := aud.List(ctx, tenant, f)
		if err != nil {
			t.Fatal(err)
		}
		for _, ev := range page.Events {
			ids = append(ids, ev.ID)
		}
		if page.NextCursor == "" {
			break
		}
		if page.NextCursor == f.Cursor {
			t.Fatal("cursor did not advance")
		}
		f.Cursor = page.NextCursor
	}
	if fmt.Sprint(ids) != "[event-00001 event-00000]" {
		t.Fatalf("sparse matches lost or duplicated across 5000-row scan cap: %v", ids)
	}

	// Verify signed NDJSON export emits signed ExportStatusTruncated when hitting MaxExportEvents.
	signer, err := receipts.NewEphemeralEd25519Signer("trunc-k1")
	if err != nil {
		t.Fatal(err)
	}
	unfilteredFirst, err := aud.List(ctx, tenant, audit.Filter{Limit: audit.MaxLimit})
	if err != nil {
		t.Fatal(err)
	}
	var truncBuf bytes.Buffer
	written, err := audit.WriteSignedExportNDJSON(ctx, aud, tenant, audit.Filter{}, unfilteredFirst, &truncBuf, signer)
	if err != nil || written != audit.MaxExportEvents {
		t.Fatalf("capped export = (%d, %v), want (%d, nil)", written, err, audit.MaxExportEvents)
	}
	lines := strings.Split(strings.TrimSpace(truncBuf.String()), "\n")
	if len(lines) != audit.MaxExportEvents+1 {
		t.Fatalf("expected %d lines, got %d", audit.MaxExportEvents+1, len(lines))
	}
	var tr audit.ExportTrailer
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &tr); err != nil {
		t.Fatal(err)
	}
	if tr.ExportStatus != audit.ExportStatusTruncated || tr.Events != audit.MaxExportEvents || tr.NextCursor == "" {
		t.Fatalf("unexpected truncated trailer: %+v", tr)
	}
	if sigValid, keyPinned, err := receipts.VerifyExportTrailer(tr, signer.PublicKey()); err != nil || !sigValid || !keyPinned {
		t.Fatalf("truncated trailer signature invalid: valid=%v pinned=%v err=%v", sigValid, keyPinned, err)
	}
	// Resuming from NextCursor completes the export with the final 2 events.
	remFirst, err := aud.List(ctx, tenant, audit.Filter{Limit: audit.MaxLimit, Cursor: tr.NextCursor})
	if err != nil {
		t.Fatal(err)
	}
	var remBuf bytes.Buffer
	remWritten, err := audit.WriteSignedExportNDJSON(ctx, aud, tenant, audit.Filter{Cursor: tr.NextCursor}, remFirst, &remBuf, signer)
	if err != nil || remWritten != 2 {
		t.Fatalf("resumed export = (%d, %v), want (2, nil)", remWritten, err)
	}
}

func TestFirestoreAuditStoreFailClosedErrorsWire(t *testing.T) {
	ctx := context.Background()

	// Nil FirestoreStore and unconfigured client fail closed.
	for name, s := range map[string]audit.Store{
		"nil store":        (*FirestoreStore)(nil).AuditStore(),
		"empty client":     (&FirestoreStore{}).AuditStore(),
		"nil typed struct": (*firestoreAuditStore)(nil),
	} {
		if err := s.Append(ctx, audit.Event{TenantID: "acme", Action: "create", ResourceKind: "budget"}); !errors.Is(err, audit.ErrStoreUnavailable) {
			t.Fatalf("%s Append = %v, want ErrStoreUnavailable", name, err)
		}
		if _, err := s.List(ctx, "acme", audit.Filter{}); !errors.Is(err, audit.ErrStoreUnavailable) {
			t.Fatalf("%s List = %v, want ErrStoreUnavailable", name, err)
		}
		if chs, ok := s.(audit.ChainHeadStore); ok {
			if _, err := chs.ChainHead(ctx, "acme"); !errors.Is(err, audit.ErrStoreUnavailable) {
				t.Fatalf("%s ChainHead = %v, want ErrStoreUnavailable", name, err)
			}
		}
	}

	store, backend := auditWireFixture(t)
	aud := store.AuditStore()
	chs := aud.(audit.ChainHeadStore)

	// Cancelled context fails closed.
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	if err := aud.Append(cancelCtx, audit.Event{ID: "c1", TenantID: "acme"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled Append = %v", err)
	}
	if _, err := aud.List(cancelCtx, "acme", audit.Filter{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled List = %v", err)
	}
	if _, err := chs.ChainHead(cancelCtx, "acme"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled ChainHead = %v", err)
	}

	// Propagates Firestore errors fail-closed.
	backend.mu.Lock()
	backend.forceReadErr = status.Error(codes.Unavailable, "firestore read down")
	backend.mu.Unlock()
	if _, err := chs.ChainHead(ctx, "acme"); err == nil {
		t.Fatal("expected ChainHead to fail closed on Firestore read error")
	}
	if err := aud.Append(ctx, audit.Event{ID: "f1", TenantID: "acme"}); err == nil {
		t.Fatal("expected Append to fail closed on Firestore read error")
	}
	backend.mu.Lock()
	backend.forceReadErr = nil
	backend.forceQueryErr = status.Error(codes.Unavailable, "firestore query down")
	backend.mu.Unlock()
	if _, err := aud.List(ctx, "acme", audit.Filter{}); err == nil {
		t.Fatal("expected List to fail closed on Firestore query error")
	}
	backend.mu.Lock()
	backend.forceQueryErr = nil
	backend.forceCommitErr = status.Error(codes.PermissionDenied, "commit denied")
	backend.mu.Unlock()
	if err := aud.Append(ctx, audit.Event{ID: "f2", TenantID: "acme"}); err == nil {
		t.Fatal("expected Append to fail closed on Firestore commit error")
	}
	backend.mu.Lock()
	backend.forceCommitErr = nil
	backend.mu.Unlock()

	// Append two valid events, then test tamper / corrupt JSON detection.
	base := time.Date(2026, 12, 10, 15, 0, 0, 111222333, time.UTC)
	for i := 1; i <= 2; i++ {
		if err := aud.Append(ctx, audit.Event{
			ID:           fmt.Sprintf("ok-%d", i),
			Timestamp:    base.Add(time.Duration(i) * time.Second),
			TenantID:     "acme",
			PrincipalID:  "alice",
			Method:       http.MethodPost,
			Path:         "/api/v1/budgets",
			Action:       "create",
			ResourceKind: "budget",
			ResourceID:   "b1",
			StatusCode:   201,
			Summary:      "original",
		}); err != nil {
			t.Fatal(err)
		}
	}

	digest := quotaCoordinateDigest("acme")
	doc1Name := fmt.Sprintf("projects/audit-test/databases/(default)/documents/audit_tenants/%s/audit_events/ok-1", digest)

	// 1) Tampering event_json summary with stale entry_hash is detected by VerifyNDJSONAuditStream.
	backend.mu.Lock()
	origDoc := proto.Clone(backend.documents[doc1Name]).(*pb.Document)
	tamperedJSON := strings.Replace(origDoc.Fields["event_json"].GetStringValue(), `"original"`, `"tampered"`, 1)
	backend.documents[doc1Name].Fields["event_json"] = &pb.Value{ValueType: &pb.Value_StringValue{StringValue: tamperedJSON}}
	backend.mu.Unlock()

	signer, err := receipts.NewEphemeralEd25519Signer("tamper-k1")
	if err != nil {
		t.Fatal(err)
	}
	tamperedFirst, err := aud.List(ctx, "acme", audit.Filter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	var tBuf bytes.Buffer
	if _, err := audit.WriteSignedExportNDJSON(ctx, aud, "acme", audit.Filter{}, tamperedFirst, &tBuf, signer); err != nil {
		t.Fatal(err)
	}
	tRep, err := receipts.VerifyNDJSONAuditStream(bytes.NewReader(tBuf.Bytes()), signer.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	if tRep.Valid || len(tRep.BrokenLinks) == 0 {
		t.Fatalf("expected BrokenLinks for tampered Firestore event_json, got %+v", tRep)
	}

	// 2) Corrupt event_json fails List closed.
	backend.mu.Lock()
	backend.documents[doc1Name].Fields["event_json"] = &pb.Value{ValueType: &pb.Value_StringValue{StringValue: "{corrupt-json"}}
	backend.mu.Unlock()
	if _, err := aud.List(ctx, "acme", audit.Filter{}); err == nil {
		t.Fatal("expected List to fail closed on corrupt event_json")
	}

	// 3) Cross-tenant event_json inside acme collection fails List closed.
	backend.mu.Lock()
	foreignJSON := strings.Replace(origDoc.Fields["event_json"].GetStringValue(), `"acme"`, `"evil"`, 1)
	backend.documents[doc1Name].Fields["event_json"] = &pb.Value{ValueType: &pb.Value_StringValue{StringValue: foreignJSON}}
	backend.mu.Unlock()
	if _, err := aud.List(ctx, "acme", audit.Filter{}); err == nil {
		t.Fatal("expected List to fail closed on cross-tenant event_json")
	}

	// 4) Missing event_json falls back safely to scalar fields when tenant matches.
	backend.mu.Lock()
	backend.documents[doc1Name] = proto.Clone(origDoc).(*pb.Document)
	backend.documents[doc1Name].Fields["event_json"] = &pb.Value{ValueType: &pb.Value_StringValue{StringValue: ""}}
	backend.mu.Unlock()
	fallbackPage, err := aud.List(ctx, "acme", audit.Filter{Limit: 10})
	if err != nil || len(fallbackPage.Events) != 2 || fallbackPage.Events[1].ID != "ok-1" {
		t.Fatalf("scalar fallback List = (%+v, %v)", fallbackPage, err)
	}
}

func TestFirestoreAuditStoreEmulator(t *testing.T) {
	skipWithoutEmulator(t)
	projectID := fmt.Sprintf("audit-emu-%d", time.Now().UnixNano())
	store, err := NewFirestoreStore(projectID, "")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	base := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	exerciseFirestoreAuditStore(t, store.AuditStore(), base)

	// Reopen a fresh store client against the same project and verify durability + chain continuation.
	reopened, err := NewFirestoreStore(projectID, "")
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()

	ctx := context.Background()
	aud2 := reopened.AuditStore()
	chs2 := aud2.(audit.ChainHeadStore)
	headBefore, err := chs2.ChainHead(ctx, "acme")
	if err != nil || headBefore.ChainSeq != 4 || headBefore.EventCount != 4 {
		t.Fatalf("reopened ChainHead(acme) = (%+v, %v), want seq=4 count=4", headBefore, err)
	}
	if err := aud2.Append(ctx, audit.Event{
		ID:           "ev-after-reopen",
		Timestamp:    base.Add(5*time.Minute + 777777777*time.Nanosecond),
		TenantID:     "acme",
		PrincipalID:  "alice",
		Method:       http.MethodPut,
		Path:         "/api/v1/budgets/monthly",
		Action:       "upsert",
		ResourceKind: "budget",
		ResourceID:   "monthly",
		StatusCode:   200,
	}); err != nil {
		t.Fatalf("append after reopen: %v", err)
	}
	headAfter, err := chs2.ChainHead(ctx, "acme")
	if err != nil || headAfter.ChainSeq != 5 || headAfter.EventCount != 5 {
		t.Fatalf("ChainHead after reopen append = (%+v, %v)", headAfter, err)
	}
	signer, err := receipts.NewEphemeralEd25519Signer("emu-k1")
	if err != nil {
		t.Fatal(err)
	}
	firstPage, err := aud2.List(ctx, "acme", audit.Filter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	written, err := audit.WriteSignedExportNDJSON(ctx, aud2, "acme", audit.Filter{}, firstPage, &buf, signer)
	if err != nil || written != 5 {
		t.Fatalf("emulator export = (%d, %v), want (5, nil)", written, err)
	}
	rep, err := receipts.VerifyNDJSONAuditStream(bytes.NewReader(buf.Bytes()), signer.PublicKey())
	if err != nil || !rep.Valid || rep.ChainedCount != 5 || rep.ChainHeadHash != headAfter.HeadHash {
		t.Fatalf("emulator VerifyNDJSONAuditStream failed: report=%+v err=%v", rep, err)
	}
}

func TestFirestoreAuditAppendAllWire(t *testing.T) {
	store, backend := auditWireFixture(t)
	aud := store.AuditStore()
	batch := []audit.Event{
		{ID: "one", TenantID: "acme", Action: "create", ResourceKind: "budget", StatusCode: 201},
		{ID: "two", TenantID: "beta", Action: "create", ResourceKind: "budget", StatusCode: 201},
		{ID: "three", TenantID: "acme", Action: "delete", ResourceKind: "budget", StatusCode: 204},
	}
	requireHeads := func(step string, acme, beta uint64) {
		t.Helper()
		for tenant, want := range map[string]uint64{"acme": acme, "beta": beta} {
			head, err := aud.(audit.ChainHeadStore).ChainHead(t.Context(), tenant)
			if err != nil || head.ChainSeq != want || head.EventCount != want {
				t.Fatalf("%s: head of %s = %+v, %v; want %d events", step, tenant, head, err, want)
			}
		}
	}
	appendAll := aud.(audit.BatchStore).AppendAll

	// A whole batch meets the condition of one commit, so contention repeats it whole.
	backend.mu.Lock()
	backend.abortCommits = 1
	backend.mu.Unlock()
	if err := appendAll(t.Context(), batch); err != nil {
		t.Fatal(err)
	}
	requireHeads("first call", 2, 1)

	if err := appendAll(t.Context(), batch); err != nil {
		t.Fatalf("a batch that is already stored: %v", err)
	}
	requireHeads("repeated call", 2, 1)

	bad := []audit.Event{{ID: "four", TenantID: "acme"}, {ID: "a/b", TenantID: "acme"}}
	if err := appendAll(t.Context(), bad); !errors.Is(err, audit.ErrRejected) {
		t.Fatalf("err = %v, want ErrRejected", err)
	}
	requireHeads("rejected batch", 2, 1)

	backend.mu.Lock()
	backend.forceCommitErr = status.Error(codes.InvalidArgument, "document too large")
	backend.mu.Unlock()
	if err := appendAll(t.Context(), bad[:1]); !errors.Is(err, audit.ErrRejected) {
		t.Fatalf("err = %v, want ErrRejected", err)
	}
}
