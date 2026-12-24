package api

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
