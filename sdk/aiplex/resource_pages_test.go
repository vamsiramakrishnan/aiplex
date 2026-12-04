package aiplex

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestResourcePagesPreserveContinuationAndCallerScope(t *testing.T) {
	ctx := context.Background()
	var requests []string
	body := `{"records":[],"next_cursor":"opaque","scanned":12}`
	status := http.StatusOK
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()
	client := NewClient(server.URL)
	page, err := client.ListAccessPointsPage(ctx, ResourcePageOptions{})
	if err != nil || page.NextCursor != "opaque" || page.Scanned != 12 || len(page.Records) != 0 {
		t.Fatalf("empty continuation page=%#v err=%v", page, err)
	}
	budget, err := client.ListBudgetsPage(ctx, ResourcePageOptions{Limit: 5, Cursor: "opaque"})
	if err != nil || budget.NextCursor != "opaque" || requests[1] != "/api/v1/budgets/?cursor=opaque&limit=5" {
		t.Fatalf("budget page=%#v err=%v requests=%v", budget, err, requests)
	}
	body = `{"records":[{"id":"team","display_name":"Team","endpoints":[{"kind":"openai","url":"/ap/team/openai/v1"}]}],"next_cursor":"visible"}`
	visible, err := client.ListVisibleAccessPointsPage(ctx, ResourcePageOptions{Limit: 1})
	if err != nil || visible.NextCursor != "visible" || len(visible.Records) != 1 || visible.Records[0].Endpoints[0].URL != "/ap/team/openai/v1" {
		t.Fatalf("caller page=%#v err=%v", visible, err)
	}
	if _, err := client.ListAccessPointsPage(ctx, ResourcePageOptions{}); err == nil {
		t.Fatal("reduced caller view was accepted as a full editable resource")
	}
	body = `{"records":[{"id":"team","revision":2,"spec":{"id":"team","display_name":"Team","subjects":{"principals":["private"]}}}]}`
	visible, err = client.ListVisibleAccessPointsPage(ctx, ResourcePageOptions{Limit: 1, Cursor: "visible"})
	if err != nil || visible.Records[0].DisplayName != "Team" || visible.Records[0].Endpoints == nil {
		t.Fatalf("operator-to-caller page=%#v err=%v", visible, err)
	}
	raw, err := json.Marshal(visible)
	if err != nil || strings.Contains(string(raw), "private") || strings.Contains(string(raw), "subjects") {
		t.Fatalf("caller projection exposed policy: %s err=%v", raw, err)
	}
	status = http.StatusServiceUnavailable
	body = `{"code":"ACCESS_POINT_PAGE_UNAVAILABLE","message":"bounded visibility scan"}`
	_, err = client.ListVisibleAccessPointsPage(ctx, ResourcePageOptions{})
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.StatusCode != status || apiErr.Code != "ACCESS_POINT_PAGE_UNAVAILABLE" {
		t.Fatalf("bounded scan refusal was not retained: %v", err)
	}
}
