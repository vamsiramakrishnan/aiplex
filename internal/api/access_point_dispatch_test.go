package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

type accessPointLookupFailure struct {
	resources.Store
	fail atomic.Bool
}

func (s *accessPointLookupFailure) Get(ctx context.Context, tenant, kind, id string) (resources.Record, error) {
	if kind == AccessPointKind && s.fail.Load() {
		return resources.Record{}, errors.New("configuration store unavailable")
	}
	return s.Store.Get(ctx, tenant, kind, id)
}

func TestAccessPointRechecksAfterRequestHookWithoutQuota(t *testing.T) {
	for _, required := range []bool{false, true} {
		for _, unavailable := range []bool{false, true} {
			t.Run(fmt.Sprintf("required=%t/unavailable=%t", required, unavailable), func(t *testing.T) {
				f := newAPFixture(t)
				f.h.RequireAccessPoint = required
				if f.h.Quota != nil {
					t.Fatal("regression must exercise execution without a quota host")
				}
				store := &accessPointLookupFailure{Store: f.store}
				f.h.Store = store
				entered, release := make(chan struct{}), make(chan struct{})
				var unblock sync.Once
				releaseHook := func() { unblock.Do(func() { close(release) }) }
				scanner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					close(entered)
					select {
					case <-release:
					case <-r.Context().Done():
						return
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"decision":"allow"}`))
				}))
				defer scanner.Close()
				defer releaseHook()
				cfg := f.h.Runtime.Config
				cfg.Network.AllowedOrigins = append(cfg.Network.AllowedOrigins, scanner.URL)
				runtime, err := connections.New(cfg, f.h.Runtime.Secrets)
				if err != nil {
					t.Fatal(err)
				}
				f.h.Runtime = runtime
				putHookPolicy(t, store, fmt.Sprintf(`{"id":"blocking","scope":{"kind":"access_point","id":"ide"},"hooks":[{"id":"inspect","type":"http","phases":["request"],"timeout_ms":10000,"http":{"endpoint":%q}}]}`, scanner.URL))
				result := make(chan *httptest.ResponseRecorder, 1)
				go func() {
					result <- f.do(http.MethodPost, "/ap/ide/v1beta/models/gemini-pro:generateContent", `{"contents":[{"parts":[{"text":"inspect me"}]}]}`, "Content-Type", "application/json")
				}()
				select {
				case <-entered:
				case <-time.After(3 * time.Second):
					t.Fatal("request did not enter the blocking content hook")
				}
				wantStatus, wantCode := http.StatusConflict, "ACCESS_POINT_CHANGED"
				if unavailable {
					store.fail.Store(true)
					wantStatus, wantCode = http.StatusServiceUnavailable, "ACCESS_POINT_UNAVAILABLE"
				} else {
					record, err := f.store.Get(context.Background(), "tenant", AccessPointKind, "ide")
					if err != nil {
						t.Fatal(err)
					}
					if _, err = f.store.Put(context.Background(), record, record.Revision); err != nil {
						t.Fatal(err)
					}
				}
				releaseHook()
				select {
				case w := <-result:
					if w.Code != wantStatus || !strings.Contains(w.Body.String(), wantCode) {
						t.Errorf("changed admission was not refused: %d %s", w.Code, w.Body.String())
					}
				case <-time.After(3 * time.Second):
					t.Fatal("request did not finish after the hook returned")
				}
				if calls := len(f.upstreamCalls()); calls != 0 {
					t.Fatalf("revoked or unavailable access point reached upstream %d times", calls)
				}
			})
		}
	}
}
