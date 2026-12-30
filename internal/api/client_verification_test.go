package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// Verify reads the wall clock and takes no other. These fixed times sit far
// after it (inside the window) and long before it (too old).
var (
	verificationRecent = time.Date(2100, 1, 2, 3, 4, 5, 0, time.UTC)
	verificationOld    = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
)

// verificationFixture is a saved registration "dev" at revision 1, its access
// point "models" and a ledger, all in tenant "a".
type verificationFixture struct {
	store   resources.Store
	ledger  *usageledger.MemoryStore
	handler *ClientHandler
}

func newVerificationFixture(t *testing.T, registration string) *verificationFixture {
	t.Helper()
	// The ledger's clock keeps its retention from pruning the old record.
	ledger := usageledger.NewMemoryStore(usageledger.WithClock(func() time.Time { return verificationOld }))
	f := &verificationFixture{store: resources.NewMemoryStore(), ledger: ledger}
	f.handler = clientTestHandler("a", f.store).WithLedger(f.ledger)
	for kind, rec := range map[string][2]string{
		clientplex.Kind: {"dev", registration},
		AccessPointKind: {"models", `{}`},
	} {
		if _, err := f.store.Put(context.Background(), resources.Record{TenantID: "a", Kind: kind, ID: rec[0], Spec: json.RawMessage(rec[1])}, 0); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f *verificationFixture) append(t *testing.T, requestID string, edit func(*usageledger.Record)) {
	t.Helper()
	now := verificationRecent
	record := usageledger.Record{
		ID: "rec-" + requestID, TenantID: "a", RequestID: requestID,
		Source: usageledger.SourceManaged, Plane: usageledger.PlaneLLM, Status: usageledger.StatusOK,
		AccessPointID: "models", ClientID: "dev",
		StartedAt: now.Add(-time.Second), FinishedAt: now,
		Cost: usageledger.Cost{Basis: usageledger.BasisUnknown},
	}
	if edit != nil {
		edit(&record)
	}
	if err := f.ledger.Append(context.Background(), record); err != nil {
		t.Fatal(err)
	}
}

func (f *verificationFixture) verify(body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	f.handler.Verify(w, clientTestRequest(http.MethodPost, body, ""))
	return w
}

func (f *verificationFixture) stored(t *testing.T) (clientplex.Verification, resources.Record) {
	t.Helper()
	record, err := f.store.Get(context.Background(), "a", clientplex.VerificationKind, "dev")
	if err != nil {
		t.Fatal(err)
	}
	var v clientplex.Verification
	if err := json.Unmarshal(record.Spec, &v); err != nil {
		t.Fatal(err)
	}
	return v, record
}

func verificationBody(requestID string, revision uint64) string {
	return fmt.Sprintf(`{"request_id":%q,"registration_revision":%d}`, requestID, revision)
}

func TestClientVerificationStoresVerified(t *testing.T) {
	f := newVerificationFixture(t, clientTestBody)
	f.append(t, "req-1", nil)
	w := f.verify(verificationBody("req-1", 1))
	if w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	var got clientplex.Verification
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	stored, record := f.stored(t)
	for _, v := range []clientplex.Verification{got, stored} {
		if v.Status != clientplex.VerificationVerified || v.Reason != "" || v.RequestID != "req-1" ||
			v.RegistrationRevision != 1 || v.AccessPointID != "models" || v.AccessPointRevision != 1 || v.CheckedAt.IsZero() {
			t.Fatalf("verification = %+v", v)
		}
	}
	if strings.Contains(string(record.Spec), "token") {
		t.Fatal("stored record mentions a token", string(record.Spec))
	}
}

func TestClientVerificationWrongClientStoresFailed(t *testing.T) {
	f := newVerificationFixture(t, clientTestBody)
	f.append(t, "req-1", func(r *usageledger.Record) { r.ClientID = "other" })
	w := f.verify(verificationBody("req-1", 1))
	if w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	if v, _ := f.stored(t); v.Status != clientplex.VerificationFailed || v.Reason != "wrong_client" {
		t.Fatalf("verification = %+v", v)
	}
}

func TestClientVerificationFailureReplacesVerified(t *testing.T) {
	f := newVerificationFixture(t, clientTestBody)
	f.append(t, "req-1", nil)
	f.append(t, "req-2", func(r *usageledger.Record) { r.Status = usageledger.StatusDenied })
	for _, id := range []string{"req-1", "req-2"} {
		if w := f.verify(verificationBody(id, 1)); w.Code != http.StatusOK {
			t.Fatal(id, w.Code, w.Body.String())
		}
	}
	v, record := f.stored(t)
	if v.Status != clientplex.VerificationFailed || v.RequestID != "req-2" || record.Revision != 2 {
		t.Fatalf("verification = %+v at revision %d", v, record.Revision)
	}
}

// An incomplete ledger page may hide a success, so it must not store a failure.
func TestClientVerificationIncompletePageStoresNoFailure(t *testing.T) {
	f := newVerificationFixture(t, clientTestBody)
	for i := range 51 {
		f.append(t, "req-1", func(r *usageledger.Record) {
			r.ID = fmt.Sprintf("rec-%d", i)
			r.Status = usageledger.StatusError
		})
	}
	assertVerificationRefused(t, f, f.verify(verificationBody("req-1", 1)), http.StatusConflict, "VERIFICATION_REQUEST_NOT_FOUND")
}

type failingLedger struct{ usageledger.Store }

func (failingLedger) List(context.Context, string, usageledger.Query) (usageledger.Page, error) {
	return usageledger.Page{}, errors.New("ledger down")
}

func assertVerificationRefused(t *testing.T, f *verificationFixture, w *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if w.Code != status || !strings.Contains(w.Body.String(), `"code":"`+code+`"`) {
		t.Fatalf("got %d %s, want %d %s", w.Code, w.Body.String(), status, code)
	}
	records, err := f.store.List(context.Background(), "a", clientplex.VerificationKind)
	if err != nil || len(records) != 0 {
		t.Fatal("verification stored", records, err)
	}
}

func TestClientVerificationRefusals(t *testing.T) {
	good := verificationBody("req-1", 1)
	direct := strings.Replace(clientTestBody, `"mode":"gateway"`, `"mode":"direct"`, 1)
	noAccessPoint := strings.Replace(clientTestBody, `"destination_ref":"models"`, `"destination_ref":"elsewhere"`, 1)
	tests := []struct {
		name         string
		registration string
		record       func(*usageledger.Record)
		ledger       func(*ClientHandler)
		body         string
		status       int
		code         string
	}{
		{name: "reported source", record: func(r *usageledger.Record) { r.Source = usageledger.SourceReported }, status: 409, code: "VERIFICATION_REQUEST_NOT_FOUND"},
		{name: "other tenant's record", record: func(r *usageledger.Record) { r.TenantID = "b" }, status: 409, code: "VERIFICATION_REQUEST_NOT_FOUND"},
		{name: "unknown request id", body: verificationBody("req-9", 1), status: 409, code: "VERIFICATION_REQUEST_NOT_FOUND"},
		{name: "old record", record: func(r *usageledger.Record) {
			r.StartedAt = verificationOld.Add(-time.Second)
			r.FinishedAt = verificationOld
		}, status: 409, code: "VERIFICATION_REQUEST_TOO_OLD"},
		{name: "stale registration_revision", body: verificationBody("req-1", 2), status: 409, code: "REVISION_CONFLICT"},
		{name: "zero revision", body: verificationBody("req-1", 0), status: 400, code: "INVALID_REQUEST"},
		{name: "mode direct", registration: direct, status: 409, code: "VERIFICATION_UNSUPPORTED"},
		{name: "destination is not an access point", registration: noAccessPoint, status: 409, code: "VERIFICATION_UNSUPPORTED"},
		{name: "nil ledger", ledger: func(h *ClientHandler) { h.WithLedger(nil) }, status: 503, code: "VERIFICATION_UNAVAILABLE"},
		{name: "ledger list error", ledger: func(h *ClientHandler) { h.WithLedger(failingLedger{}) }, status: 503, code: "VERIFICATION_UNAVAILABLE"},
		{name: "invalid request_id", body: verificationBody("bad id", 1), status: 400, code: "INVALID_REQUEST"},
		{name: "tenant in body", body: `{"request_id":"req-1","registration_revision":1,"tenant":"b"}`, status: 400, code: "INVALID_REQUEST"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			registration, body := tt.registration, tt.body
			if registration == "" {
				registration = clientTestBody
			}
			if body == "" {
				body = good
			}
			f := newVerificationFixture(t, registration)
			f.append(t, "req-1", tt.record)
			if tt.ledger != nil {
				tt.ledger(f.handler)
			}
			assertVerificationRefused(t, f, f.verify(body), tt.status, tt.code)
		})
	}
}
