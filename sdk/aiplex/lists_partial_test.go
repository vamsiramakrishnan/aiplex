package aiplex

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// ListAccessPoints refuses caller views rather than return records with an
// empty specification, as ListAccessPointsPage does.
func TestListAccessPointsRefusesCallerViews(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"id":"ide","display_name":"IDE","endpoints":[]}]`))
	}))
	defer server.Close()
	_, err := NewClient(server.URL).ListAccessPoints(context.Background())
	var in *InputError
	if !errors.As(err, &in) || in.Message != callerViewsOnly {
		t.Fatalf("want the caller-views refusal, got %v", err)
	}
	views, err := NewClient(server.URL).ListVisibleAccessPoints(context.Background())
	if err != nil || len(views) != 1 || views[0].DisplayName != "IDE" {
		t.Fatalf("views %+v %v", views, err)
	}
}

func TestListPolicyDenialsWithOptionsSendsTheLimit(t *testing.T) {
	var query string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.RawQuery
		_, _ = w.Write([]byte(`[]`))
	}))
	defer server.Close()
	c := NewClient(server.URL)
	if _, err := c.ListPolicyDenialsWithOptions(context.Background(), ListPolicyDenialsOptions{Limit: 200}); err != nil || query != "limit=200" {
		t.Fatalf("query %q err %v", query, err)
	}
	if _, err := c.ListPolicyDenials(context.Background()); err != nil || query != "" {
		t.Fatalf("default query %q err %v", query, err)
	}
	for _, bad := range []int{-1, 1001} {
		var in *InputError
		if _, err := c.ListPolicyDenialsWithOptions(context.Background(), ListPolicyDenialsOptions{Limit: bad}); !errors.As(err, &in) {
			t.Fatalf("limit %d: %v", bad, err)
		}
	}
}
