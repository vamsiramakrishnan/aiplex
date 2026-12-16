package registry

import (
	"context"
	"math"
	"net"
	"testing"
	"time"

	"cloud.google.com/go/firestore"
	pb "cloud.google.com/go/firestore/apiv1/firestorepb"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type parityWireServer struct {
	*queryWireServer
	directCommits int
}

func (s *parityWireServer) BatchGetDocuments(r *pb.BatchGetDocumentsRequest, stream pb.Firestore_BatchGetDocumentsServer) error {
	if len(r.GetTransaction()) > 0 {
		return s.quotaWireServer.BatchGetDocuments(r, stream)
	}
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

func (s *parityWireServer) Commit(ctx context.Context, r *pb.CommitRequest) (*pb.CommitResponse, error) {
	if len(r.Transaction) > 0 {
		return s.quotaWireServer.Commit(ctx, r)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.directCommits++
	if s.commitFailure != codes.OK {
		return nil, status.Error(s.commitFailure, "fixture commit denied")
	}
	if s.abortCommits > 0 {
		s.abortCommits--
		return nil, status.Error(codes.Aborted, "fixture contention")
	}
	now := timestamppb.Now()
	resp := &pb.CommitResponse{CommitTime: now}
	for _, write := range r.Writes {
		if doc := write.GetUpdate(); doc != nil {
			if write.CurrentDocument != nil {
				if exists, ok := write.CurrentDocument.ConditionType.(*pb.Precondition_Exists); ok && (s.documents[doc.Name] != nil) != exists.Exists {
					return nil, status.Error(codes.AlreadyExists, "document already exists")
				}
			}
			stored := proto.Clone(doc).(*pb.Document)
			stored.CreateTime = now
			stored.UpdateTime = now
			s.documents[doc.Name] = stored
		}
		resp.WriteResults = append(resp.WriteResults, &pb.WriteResult{UpdateTime: now})
	}
	return resp, nil
}

func parityWireFixture(t *testing.T) (*FirestoreStore, *parityWireServer) {
	t.Helper()
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	backend := &parityWireServer{
		queryWireServer: &queryWireServer{
			quotaWireServer: &quotaWireServer{
				documents:    map[string]*pb.Document{},
				transactions: map[string]quotaWireTransaction{},
			},
		},
	}
	pb.RegisterFirestoreServer(server, backend)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient("passthrough:///parity-wire", grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	client, err := firestore.NewClient(context.Background(), "query-test", option.WithGRPCConn(conn), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return &FirestoreStore{client: client, projectID: "query-test"}, backend
}

func TestMemoryStore_ListExecutionRunsAndEventsSortedBeforeLimit(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	runs := []models.ExecutionRun{
		{RunID: "run-oldest", TenantID: "t1", AgentID: "a1", StartedAt: base},
		{RunID: "run-mid", TenantID: "t1", AgentID: "a1", StartedAt: base.Add(time.Minute)},
		{RunID: "run-tie-a", TenantID: "t1", AgentID: "a1", StartedAt: base.Add(2 * time.Minute)},
		{RunID: "run-tie-b", TenantID: "t1", AgentID: "a1", StartedAt: base.Add(2 * time.Minute)},
		{RunID: "run-newest", TenantID: "t1", AgentID: "a1", StartedAt: base.Add(3 * time.Minute)},
		{RunID: "run-other-tenant", TenantID: "t2", AgentID: "a1", StartedAt: base.Add(4 * time.Minute)},
	}
	for i := range runs {
		if err := store.UpsertExecutionRun(ctx, &runs[i]); err != nil {
			t.Fatal(err)
		}
	}

	// Repeat enough times to defeat Go's randomized map iteration order.
	for iter := 0; iter < 25; iter++ {
		got, err := store.ListExecutionRuns(ctx, "t1", "a1", 3)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 3 {
			t.Fatalf("iter %d: got %d runs, want 3", iter, len(got))
		}
		wantIDs := []string{"run-newest", "run-tie-b", "run-tie-a"}
		for i, want := range wantIDs {
			if got[i].RunID != want {
				t.Fatalf("iter %d: index %d got %q, want %q (all=%v)", iter, i, got[i].RunID, want, []string{got[0].RunID, got[1].RunID, got[2].RunID})
			}
		}
	}

	// Append events strictly out of sequence order, then slice with a smaller limit.
	for _, seq := range []int64{10, 5, 2, 1, 7} {
		wrote, err := store.AppendExecutionEvent(ctx, &models.ExecutionEvent{
			RunID: "run-newest",
			Seq:   seq,
			Kind:  models.ExecutionEventDecisionRecorded,
		})
		if err != nil || !wrote {
			t.Fatalf("append seq %d: wrote=%v err=%v", seq, wrote, err)
		}
	}

	gotEvents, err := store.ListExecutionEvents(ctx, "run-newest", 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(gotEvents) != 2 || gotEvents[0].Seq != 1 || gotEvents[1].Seq != 2 {
		t.Fatalf("expected lowest seqs [1, 2] before limit, got %+v", gotEvents)
	}

	gotFrom, err := store.ListExecutionEvents(ctx, "run-newest", 5, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(gotFrom) != 2 || gotFrom[0].Seq != 5 || gotFrom[1].Seq != 7 {
		t.Fatalf("expected [5, 7] from seq 5 with limit 2, got %+v", gotFrom)
	}
}

func TestFirestoreStore_LastIngestTemplateGuardsAuditOrderDecodeAndFeedbackExpiry(t *testing.T) {
	store, wire := parityWireFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// 1. LastIngestAt starts zero, then updates when AppendExecutionEvent writes an event.
	initialIngest, err := store.LastIngestAt(ctx)
	if err != nil || !initialIngest.IsZero() {
		t.Fatalf("expected zero initial LastIngestAt, got %v err=%v", initialIngest, err)
	}
	before := time.Now().UTC().Add(-time.Second)
	wrote, err := store.AppendExecutionEvent(ctx, &models.ExecutionEvent{
		RunID:     "run-1",
		Seq:       1,
		Kind:      models.ExecutionEventRunStarted,
		Timestamp: time.Now().UTC(),
	})
	if err != nil || !wrote {
		t.Fatalf("AppendExecutionEvent: wrote=%v err=%v", wrote, err)
	}
	afterIngest, err := store.LastIngestAt(ctx)
	if err != nil || afterIngest.IsZero() || afterIngest.Before(before) {
		t.Fatalf("expected non-zero LastIngestAt >= %v, got %v err=%v", before, afterIngest, err)
	}
	dupWrote, err := store.AppendExecutionEvent(ctx, &models.ExecutionEvent{
		RunID:     "run-1",
		Seq:       1,
		Kind:      models.ExecutionEventRunStarted,
		Timestamp: time.Now().UTC(),
	})
	if err != nil || dupWrote {
		t.Fatalf("duplicate AppendExecutionEvent: wrote=%v err=%v", dupWrote, err)
	}

	// 2. ListTemplates guards page < 0, pageSize <= 0, and overflow without panicking.
	if err := store.PutTemplate(ctx, &models.Template{ID: "t1", Plane: models.PlaneMCPlex, Name: "Alpha"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.ListTemplates(ctx, models.PlaneMCPlex, -1, 10); err == nil {
		t.Fatal("expected error for negative page")
	}
	if _, _, err := store.ListTemplates(ctx, models.PlaneMCPlex, 0, 0); err == nil {
		t.Fatal("expected error for zero pageSize")
	}
	if _, _, err := store.ListTemplates(ctx, models.PlaneMCPlex, 0, -5); err == nil {
		t.Fatal("expected error for negative pageSize")
	}
	if page, total, err := store.ListTemplates(ctx, models.PlaneMCPlex, math.MaxInt, math.MaxInt); err != nil || len(page) != 0 || total != 1 {
		t.Fatalf("overflow pagination: page=%d total=%d err=%v", len(page), total, err)
	}

	// 3. UsageFeedback.History enforces ExpiresAt expiry just like Latest.
	fb := store.UsageFeedback(time.Hour)
	now := time.Now().UTC()
	for _, entry := range []usageledger.Feedback{
		{ID: "fb-expired", TenantID: "acme", RecordID: "rec-1", By: "alice", CreatedAt: now.Add(-2 * time.Hour), Score: -1},
		{ID: "fb-valid", TenantID: "acme", RecordID: "rec-1", By: "alice", CreatedAt: now.Add(-time.Minute), Score: 1},
	} {
		if err := fb.Append(ctx, entry); err != nil {
			t.Fatalf("append feedback %s: %v", entry.ID, err)
		}
	}
	history, err := fb.History(ctx, "acme", "rec-1", 10)
	if err != nil {
		t.Fatalf("History: %v", err)
	}
	if len(history) != 1 || history[0].ID != "fb-valid" {
		t.Fatalf("expected only non-expired feedback in History, got %+v", history)
	}

	// 4. ListExecutionRuns & ListOperatorAudit have deterministic OrderBy and propagate decode errors.
	for _, r := range []models.ExecutionRun{
		{RunID: "run-old", TenantID: "t1", AgentID: "a1", StartedAt: now.Add(-10 * time.Minute)},
		{RunID: "run-new", TenantID: "t1", AgentID: "a1", StartedAt: now.Add(-1 * time.Minute)},
	} {
		rCopy := r
		if err := store.UpsertExecutionRun(ctx, &rCopy); err != nil {
			t.Fatal(err)
		}
	}
	runs, err := store.ListExecutionRuns(ctx, "t1", "a1", 1)
	if err != nil || len(runs) != 1 || runs[0].RunID != "run-new" {
		t.Fatalf("expected newest run first under limit=1, got %+v err=%v", runs, err)
	}

	for _, a := range []models.OperatorAudit{
		{ID: "aud-old", RunID: "run-new", Action: "signal", Actor: "op", At: now.Add(-10 * time.Minute), Status: "accepted"},
		{ID: "aud-new", RunID: "run-new", Action: "cancel", Actor: "op", At: now.Add(-1 * time.Minute), Status: "accepted"},
	} {
		aCopy := a
		if err := store.AppendOperatorAudit(ctx, &aCopy); err != nil {
			t.Fatal(err)
		}
	}
	audits, err := store.ListOperatorAudit(ctx, "run-new", 1)
	if err != nil || len(audits) != 1 || audits[0].ID != "aud-new" {
		t.Fatalf("expected newest audit first under limit=1, got %+v err=%v", audits, err)
	}

	// Corrupt stored field types and ensure doc.DataTo errors propagate rather than being silently skipped.
	wire.mu.Lock()
	for name, doc := range wire.documents {
		if name == "projects/query-test/databases/(default)/documents/execution_runs/run-new" {
			doc.Fields["DecisionsCount"] = &pb.Value{ValueType: &pb.Value_StringValue{StringValue: "corrupt"}}
		}
		if name == "projects/query-test/databases/(default)/documents/operator_audit/aud-new" {
			doc.Fields["Action"] = &pb.Value{ValueType: &pb.Value_IntegerValue{IntegerValue: 42}}
		}
		if name == "projects/query-test/databases/(default)/documents/execution_events/run-1/seq/1" {
			doc.Fields["Seq"] = &pb.Value{ValueType: &pb.Value_StringValue{StringValue: "bad-seq"}}
		}
	}
	wire.mu.Unlock()

	if _, err := store.ListExecutionRuns(ctx, "t1", "a1", 10); err == nil {
		t.Fatal("expected decode error from corrupted ExecutionRun document")
	}
	if _, err := store.ListOperatorAudit(ctx, "run-new", 10); err == nil {
		t.Fatal("expected decode error from corrupted OperatorAudit document")
	}
	if _, err := store.ListExecutionEvents(ctx, "run-1", 0, 10); err == nil {
		t.Fatal("expected decode error from corrupted ExecutionEvent document")
	}
}
