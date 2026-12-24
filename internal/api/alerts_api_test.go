package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func alertsTestRouter(store resources.Store) (*AlertsHandler, http.Handler) {
	h := &AlertsHandler{Store: store, Tenant: func(*http.Request) (string, error) { return "acme", nil }, Development: true}
	r := chi.NewRouter()
	h.Mount(r)
	return h, r
}

func TestWebhookIsOnUnlessTheRequestSaysOtherwise(t *testing.T) {
	store := resources.NewMemoryStore()
	h, router := alertsTestRouter(store)
	for name, tc := range map[string]struct {
		field string
		want  bool
	}{
		"absent": {``, true},
		"null":   {`,"enabled":null`, true},
		"true":   {`,"enabled":true`, true},
		"false":  {`,"enabled":false`, false},
	} {
		body := `{"format":"generic","url":"https://alerts.example.com/x","events":["policy.denial"]` + tc.field + `}`
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/alerts/webhooks/"+name, strings.NewReader(body)))
		var rec WebhookRecord
		if err := json.Unmarshal(w.Body.Bytes(), &rec); err != nil || w.Code != http.StatusOK || rec.Spec.Enabled != tc.want {
			t.Errorf("%s: status %d, enabled %v, want %v (%s)", name, w.Code, rec.Spec.Enabled, tc.want, w.Body)
		}
	}
	// What an earlier release stored keeps its meaning.
	if _, err := store.Put(t.Context(), resources.Record{TenantID: "acme", Kind: alerts.Kind, ID: "old", Spec: json.RawMessage(`{"id":"old","format":"generic","url":"https://alerts.example.com/x","events":["policy.denial"]}`)}, 0); err != nil {
		t.Fatal(err)
	}
	specs, err := h.ListTenantWebhooks(t.Context(), "acme")
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(specs, func(s alerts.WebhookSpec) bool { return s.ID == "old" })
	if i < 0 || specs[i].Enabled {
		t.Fatalf("a stored webhook without the field was switched on: %+v", specs)
	}
}

func TestDeletedWebhookLeavesNoDeliveryRecord(t *testing.T) {
	store := resources.NewMemoryStore()
	_, router := alertsTestRouter(store)
	for _, id := range []string{"ops", "other"} {
		for _, rec := range []resources.Record{
			{Kind: alerts.Kind, Spec: json.RawMessage(`{"id":"` + id + `","enabled":true,"format":"generic","url":"https://alerts.example.com/x","events":["policy.denial"]}`)},
			{Kind: alerts.DeliveryKind, Spec: json.RawMessage(`{"target":"accepted"}`)},
		} {
			rec.TenantID, rec.ID = "acme", id
			if _, err := store.Put(t.Context(), rec, 0); err != nil {
				t.Fatal(err)
			}
		}
	}
	req := httptest.NewRequest(http.MethodDelete, "/alerts/webhooks/ops", nil)
	req.Header.Set("If-Match", `"1"`)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	left, err := store.List(t.Context(), "acme", alerts.DeliveryKind)
	if err != nil || len(left) != 1 || left[0].ID != "other" {
		t.Fatalf("records after the deletion: %+v, %v", left, err)
	}
}

func TestEventTypesRouteServesTheRegistry(t *testing.T) {
	_, router := alertsTestRouter(resources.NewMemoryStore())
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/alerts/event-types", nil))
	var got alerts.Catalog
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Events, alerts.AllEventTypes()) || len(got.EventTypes) != len(got.Events) || len(got.Formats) != 3 {
		t.Fatalf("%s", w.Body)
	}
	for _, name := range []string{alerts.EventQuotaBindingExposure, alerts.EventProviderLimitExpiry} {
		if !slices.Contains(got.Events, name) {
			t.Errorf("%s is missing", name)
		}
	}
}

func TestAWebhookThatCannotBeReadIsLogged(t *testing.T) {
	var logs bytes.Buffer
	previous := log.Logger
	log.Logger = zerolog.New(&logs)
	defer func() { log.Logger = previous }()
	store := resources.NewMemoryStore()
	h, _ := alertsTestRouter(store)
	for id, spec := range map[string]string{
		"broken": `{"id":"broken","enabled":"yes","url":"https://alerts.example.com/private"}`,
		"fine":   `{"id":"fine","enabled":true}`,
	} {
		if _, err := store.Put(t.Context(), resources.Record{TenantID: "acme", Kind: alerts.Kind, ID: id, Spec: json.RawMessage(spec)}, 0); err != nil {
			t.Fatal(err)
		}
	}
	specs, err := h.ListTenantWebhooks(t.Context(), "acme")
	if err != nil || len(specs) != 1 || specs[0].ID != "fine" {
		t.Fatalf("%+v, %v", specs, err)
	}
	if line := logs.String(); !strings.Contains(line, `"tenant_id":"acme"`) || !strings.Contains(line, `"webhook_id":"broken"`) || strings.Contains(line, "private") {
		t.Fatalf("logged %q", line)
	}
}
