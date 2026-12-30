package aiplex

import (
	"context"
	"net/http"
	"testing"
)

func TestInspectionRoutesClient(t *testing.T) {
	var calls []seenCall
	c := recordingServer(t, &calls, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"routes":[{"key":"surface/s1","status":"none","flags":[]}],"total_routes":3,"next_cursor":"c2","not_covered":["a2a_agents","skills"]}`))
	})

	page, err := c.InspectionRoutes(context.Background(), 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := calls[0]; got.method != http.MethodGet || got.path != "/api/v1/inspection/routes" || got.query != "" {
		t.Fatalf("no-query call = %+v", got)
	}
	if len(page.Routes) != 1 || page.Routes[0].Key != "surface/s1" || page.Routes[0].Status != "none" {
		t.Fatalf("routes = %+v", page.Routes)
	}
	if page.TotalRoutes != 3 || page.NextCursor != "c2" || len(page.NotCovered) != 2 {
		t.Fatalf("page = %+v", page)
	}

	if _, err := c.InspectionRoutes(context.Background(), 2, "abc"); err != nil {
		t.Fatal(err)
	}
	if got := calls[1]; got.method != http.MethodGet || got.path != "/api/v1/inspection/routes" || got.query != "cursor=abc&limit=2" {
		t.Fatalf("query call = %+v", got)
	}
}
