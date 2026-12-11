package registry

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"cloud.google.com/go/firestore"
	pb "cloud.google.com/go/firestore/apiv1/firestorepb"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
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

// ledgerWireServer evaluates the real SDK's Commit, BatchGet and RunQuery
// wire requests (filters, orders, StartAfter cursors, limits) for the usage
// ledger without an emulator, in the style of the query cohesion fixture.
type ledgerWireServer struct {
	pb.UnimplementedFirestoreServer
	mu        sync.Mutex
	documents map[string]*pb.Document
	queries   int
	// transactionWrites counts documents overwritten by a transaction.
	transactionWrites int
}

func (s *ledgerWireServer) BeginTransaction(context.Context, *pb.BeginTransactionRequest) (*pb.BeginTransactionResponse, error) {
	return &pb.BeginTransactionResponse{Transaction: []byte("tx")}, nil
}

func (s *ledgerWireServer) Rollback(context.Context, *pb.RollbackRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (s *ledgerWireServer) Commit(_ context.Context, r *pb.CommitRequest) (*pb.CommitResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := timestamppb.Now()
	out := &pb.CommitResponse{CommitTime: now}
	for _, write := range r.Writes {
		doc := write.GetUpdate()
		if doc == nil {
			return nil, status.Error(codes.InvalidArgument, "ledger writes are creates only")
		}
		if len(r.Transaction) > 0 {
			// A transactional overwrite (cost backfill): the document must exist.
			if s.documents[doc.Name] == nil {
				return nil, status.Error(codes.NotFound, "document missing")
			}
			stored := proto.Clone(doc).(*pb.Document)
			stored.CreateTime, stored.UpdateTime = s.documents[doc.Name].CreateTime, now
			s.documents[doc.Name] = stored
			s.transactionWrites++
			out.WriteResults = append(out.WriteResults, &pb.WriteResult{UpdateTime: now})
			continue
		}
		if exists, ok := write.GetCurrentDocument().GetConditionType().(*pb.Precondition_Exists); !ok || exists.Exists {
			return nil, status.Error(codes.InvalidArgument, "ledger appends must be create-only")
		}
		if s.documents[doc.Name] != nil {
			return nil, status.Error(codes.AlreadyExists, "document exists")
		}
		stored := proto.Clone(doc).(*pb.Document)
		stored.CreateTime, stored.UpdateTime = now, now
		s.documents[doc.Name] = stored
		out.WriteResults = append(out.WriteResults, &pb.WriteResult{UpdateTime: now})
	}
	return out, nil
}

func (s *ledgerWireServer) BatchGetDocuments(r *pb.BatchGetDocumentsRequest, stream pb.Firestore_BatchGetDocumentsServer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, name := range r.Documents {
		out := &pb.BatchGetDocumentsResponse{ReadTime: timestamppb.Now()}
		if doc := s.documents[name]; doc != nil {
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

func ledgerWireMatch(doc *pb.Document, filter *pb.StructuredQuery_Filter) (bool, error) {
	if filter == nil {
		return true, nil
	}
	if composite := filter.GetCompositeFilter(); composite != nil {
		for _, child := range composite.Filters {
			ok, err := ledgerWireMatch(doc, child)
			if err != nil || !ok {
				return false, err
			}
		}
		return true, nil
	}
	field := filter.GetFieldFilter()
	if field == nil {
		return false, fmt.Errorf("unsupported filter")
	}
	value := wireField(doc, field.Field.FieldPath)
	if value == nil {
		return false, status.Errorf(codes.InvalidArgument, "filter field %q absent", field.Field.FieldPath)
	}
	c := wireCompare(value, field.Value)
	switch field.Op {
	case pb.StructuredQuery_FieldFilter_GREATER_THAN_OR_EQUAL:
		return c >= 0, nil
	case pb.StructuredQuery_FieldFilter_LESS_THAN:
		return c < 0, nil
	}
	return false, fmt.Errorf("unsupported comparison %v", field.Op)
}

func (s *ledgerWireServer) RunQuery(r *pb.RunQueryRequest, stream pb.Firestore_RunQueryServer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.queries++
	q := r.GetStructuredQuery()
	if q == nil || len(q.From) != 1 || q.From[0].AllDescendants {
		return status.Error(codes.InvalidArgument, "one tenant collection required")
	}
	prefix := r.Parent + "/" + q.From[0].CollectionId + "/"
	var docs []*pb.Document
	for name, doc := range s.documents {
		if !strings.HasPrefix(name, prefix) || strings.Contains(strings.TrimPrefix(name, prefix), "/") {
			continue
		}
		ok, err := ledgerWireMatch(doc, q.Where)
		if err != nil {
			return err
		}
		if ok {
			docs = append(docs, doc)
		}
	}
	compare := func(doc *pb.Document, values []*pb.Value) int {
		for i, order := range q.OrderBy {
			if i >= len(values) {
				break
			}
			c := wireCompare(wireField(doc, order.Field.FieldPath), values[i])
			if order.Direction == pb.StructuredQuery_DESCENDING {
				c = -c
			}
			if c != 0 {
				return c
			}
		}
		return 0
	}
	sort.Slice(docs, func(i, j int) bool {
		values := []*pb.Value{}
		for _, order := range q.OrderBy {
			values = append(values, wireField(docs[j], order.Field.FieldPath))
		}
		return compare(docs[i], values) < 0
	})
	if cursor := q.StartAt; cursor != nil {
		kept := docs[:0]
		for _, doc := range docs {
			c := compare(doc, cursor.Values)
			if c > 0 || (c == 0 && cursor.Before) {
				kept = append(kept, doc)
			}
		}
		docs = kept
	}
	if q.Limit != nil && int(q.Limit.Value) < len(docs) {
		docs = docs[:q.Limit.Value]
	}
	for _, doc := range docs {
		if err := stream.Send(&pb.RunQueryResponse{Document: doc, ReadTime: timestamppb.Now()}); err != nil {
			return err
		}
	}
	return nil
}

func ledgerWireFixture(t *testing.T) (*FirestoreStore, *ledgerWireServer) {
	t.Helper()
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	backend := &ledgerWireServer{documents: map[string]*pb.Document{}}
	pb.RegisterFirestoreServer(server, backend)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient("passthrough:///ledger-wire", grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	client, err := firestore.NewClient(context.Background(), "ledger-test", option.WithGRPCConn(conn), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return &FirestoreStore{client: client, projectID: "ledger-test"}, backend
}

func ledgerRecord(tenant, id string, at time.Time) usageledger.Record {
	return usageledger.Record{ID: id, TenantID: tenant, StartedAt: at, FinishedAt: at.Add(time.Second), Plane: usageledger.PlaneLLM, Provider: "google", ModelID: "m", PrincipalID: "alice", Status: usageledger.StatusOK, Source: usageledger.SourceManaged, Requests: 1, Usage: &usageledger.Usage{InputTokens: usageledger.Int64(7)}, Cost: usageledger.Cost{Basis: usageledger.BasisSettled, Currency: "USD", Amount: "123456789012345678901234567890", Scale: 18}}
}

func exerciseUsageLedgerStore(t *testing.T, store usageledger.Store, now time.Time) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for i := 0; i < 7; i++ {
		id := fmt.Sprintf("r%d", i)
		// Pairs share a timestamp to exercise the (started_at, id) cursor.
		rec := ledgerRecord("tenant-a", id, now.Add(-time.Duration(10-i/2)*time.Minute))
		if i == 3 {
			rec.RequestID, rec.ClientRequestID, rec.TraceID = "req-3", "by-3", "0af7651916cd43dd8448eb211c80319c"
		}
		if err := store.Append(ctx, rec); err != nil {
			t.Fatal(err)
		}
	}
	foreign := ledgerRecord("tenant-b", "foreign", now.Add(-time.Minute))
	foreign.RequestID, foreign.ClientRequestID, foreign.TraceID = "req-3", "by-3", "0af7651916cd43dd8448eb211c80319c"
	if err := store.Append(ctx, foreign); err != nil {
		t.Fatal(err)
	}
	if err := store.Append(ctx, ledgerRecord("tenant-a", "r0", now)); !errors.Is(err, usageledger.ErrConflict) {
		t.Fatalf("duplicate append must conflict: %v", err)
	}
	if err := store.Append(ctx, usageledger.Record{ID: "bad", TenantID: "tenant-a"}); !errors.Is(err, usageledger.ErrInvalid) {
		t.Fatalf("invalid record stored: %v", err)
	}
	got, err := store.Get(ctx, "tenant-a", "r3")
	if err != nil || got.Cost.Amount != "123456789012345678901234567890" || got.Usage == nil || *got.Usage.InputTokens != 7 || got.Usage.OutputTokens != nil {
		t.Fatalf("exact roundtrip: %+v %v", got, err)
	}
	if _, err := store.Get(ctx, "tenant-b", "r3"); !errors.Is(err, usageledger.ErrNotFound) {
		t.Fatalf("cross-tenant read: %v", err)
	}
	var listed []string
	cursor := ""
	for {
		page, err := store.List(ctx, "tenant-a", usageledger.Query{Limit: 3, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range page.Records {
			if r.TenantID != "tenant-a" {
				t.Fatal("foreign tenant listed")
			}
			listed = append(listed, r.ID)
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	if strings.Join(listed, ",") != "r6,r5,r4,r3,r2,r1,r0" {
		t.Fatalf("newest-first paging: %v", listed)
	}
	page, err := store.List(ctx, "tenant-a", usageledger.Query{Filter: usageledger.Filter{Since: now.Add(-9 * time.Minute), Until: now.Add(-7*time.Minute - time.Second), Visibility: []string{"alice"}}})
	if err != nil || len(page.Records) != 4 {
		t.Fatalf("window filter: %+v %v", page.Records, err)
	}
	page, _ = store.List(ctx, "tenant-a", usageledger.Query{Filter: usageledger.Filter{Visibility: []string{"mallory"}}})
	if len(page.Records) != 0 {
		t.Fatal("visibility ignored")
	}
	// The correlation filters find one call, in this tenant only, and are
	// narrowed by visibility like every other filter.
	for name, f := range map[string]usageledger.Filter{
		"client_request_id": {ClientRequestID: "by-3"},
		"request_id":        {RequestID: "req-3"},
		"trace_id":          {TraceID: "0af7651916cd43dd8448eb211c80319c"},
	} {
		page, err = store.List(ctx, "tenant-a", usageledger.Query{Filter: f})
		if err != nil || len(page.Records) != 1 || page.Records[0].ID != "r3" || page.Records[0].TenantID != "tenant-a" {
			t.Fatalf("%s filter: %+v %v", name, page.Records, err)
		}
		f.Visibility = []string{"mallory"}
		if page, _ = store.List(ctx, "tenant-a", usageledger.Query{Filter: f}); len(page.Records) != 0 {
			t.Fatalf("%s filter ignored visibility", name)
		}
	}
	if page, _ = store.List(ctx, "tenant-a", usageledger.Query{Filter: usageledger.Filter{ClientRequestID: "by"}}); len(page.Records) != 0 {
		t.Fatal("client_request_id matched a prefix")
	}
}

func TestUsageLedgerFirestoreWire(t *testing.T) {
	store, backend := ledgerWireFixture(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	ledger := store.UsageLedger(time.Hour)
	exerciseUsageLedgerStore(t, ledger, now)
	backend.mu.Lock()
	for name := range backend.documents {
		if !strings.Contains(name, "/usage_ledger_tenants/") || !strings.Contains(name, "/usage_ledger_records/") || strings.Contains(name, "tenant-a") {
			t.Errorf("ledger document outside the digest-keyed tenant layout: %s", name)
		}
	}
	backend.mu.Unlock()
	// Records older than retention are neither listed nor readable.
	if err := ledger.Append(context.Background(), ledgerRecord("tenant-a", "ancient", now.Add(-2*time.Hour))); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Get(context.Background(), "tenant-a", "ancient"); !errors.Is(err, usageledger.ErrNotFound) {
		t.Fatalf("expired record readable: %v", err)
	}
	page, _ := ledger.List(context.Background(), "tenant-a", usageledger.Query{Limit: usageledger.MaxLimit})
	for _, r := range page.Records {
		if r.ID == "ancient" {
			t.Fatal("expired record listed")
		}
	}
}

// A sparse filter crosses query batches (StartAfter on the last scanned
// document) and reaches the oldest matching record.
func TestUsageLedgerFirestoreScansAcrossBatches(t *testing.T) {
	store, backend := ledgerWireFixture(t)
	ledger := store.UsageLedger(time.Hour)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	target := ledgerRecord("tenant-c", "target", now.Add(-30*time.Minute))
	target.PrincipalID = "needle"
	if err := ledger.Append(ctx, target); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < usageLedgerBatch+20; i++ {
		if err := ledger.Append(ctx, ledgerRecord("tenant-c", fmt.Sprintf("bulk-%04d", i), now.Add(-time.Duration(i)*time.Second))); err != nil {
			t.Fatal(err)
		}
	}
	backend.mu.Lock()
	before := backend.queries
	backend.mu.Unlock()
	page, err := ledger.List(ctx, "tenant-c", usageledger.Query{Filter: usageledger.Filter{PrincipalID: "needle"}})
	if err != nil || len(page.Records) != 1 || page.Records[0].ID != "target" || page.NextCursor != "" {
		t.Fatalf("sparse scan: %+v %v", page, err)
	}
	backend.mu.Lock()
	defer backend.mu.Unlock()
	if backend.queries-before < 2 {
		t.Fatalf("expected a second batch query, got %d", backend.queries-before)
	}
}

func TestUsageLedgerFirestoreRejectsForeignStoredRecord(t *testing.T) {
	doc, err := usageLedgerDocument(ledgerRecord("tenant-a", "r", time.Now()), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := usageLedgerFromDoc(doc, "tenant-b"); err == nil {
		t.Fatal("record from another tenant accepted")
	}
	doc.Record = "not json"
	if _, err := usageLedgerFromDoc(doc, "tenant-a"); err == nil {
		t.Fatal("malformed stored record accepted")
	}
}

func TestUsageLedgerFirestoreEmulator(t *testing.T) {
	skipWithoutEmulator(t)
	store, err := NewFirestoreStore(fmt.Sprintf("ledger-%d", time.Now().UnixNano()), "")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	exerciseUsageLedgerStore(t, store.UsageLedger(time.Hour), time.Now().UTC().Truncate(time.Millisecond))
}

// exerciseBackfill checks back-estimation against a store: only unknown costs
// are filled, a price outside its window never applies, the original record
// facts stay, and a second run changes nothing.
func exerciseBackfill(t *testing.T, store usageledger.Store, now time.Time) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	unknown := func(id string, at time.Time, mutate func(*usageledger.Record)) {
		r := ledgerRecord("tenant-bf", id, at)
		r.Cost = usageledger.UnknownCost()
		r.Usage = &usageledger.Usage{InputTokens: usageledger.Int64(1000), OutputTokens: usageledger.Int64(100)}
		if mutate != nil {
			mutate(&r)
		}
		if err := store.Append(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	unknown("old", now.Add(-48*time.Hour), nil)                                                                           // before the price window
	unknown("in-window-a", now.Add(-10*time.Hour), nil)                                                                   // priced
	unknown("in-window-b", now.Add(-9*time.Hour), nil)                                                                    // priced
	unknown("no-usage", now.Add(-8*time.Hour), func(r *usageledger.Record) { r.Usage = nil })                             // nothing to price
	unknown("bounded", now.Add(-7*time.Hour), func(r *usageledger.Record) { r.UsageBound = usageledger.UsageLowerBound }) // counters not final
	unknown("other-model", now.Add(-6*time.Hour), func(r *usageledger.Record) { r.ModelID = "unpriced" })                 // no price for it
	unknown("missing-output", now.Add(-5*time.Hour), func(r *usageledger.Record) { r.Usage.OutputTokens = nil })          // priced meter unknown
	settled := ledgerRecord("tenant-bf", "settled", now.Add(-4*time.Hour))                                                // never overwritten
	if err := store.Append(ctx, settled); err != nil {
		t.Fatal(err)
	}
	from := now.Add(-24 * time.Hour)
	price := usageledger.Price{ID: "p", ModelID: "m", Currency: "USD", Scale: 6, EffectiveFrom: &from, Meters: map[string]usageledger.Rational{
		usageledger.MeterInput: {Numerator: 1, Denominator: 4}, usageledger.MeterOutput: {Numerator: 1, Denominator: 1}}}
	prices := []usageledger.Price{price}
	// Dry run: counts and totals, no writes.
	dry, err := usageledger.Backfill(ctx, store, "tenant-bf", prices, usageledger.BackfillQuery{DryRun: true}, now)
	if err != nil || !dry.DryRun || dry.Scanned != 7 || dry.Eligible != 2 || dry.Updated != 0 || dry.Skipped.UsageNotFinal != 2 || dry.Skipped.NoPrice != 3 {
		t.Fatalf("dry run: %+v %v", dry, err)
	}
	// 1000*0.25 + 100*1 = 350 micro-USD each, two records: 700.
	if len(dry.Totals) != 1 || dry.Totals[0].Currency != "USD" || dry.Totals[0].Amount != "700" || dry.Totals[0].Records != 2 {
		t.Fatalf("dry totals: %+v", dry.Totals)
	}
	got, _ := store.Get(ctx, "tenant-bf", "in-window-a")
	if got.Cost.Basis != usageledger.BasisUnknown {
		t.Fatalf("dry run wrote: %+v", got.Cost)
	}
	// Bounded batches with a cursor.
	var updated int64
	cursor := ""
	for pages := 0; pages < 10; pages++ {
		res, err := usageledger.Backfill(ctx, store, "tenant-bf", prices, usageledger.BackfillQuery{Limit: 2, Cursor: cursor}, now)
		if err != nil {
			t.Fatal(err)
		}
		updated += res.Updated
		if res.NextCursor == "" {
			break
		}
		cursor = res.NextCursor
	}
	if updated != 2 {
		t.Fatalf("updated %d", updated)
	}
	a, _ := store.Get(ctx, "tenant-bf", "in-window-a")
	if a.Cost.Basis != usageledger.BasisEstimated || a.Cost.Amount != "350" || a.Cost.PriceID != "p" || a.Cost.BackfilledAt == nil || a.Cost.Currency != "USD" || a.Usage == nil || *a.Usage.InputTokens != 1000 {
		t.Fatalf("backfilled record: %+v", a)
	}
	for _, id := range []string{"old", "no-usage", "bounded", "other-model", "missing-output"} {
		r, _ := store.Get(ctx, "tenant-bf", id)
		if r.Cost.Basis != usageledger.BasisUnknown || r.Cost.BackfilledAt != nil {
			t.Errorf("%s must stay unknown: %+v", id, r.Cost)
		}
	}
	s2, _ := store.Get(ctx, "tenant-bf", "settled")
	if s2.Cost.Basis != usageledger.BasisSettled || s2.Cost.Amount != settled.Cost.Amount {
		t.Fatalf("settled cost changed: %+v", s2.Cost)
	}
	// Idempotent: nothing left to do, and no writes.
	again, err := usageledger.Backfill(ctx, store, "tenant-bf", prices, usageledger.BackfillQuery{}, now.Add(time.Hour))
	if err != nil || again.Updated != 0 || again.Eligible != 0 {
		t.Fatalf("second run: %+v %v", again, err)
	}
	if a2, _ := store.Get(ctx, "tenant-bf", "in-window-a"); !a2.Cost.BackfilledAt.Equal(*a.Cost.BackfilledAt) {
		t.Fatal("a second run changed backfilled_at")
	}
	// Another tenant's records are never touched.
	if err := store.Append(ctx, func() usageledger.Record {
		r := ledgerRecord("tenant-other", "x", now.Add(-time.Hour))
		r.Cost = usageledger.UnknownCost()
		return r
	}()); err != nil {
		t.Fatal(err)
	}
	if _, err := usageledger.Backfill(ctx, store, "tenant-bf", prices, usageledger.BackfillQuery{}, now); err != nil {
		t.Fatal(err)
	}
	if x, _ := store.Get(ctx, "tenant-other", "x"); x.Cost.Basis != usageledger.BasisUnknown {
		t.Fatal("another tenant's record was backfilled")
	}
	if _, err := usageledger.Backfill(ctx, store, "tenant-bf", prices, usageledger.BackfillQuery{Limit: usageledger.MaxBackfillBatch + 1}, now); err == nil {
		t.Fatal("an unbounded batch must be refused")
	}
}

func TestUsageLedgerBackfillMemory(t *testing.T) {
	exerciseBackfill(t, usageledger.NewMemoryStore(), time.Now().UTC().Truncate(time.Millisecond))
}

func TestUsageLedgerBackfillFirestoreWire(t *testing.T) {
	store, backend := ledgerWireFixture(t)
	exerciseBackfill(t, store.UsageLedger(7*24*time.Hour), time.Now().UTC().Truncate(time.Millisecond))
	backend.mu.Lock()
	defer backend.mu.Unlock()
	if backend.transactionWrites != 2 {
		t.Fatalf("expected exactly two transactional overwrites, got %d", backend.transactionWrites)
	}
}

func TestUsageLedgerBackfillFirestoreEmulator(t *testing.T) {
	skipWithoutEmulator(t)
	store, err := NewFirestoreStore(fmt.Sprintf("ledger-bf-%d", time.Now().UnixNano()), "")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	exerciseBackfill(t, store.UsageLedger(7*24*time.Hour), time.Now().UTC().Truncate(time.Millisecond))
}

func TestUsageLedgerMemoryStoreMatchesContract(t *testing.T) {
	exerciseUsageLedgerStore(t, usageledger.NewMemoryStore(usageledger.WithRetention(time.Hour)), time.Now().UTC().Truncate(time.Millisecond))
}

func TestUsageLedgerFirestoreFinOpsDimensions(t *testing.T) {
	store, _ := ledgerWireFixture(t)
	ledger := store.UsageLedger(time.Hour)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)

	known := ledgerRecord("tenant-fin", "fin-known", now.Add(-2*time.Minute))
	known.BillingTier = usageledger.BillingTier3PPAYG
	known.WorkflowLoop = usageledger.WorkflowLoopOuter
	known.ActorOrigin = usageledger.ActorOriginAgent
	known.GrossCostUSD = "0.250000"
	known.NetCostUSD = "0.200000"
	known.DiscountID = "ent-20"
	known.DiscountPct = "20"
	known.Productivity = &usageledger.ProductivityMetrics{
		ToolCallsAccepted: usageledger.Int64(2),
		ToolCallsModified: usageledger.Int64(1),
		PRCorrelationID:   "org/repo#77",
		PRState:           usageledger.PRStateOpen,
	}

	legacy := ledgerRecord("tenant-fin", "fin-legacy", now.Add(-time.Minute))

	for _, rec := range []usageledger.Record{known, legacy} {
		if err := ledger.Append(ctx, rec); err != nil {
			t.Fatalf("append %s: %v", rec.ID, err)
		}
	}

	got, err := ledger.Get(ctx, "tenant-fin", "fin-known")
	if err != nil {
		t.Fatalf("get fin-known: %v", err)
	}
	if got.BillingTier != usageledger.BillingTier3PPAYG || got.WorkflowLoop != usageledger.WorkflowLoopOuter ||
		got.ActorOrigin != usageledger.ActorOriginAgent || got.GrossCostUSD != "0.250000" || got.NetCostUSD != "0.200000" ||
		got.DiscountID != "ent-20" || got.DiscountPct != "20" ||
		got.Productivity == nil || got.Productivity.ToolCallsAccepted == nil || *got.Productivity.ToolCallsAccepted != 2 ||
		got.Productivity.PRCorrelationID != "org/repo#77" || got.Productivity.PRState != usageledger.PRStateOpen {
		t.Fatalf("firestore FinOps roundtrip mismatch: %+v", got)
	}

	pageKnown, err := ledger.List(ctx, "tenant-fin", usageledger.Query{
		Filter: usageledger.Filter{
			BillingTier:  usageledger.BillingTier3PPAYG,
			WorkflowLoop: usageledger.WorkflowLoopOuter,
			ActorOrigin:  usageledger.ActorOriginAgent,
		},
	})
	if err != nil || len(pageKnown.Records) != 1 || pageKnown.Records[0].ID != "fin-known" {
		t.Fatalf("firestore FinOps filter mismatch: %+v err=%v", pageKnown, err)
	}

	pageUnknown, err := ledger.List(ctx, "tenant-fin", usageledger.Query{
		Filter: usageledger.Filter{
			BillingTier:  usageledger.BillingTierUnknown,
			WorkflowLoop: usageledger.WorkflowLoopUnknown,
			ActorOrigin:  usageledger.ActorOriginUnknown,
		},
	})
	if err != nil || len(pageUnknown.Records) != 1 || pageUnknown.Records[0].ID != "fin-legacy" {
		t.Fatalf("firestore FinOps unknown filter mismatch: %+v err=%v", pageUnknown, err)
	}
}
