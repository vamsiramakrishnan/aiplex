package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

// busyQuotaStore gives up every transaction while busy, as a store does whose
// records other calls keep changing.
type busyQuotaStore struct {
	quotaplex.Store
	busy atomic.Bool
}

func (s *busyQuotaStore) Update(ctx context.Context, tenant string, fn func(quotaplex.Tx) error) error {
	if s.busy.Load() {
		return fmt.Errorf("%w: could not obtain lock on row in relation \"quota_records\"", quotaplex.ErrContention)
	}
	return s.Store.Update(ctx, tenant, fn)
}

// A call that finds the quota records busy is refused before it is sent, and says
// when to try again. So does an administrator's operation.
func TestBusyQuotaRecordsAskForAnotherTry(t *testing.T) {
	config := baicNativeTariffConfig()
	f := nativeEgressFixture(t, config, "0.20")
	store := &busyQuotaStore{Store: quotaplex.NewMemoryStore()}
	host, err := NewQuotaHost(t.Context(), config, store, func() time.Time { return apQuotaNow }, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.h.Quota = host
	f.h.AttachBudgets()

	store.busy.Store(true)
	refused := baicEvaluate(t, f, strictBAICBody())
	if refused.Decision != "deny" || refused.Code != "QUOTA_BUSY" || refused.RetryAfterSeconds != 1 || refused.ReservationID != "" || strings.Contains(refused.Message, "quota_records") {
		t.Fatalf("%+v", refused)
	}
	busy := store.Update(t.Context(), "tenant", nil)
	model, administration := httptest.NewRecorder(), httptest.NewRecorder()
	writeExecutionAdmissionError(model, httptest.NewRequest("POST", "/ap/team/v1/chat/completions", nil), quotaAdmissionError(busy))
	quotaAdminError(administration, httptest.NewRequest("POST", "/api/v1/quota/loans", nil), busy)
	for _, w := range []*httptest.ResponseRecorder{model, administration} {
		if w.Code != 503 || w.Header().Get("Retry-After") != "1" || !strings.Contains(w.Body.String(), "QUOTA_BUSY") || strings.Contains(w.Body.String(), "quota_records") {
			t.Errorf("%d %v %s", w.Code, w.Header(), w.Body)
		}
	}

	store.busy.Store(false)
	if allowed := baicEvaluate(t, f, strictBAICBody()); allowed.Decision != "allow" {
		t.Fatalf("%+v", allowed)
	}
}

// The provider's answer arrives while nothing can be stored. The caller gets an
// error, but what the call used is booked as soon as the store takes it.
func TestUsageIsBookedWhenTheStoreIsBack(t *testing.T) {
	for operation, body := range map[string]string{"generateContent": quotaHostModelTerminal, "streamGenerateContent": "data: " + quotaHostModelTerminal + "\n\n"} {
		t.Run(operation, func(t *testing.T) {
			store := &busyQuotaStore{}
			f := quotaHostModelNew(t, true, func(w http.ResponseWriter, _ *http.Request) {
				store.busy.Store(true)
				w.Header().Set("Content-Type", map[bool]string{true: "text/event-stream", false: "application/json"}[operation == "streamGenerateContent"])
				_, _ = io.WriteString(w, body)
			}, nil)
			store.Store = f.store
			var err error
			f.host, err = NewQuotaHost(t.Context(), quotaHostModelConfig(f.now, true), store, func() time.Time { return f.now }, nil, &quotaHostTestBounds{input: 100, expiry: f.now.Add(time.Hour)})
			if err != nil {
				t.Fatal(err)
			}
			f.handler.Quota = f.host

			w := httptest.NewRecorder()
			f.handler.NativeModel(w, f.request(operation, "outage", quotaHostModelBody, false))
			if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "QUOTA_USAGE_UNACKNOWLEDGED") {
				t.Fatal(w.Code, w.Body)
			}
			attempt := w.Header().Get(execution.AttemptHeader)
			if info := quotaHostModelAttempt(t, f, attempt); info.Decision.State != "dispatching" || f.host.Unreported().Len() != 1 {
				t.Fatalf("%+v, %d wait", info.Decision, f.host.Unreported().Len())
			}
			store.busy.Store(false)
			if taken, err := f.host.Unreported().Retry(t.Context()); taken != 1 || err != nil {
				t.Fatal(taken, err)
			}
			quotaHostModelAssertSettled(t, f, attempt)
		})
	}
}
