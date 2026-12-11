package registry

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"reflect"
	"testing"
	"time"

	"cloud.google.com/go/firestore"
	pb "cloud.google.com/go/firestore/apiv1/firestorepb"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type resourcePageWireServer struct {
	pb.UnimplementedFirestoreServer
	t        *testing.T
	requests chan *pb.RunQueryRequest
}

func (s *resourcePageWireServer) RunQuery(request *pb.RunQueryRequest, stream pb.Firestore_RunQueryServer) error {
	s.requests <- request
	query := request.GetStructuredQuery()
	ids := []string{"a", "b"}
	deleted := true
	if query.StartAt != nil {
		ids = []string{"c"}
		deleted = false
	}
	for _, id := range ids {
		fields := map[string]*pb.Value{
			"tenant_id": {ValueType: &pb.Value_StringValue{StringValue: "tenant"}},
			"kind":      {ValueType: &pb.Value_StringValue{StringValue: "thing"}},
			"id":        {ValueType: &pb.Value_StringValue{StringValue: id}},
			"revision":  {ValueType: &pb.Value_IntegerValue{IntegerValue: 2}},
			"spec":      {ValueType: &pb.Value_StringValue{StringValue: `{}`}},
			"deleted":   {ValueType: &pb.Value_BooleanValue{BooleanValue: deleted}},
		}
		doc := &pb.Document{Name: "projects/module-pages/databases/(default)/documents/module_resources/" + resourceKey("tenant", "thing", id), Fields: fields, CreateTime: timestamppb.Now(), UpdateTime: timestamppb.Now()}
		if err := stream.Send(&pb.RunQueryResponse{Document: doc, ReadTime: timestamppb.Now()}); err != nil {
			return err
		}
	}
	return nil
}

func TestFirestoreResourcePagesBoundQueriesAndContinueTombstones(t *testing.T) {
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	fake := &resourcePageWireServer{t: t, requests: make(chan *pb.RunQueryRequest, 2)}
	pb.RegisterFirestoreServer(server, fake)
	go func() { _ = server.Serve(listener) }()
	defer server.Stop()
	connection, err := grpc.NewClient("passthrough:///resource-pages", grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, err := firestore.NewClient(ctx, "module-pages", option.WithGRPCConn(connection), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	s := &firestoreResources{client: client}
	page, err := s.ListPage(ctx, "tenant", "thing", resources.Query{Limit: 1})
	if err != nil || len(page.Records) != 0 || page.Scanned != 2 || page.NextCursor == "" {
		t.Fatalf("tombstone page %+v %v", page, err)
	}
	first := <-fake.requests
	query := first.GetStructuredQuery()
	filters := query.GetWhere().GetCompositeFilter().GetFilters()
	if query.GetLimit().GetValue() != 2 || len(filters) != 2 || query.OrderBy[0].Field.FieldPath != "id" {
		t.Fatalf("unbounded/unordered query: %+v", query)
	}
	scope := map[string]string{}
	for _, filter := range filters {
		f := filter.GetFieldFilter()
		scope[f.Field.FieldPath] = f.Value.GetStringValue()
	}
	if scope["tenant_id"] != "tenant" || scope["kind"] != "thing" {
		t.Fatal("namespace filters", scope)
	}
	page, err = s.ListPage(ctx, "tenant", "thing", resources.Query{Limit: 1, Cursor: page.NextCursor})
	if err != nil || len(page.Records) != 1 || page.Records[0].ID != "c" || page.NextCursor != "" {
		t.Fatalf("continued page %+v %v", page, err)
	}
	query = (<-fake.requests).GetStructuredQuery()
	if query.GetStartAt().GetBefore() || query.GetStartAt().GetValues()[0].GetStringValue() != "b" {
		t.Fatalf("cursor not exclusive: %+v", query.StartAt)
	}
}

func TestFirestoreResourcePagesEmulator(t *testing.T) {
	first, _, _ := quotaEmulatorStores(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	store := first.ModuleResources()
	for i := 0; i < 6; i++ {
		id := fmt.Sprintf("item-%d", i)
		if _, err := store.Put(ctx, resources.Record{TenantID: "one", Kind: "thing", ID: id, Spec: json.RawMessage(`{}`)}, 0); err != nil {
			t.Fatal(err)
		}
		if i < 3 {
			if err := store.Delete(ctx, "one", "thing", id, 1); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := store.Put(ctx, resources.Record{TenantID: "other", Kind: "thing", ID: "foreign", Spec: json.RawMessage(`{}`)}, 0); err != nil {
		t.Fatal(err)
	}
	var ids []string
	q := resources.Query{Limit: 1}
	for count := 0; ; count++ {
		if count > 6 {
			t.Fatal("resource paging did not terminate")
		}
		page, err := resources.ListPage(ctx, store, "one", "thing", q)
		if err != nil {
			t.Fatal(err)
		}
		for _, record := range page.Records {
			ids = append(ids, record.ID)
		}
		if page.NextCursor == "" {
			break
		}
		q.Cursor = page.NextCursor
	}
	if !reflect.DeepEqual(ids, []string{"item-3", "item-4", "item-5"}) {
		t.Fatal(ids)
	}
}

func TestFirestorePrefixPaginationAndChunkedApplyBatchWire(t *testing.T) {
	store, wire := queryWireFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	mr := store.ModuleResources()

	// Seed 520 records via ApplyChunkedBatch (>500 Firestore limit) across two prefixes and verify tx sizes <= 250.
	ops := make([]resources.BatchOp, 520)
	for i := range ops {
		prefix := "budget:b1/"
		if i >= 510 {
			prefix = "budget:b2/"
		}
		ops[i] = resources.BatchOp{
			Record: resources.Record{
				TenantID: "acme",
				Kind:     "budget-adjustment",
				ID:       fmt.Sprintf("%s%04d", prefix, i),
				Spec:     json.RawMessage(`{"n":1}`),
			},
			Unconditional: true,
		}
	}
	res, err := resources.ApplyChunkedBatch(ctx, mr, "acme", "budget-adjustment", ops)
	if err != nil || len(res) != 520 {
		t.Fatalf("ApplyChunkedBatch wire: len=%d err=%v", len(res), err)
	}
	if len(wire.readBatchSizes) < 3 {
		t.Fatalf("expected >=3 tx chunks for 520 ops, got %v", wire.readBatchSizes)
	}
	for _, sz := range wire.readBatchSizes {
		if sz > resources.MaxBatchChunkOps {
			t.Fatalf("Firestore tx exceeded MaxBatchChunkOps (%d): %d", resources.MaxBatchChunkOps, sz)
		}
	}

	// Prefix-scoped pagination sees only budget:b2/ without returning budget:b1/ records.
	var b2IDs []string
	q := resources.Query{Prefix: "budget:b2/", Limit: 4}
	for {
		page, err := resources.ListPage(ctx, mr, "acme", "budget-adjustment", q)
		if err != nil {
			t.Fatal(err)
		}
		for _, rec := range page.Records {
			b2IDs = append(b2IDs, rec.ID)
		}
		if page.NextCursor == "" {
			break
		}
		q.Cursor = page.NextCursor
	}
	if len(b2IDs) != 10 {
		t.Fatalf("expected 10 budget:b2/ records via prefix page, got %d: %v", len(b2IDs), b2IDs)
	}
}
