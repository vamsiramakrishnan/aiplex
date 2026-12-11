package api

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
)

func TestRoutedEmptyOutcomeListsSurviveSave(t *testing.T) {
	f := newRouteFixture(t)
	f.model(AccessPointModel{Name: "m", Backends: backends("a/m-fault-s503", "b/m-b"), Routing: &routing.Routing{
		Retry:    &routing.Retry{On: []string{}, BaseBackoffMS: 1},
		Fallback: &routing.Fallback{On: []string{}},
	}})
	w := f.chat(hello)
	if w.Code != http.StatusServiceUnavailable || len(f.a.Requests()) != 1 || len(f.b.Requests()) != 0 {
		t.Fatalf("empty outcome lists should stop at 503: status=%d attempts=%s", w.Code, outcomes(f.records()[0]))
	}
}

func TestRoutedBreakerCannotTurnRetryIntoUnapprovedFallback(t *testing.T) {
	for _, tc := range []struct {
		name         string
		fallback     *routing.Fallback
		wantStatus   int
		wantAttempts string
	}{
		{"disabled", &routing.Fallback{Disabled: true}, 503, "a:unavailable,a:breaker_open"},
		{"other outcomes only", &routing.Fallback{On: []string{routing.OutcomeRateLimited}}, 503, "a:unavailable,a:breaker_open"},
		{"permitted", nil, 200, "a:unavailable,a:breaker_open,b:ok"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRouteFixture(t)
			f.model(AccessPointModel{Name: "m", Backends: backends("a/m-fault-s503", "b/m-b"), Routing: &routing.Routing{
				Retry:    &routing.Retry{BaseBackoffMS: 1},
				Breaker:  &routing.Breaker{FailureThreshold: 1},
				Fallback: tc.fallback,
			}})
			w := f.chat(hello)
			got := outcomes(f.records()[0])
			if w.Code != tc.wantStatus || got != tc.wantAttempts {
				t.Fatalf("got %d %s, want %d %s", w.Code, got, tc.wantStatus, tc.wantAttempts)
			}
			if tc.wantStatus == 503 && (!strings.Contains(w.Body.String(), "mock fault 503") || len(f.b.Requests()) != 0) {
				t.Fatalf("lost first provider error or dispatched to backup: body=%s b=%d", w.Body, len(f.b.Requests()))
			}
		})
	}
}

func TestRoutedStateOwnerStillRequiresPrice(t *testing.T) {
	f := newRouteFixture(t)
	ctx := t.Context()
	record, err := f.store.Get(ctx, "tenant", "model-surface", "b")
	if err != nil {
		t.Fatal(err)
	}
	ownership := resourceOwnership{store: f.store, namespace: strconv.FormatUint(record.Revision, 10)}
	owner := modelapi.Owner{TenantID: "tenant", PrincipalID: "alice", SurfaceID: "b"}
	if err := ownership.Bind(ctx, owner, modelapi.Resource{Kind: "response", ID: "resp_1"}); err != nil {
		t.Fatal(err)
	}
	for _, requirePrice := range []bool{false, true} {
		x := &routeExchange{
			h: f.h, tenant: "tenant", principal: "alice", stateful: true,
			in:       accessPointClientRequest{data: []byte(`{"previous_response_id":"resp_1"}`)},
			backends: backends("a/m", "b/m-b"),
			policy:   (&routing.Routing{Strategy: routing.StrategyLowestCost, LowestCost: &routing.LowestCost{RequirePrice: requirePrice}}).Effective(),
		}
		order := x.prepareBackendOrder(ctx)
		if requirePrice {
			if len(order) != 0 || len(x.attempts) != 2 {
				t.Fatalf("unpriced state owner must stay excluded: order=%v exclusions=%v", order, x.attempts)
			}
		} else if len(order) != 1 || order[0].Index != 1 || order[0].Reason != "state_owner" {
			t.Fatalf("follow-up must stay on the owner: order=%v", order)
		}
	}
}

type routeCommitRecorder struct {
	*httptest.ResponseRecorder
	committed time.Time
}

func (w *routeCommitRecorder) WriteHeader(code int) {
	w.committed = time.Now()
	w.ResponseRecorder.WriteHeader(code)
}

func TestRoutedLedgerIncludesWaitBeforeReplayingHeldResponse(t *testing.T) {
	f := newRouteFixture(t)
	f.model(AccessPointModel{Name: "m", Backends: backends("a/m-fault-s503"), Routing: &routing.Routing{
		Retry:   &routing.Retry{BaseBackoffMS: 1},
		Breaker: &routing.Breaker{FailureThreshold: 1},
	}})
	req := httptest.NewRequest(http.MethodPost, "/ap/r/v1/chat/completions", strings.NewReader(hello))
	req.Header.Set("Content-Type", "application/json")
	w := &routeCommitRecorder{ResponseRecorder: httptest.NewRecorder()}
	f.router.ServeHTTP(w, req)
	record := f.records()[0]
	if w.Code != http.StatusServiceUnavailable || w.committed.IsZero() || record.FinishedAt.Before(w.committed) {
		t.Fatalf("status=%d commit=%v recorded finish=%v", w.Code, w.committed, record.FinishedAt)
	}
}
